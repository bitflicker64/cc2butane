package cc2butane

import (
	"encoding/base64"
	"fmt"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Result is the output of a conversion.
type Result struct {
	// Butane is the rendered Butane YAML.
	Butane []byte
	// Config is the structured form of the same document.
	Config *Config
	// Warnings records things that were dropped or approximated.
	Warnings []string
}

// Convert transpiles a cloud-config document into a Butane flatcar 1.1.0
// config that Butane translates to Ignition spec 3.4.
func Convert(src []byte, opts Options) (*Result, error) {
	opts.applyDefaults()

	body, _, err := StripJinja(string(src))
	if err != nil {
		return nil, err
	}

	// "#cloud-config" is a comment to YAML, so it needs no special handling.
	if err := checkTopLevelKeys([]byte(body)); err != nil {
		return nil, err
	}

	var cc CloudConfig
	if err := yaml.Unmarshal([]byte(body), &cc); err != nil {
		return nil, fmt.Errorf("parsing cloud-config: %w", err)
	}

	var warnings []string
	cfg := &Config{Variant: Variant, Version: Version}

	files, fileWarnings, err := convertWriteFiles(cc.WriteFiles)
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, fileWarnings...)

	users, sudoFiles, userWarnings, err := convertUsers(cc.Users)
	if err != nil {
		return nil, err
	}
	warnings = append(warnings, userWarnings...)
	files = append(files, sudoFiles...)

	if len(users) > 0 {
		cfg.Passwd = &Passwd{Users: users}
	}

	bootLines := lines(cc.BootCmd)
	runLines := lines(cc.RunCmd)
	haveBoot := len(bootLines) > 0

	var units []Unit
	if haveBoot {
		// bootcmd is PER_ALWAYS in cloud-init, so it gets no once-only guard.
		f, u := opts.lowerCommands(kindBoot, bootLines, false, haveBoot)
		files = append(files, f)
		units = append(units, u)
	}
	if len(runLines) > 0 {
		f, u := opts.lowerCommands(kindRun, runLines, true, haveBoot)
		files = append(files, f)
		units = append(units, u)
	}

	if len(files) > 0 {
		cfg.Storage = &Storage{Files: files}
	}
	if len(units) > 0 {
		cfg.Systemd = &Systemd{Units: units}
	}

	out, err := cfg.Marshal()
	if err != nil {
		return nil, fmt.Errorf("rendering butane: %w", err)
	}
	return &Result{Butane: out, Config: cfg, Warnings: warnings}, nil
}

// checkTopLevelKeys rejects cloud-config keys outside the supported set.
//
// Dropping them silently would be the dangerous option: keys such as ntp,
// disk_setup, fs_setup and mounts all change what the machine does at boot,
// and a Butane config missing them still looks valid.
func checkTopLevelKeys(body []byte) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("parsing cloud-config: %w", err)
	}
	if len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("cloud-config must be a YAML mapping, got %s", kindName(root.Kind))
	}

	supported := map[string]bool{}
	for _, k := range supportedKeys {
		supported[k] = true
	}

	var unsupported []string
	for i := 0; i < len(root.Content); i += 2 {
		key := root.Content[i].Value
		if !supported[key] {
			unsupported = append(unsupported, fmt.Sprintf("%q (line %d)", key, root.Content[i].Line))
		}
	}
	if len(unsupported) > 0 {
		sort.Strings(unsupported)
		return fmt.Errorf(
			"unsupported cloud-config key(s): %s; this spike handles only %s",
			strings.Join(unsupported, ", "), strings.Join(supportedKeys, ", "))
	}
	return nil
}

func kindName(k yaml.Kind) string {
	switch k {
	case yaml.SequenceNode:
		return "a sequence"
	case yaml.ScalarNode:
		return "a scalar"
	default:
		return "an unexpected node"
	}
}

// convertWriteFiles lowers write_files into storage.files.
func convertWriteFiles(in []WriteFile) ([]File, []string, error) {
	var out []File
	var warnings []string

	for i, w := range in {
		if w.Path == "" {
			return nil, nil, fmt.Errorf("write_files[%d]: path is required", i)
		}
		if !path.IsAbs(w.Path) {
			return nil, nil, fmt.Errorf("write_files[%d]: path %q must be absolute", i, w.Path)
		}

		res, err := contentResource(i, w)
		if err != nil {
			return nil, nil, err
		}

		f := File{
			Path: w.Path,
			// cloud-init always applies a mode, defaulting to 0644
			// (cc_write_files.py:20,109). Emitting it explicitly avoids
			// depending on Ignition's own default.
			Mode: modePtr(w.Permissions.Or(DefaultFileMode)),
		}

		user, group := parseOwner(w.Owner)
		if user != "" {
			f.User = &NodeName{Name: user}
		}
		if group != "" {
			f.Group = &NodeName{Name: group}
		}

		if w.Append {
			// append is a sibling of contents in the Butane schema.
			// Overwrite must stay unset here: Ignition rejects
			// overwrite=true with no source (ErrOverwriteAndNilSource).
			f.Append = []Resource{res}
		} else {
			// cloud-init opens the file "wb" when append is false
			// (cc_write_files.py:110), i.e. it truncates. overwrite=true is
			// the Ignition equivalent.
			f.Contents = &res
			f.Overwrite = boolPtr(true)
		}

		if warn := pathWarning(w.Path); warn != "" {
			warnings = append(warnings, fmt.Sprintf("write_files[%d]: %s", i, warn))
		}

		out = append(out, f)
	}
	return out, warnings, nil
}

// contentResource builds the Butane resource for a write_files entry.
func contentResource(i int, w WriteFile) (Resource, error) {
	switch strings.ToLower(strings.TrimSpace(w.Encoding)) {
	case "":
		return Resource{Inline: strPtr(w.Content)}, nil
	case "base64", "b64":
		// The payload may be arbitrary bytes, which a YAML inline scalar
		// cannot hold, so it is passed through as a data URL instead of
		// being decoded and re-inlined.
		payload := strings.Join(strings.Fields(w.Content), "")
		if _, err := base64.StdEncoding.DecodeString(payload); err != nil {
			return Resource{}, fmt.Errorf("write_files[%d]: content is not valid base64: %w", i, err)
		}
		return Resource{Source: strPtr("data:;base64," + payload)}, nil
	case "gz", "gzip", "gz+base64", "gzip+base64", "gz+b64", "gzip+b64":
		return Resource{}, fmt.Errorf(
			"write_files[%d]: encoding %q is not supported by this spike (only base64/b64)", i, w.Encoding)
	default:
		return Resource{}, fmt.Errorf("write_files[%d]: unknown encoding %q", i, w.Encoding)
	}
}

// pathWarning flags destinations Ignition cannot usefully write to.
//
// Ignition runs from the initramfs against the mounted root filesystem before
// the real root is pivoted into and before the tmpfs mounts exist. A file it
// writes at /run or /tmp lands on the root filesystem and is then shadowed by
// the tmpfs mounted over that directory, so the file is invisible at runtime.
// This is exactly why CAPI's Ignition path writes /etc/kubeadm.yml instead of
// the /run/kubeadm/kubeadm-join-config.yaml the cloud-init path uses
// (cluster-api ca5c3054, bootstrap/kubeadm/pkg/ignition/clc/clc.go:20-27).
func pathWarning(p string) string {
	for _, dir := range []string{"/tmp/", "/run/", "/var/run/"} {
		if strings.HasPrefix(p, dir) {
			return fmt.Sprintf(
				"path %q is under %s, which is a tmpfs at runtime; Ignition writes it to the root filesystem where it will be shadowed by the tmpfs mount and invisible to the booted system",
				p, strings.TrimSuffix(dir, "/"))
		}
	}
	return ""
}

// convertUsers lowers users into passwd.users plus synthesized sudoers files.
func convertUsers(in []User) ([]PasswdUser, []File, []string, error) {
	var out []PasswdUser
	var sudoFiles []File
	var warnings []string

	for i, u := range in {
		if u.Name == "" {
			return nil, nil, nil, fmt.Errorf("users[%d]: name is required", i)
		}

		pu := PasswdUser{
			Name:         u.Name,
			Gecos:        u.Gecos,
			Groups:       u.Groups,
			HomeDir:      u.HomeDir,
			PasswordHash: u.Passwd,
			PrimaryGroup: u.PrimaryGroup,
			Shell:        u.Shell,
		}
		for _, k := range u.SSHAuthorizedKeys {
			pu.SSHAuthorizedKeys = append(pu.SSHAuthorizedKeys, k)
		}
		out = append(out, pu)

		if len(u.Sudo) > 0 {
			var b strings.Builder
			for _, rule := range u.Sudo {
				b.WriteString(u.Name + " " + rule + "\n")
			}
			sudoFiles = append(sudoFiles, File{
				// 0600 matches the mode CAPI's own Ignition path uses for
				// these files (clc.go, /etc/sudoers.d/<name>).
				Path:      "/etc/sudoers.d/" + u.Name,
				Mode:      modePtr(0o600),
				Overwrite: boolPtr(true),
				Contents:  &Resource{Inline: strPtr(b.String())},
			})
		}

		if u.LockPasswd != nil {
			warnings = append(warnings, fmt.Sprintf(
				"users[%d] (%s): lock_passwd is ignored; Butane has no equivalent field, an account is password-locked by having no password_hash",
				i, u.Name))
		}
		if u.Inactive != nil {
			warnings = append(warnings, fmt.Sprintf(
				"users[%d] (%s): inactive is ignored; Butane has no equivalent field", i, u.Name))
		}
	}
	return out, sudoFiles, warnings, nil
}

// parseOwner splits a cloud-init "user:group" owner string.
//
// Mirrors the behaviour of CAPI's own parseOwner
// (cluster-api ca5c3054, bootstrap/kubeadm/pkg/ignition/clc/clc.go:298-323):
// an empty string yields nothing, a single element sets only the user, and
// empty halves are left unset.
func parseOwner(raw string) (user, group string) {
	if raw == "" {
		return "", ""
	}
	parts := strings.Split(raw, ":")
	user = strings.TrimSpace(parts[0])
	if len(parts) > 1 {
		group = strings.TrimSpace(parts[1])
	}
	return user, group
}

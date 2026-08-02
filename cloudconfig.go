package cc2butane

import (
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultFileMode mirrors cloud-init's cc_write_files.DEFAULT_PERMS (0o644).
const DefaultFileMode = 0o644

// supportedKeys is the exhaustive set of top-level cloud-config keys this
// transpiler understands. Anything else is rejected rather than silently
// dropped: a key like ntp or disk_setup carries real boot behaviour, and
// emitting a Butane config that quietly omits it would be worse than failing.
var supportedKeys = []string{"bootcmd", "runcmd", "users", "write_files"}

// CloudConfig is the subset of cloud-config understood here.
type CloudConfig struct {
	WriteFiles []WriteFile `yaml:"write_files"`
	BootCmd    []Command   `yaml:"bootcmd"`
	RunCmd     []Command   `yaml:"runcmd"`
	Users      []User      `yaml:"users"`
}

// WriteFile is one entry of the write_files list.
type WriteFile struct {
	Path        string `yaml:"path"`
	Content     string `yaml:"content"`
	Owner       string `yaml:"owner"`
	Encoding    string `yaml:"encoding"`
	Permissions Perms  `yaml:"permissions"`
	Append      bool   `yaml:"append"`
}

// User is one entry of the users list.
type User struct {
	Name              string     `yaml:"name"`
	Passwd            string     `yaml:"passwd"`
	Gecos             string     `yaml:"gecos"`
	Groups            CommaList  `yaml:"groups"`
	HomeDir           string     `yaml:"homedir"`
	Shell             string     `yaml:"shell"`
	PrimaryGroup      string     `yaml:"primary_group"`
	Sudo              LineList   `yaml:"sudo"`
	SSHAuthorizedKeys []string   `yaml:"ssh_authorized_keys"`
	LockPasswd        *bool      `yaml:"lock_passwd"`
	Inactive          *yaml.Node `yaml:"inactive"`
}

// Perms replicates cloud-init's cc_write_files.decode_perms (cloud-init
// a819f4a2, cloudinit/config/cc_write_files.py:120-138):
//
//	int/float -> taken as-is, in DECIMAL
//	string    -> int(str, 8), i.e. parsed as octal
//
// The int case is a genuine cloud-init footgun: "permissions: 644" (unquoted,
// no leading zero) means decimal 644 == 0o1204, not 0o644. It is replicated
// here rather than "fixed" so that conversion does not silently change the
// meaning of an existing cloud-config.
//
// Unlike cloud-init, an undecodable value is an error instead of a warning
// plus fallback to the default.
type Perms struct {
	Set  bool
	Mode int
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (p *Perms) UnmarshalYAML(n *yaml.Node) error {
	switch n.Tag {
	case "!!null":
		return nil
	case "!!int", "!!float":
		var f float64
		if err := n.Decode(&f); err != nil {
			return err
		}
		p.Set, p.Mode = true, int(f)
		return nil
	}
	var s string
	if err := n.Decode(&s); err != nil {
		return fmt.Errorf("permissions: %w", err)
	}
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	v, err := strconv.ParseInt(s, 8, 32)
	if err != nil {
		return fmt.Errorf("line %d: undecodable permissions %q (expected an octal string such as '0644')", n.Line, s)
	}
	p.Set, p.Mode = true, int(v)
	return nil
}

// Or returns the parsed mode, or def when permissions were not specified.
func (p Perms) Or(def int) int {
	if p.Set {
		return p.Mode
	}
	return def
}

// CommaList accepts either a YAML sequence or a single comma-separated scalar.
// CAPI emits the scalar form: bootstrap/kubeadm/pkg/cloudinit/users.go renders
// "groups: {{ .Groups }}" from a plain string, and the Ignition path splits it
// on ", " (bootstrap/kubeadm/pkg/ignition/clc/clc.go:66). Splitting on "," and
// trimming is a superset of that.
type CommaList []string

// UnmarshalYAML implements yaml.Unmarshaler.
func (l *CommaList) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.SequenceNode:
		var out []string
		if err := n.Decode(&out); err != nil {
			return err
		}
		*l = out
		return nil
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return nil
		}
		var s string
		if err := n.Decode(&s); err != nil {
			return err
		}
		var out []string
		for _, part := range strings.Split(s, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
		*l = out
		return nil
	default:
		return fmt.Errorf("line %d: expected a string or a list", n.Line)
	}
}

// LineList accepts either a YAML sequence or a single scalar, and keeps each
// element whole. Used for sudo, where a scalar is one sudoers rule, not a
// comma-separated set.
type LineList []string

// UnmarshalYAML implements yaml.Unmarshaler.
func (l *LineList) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.SequenceNode:
		var out []string
		if err := n.Decode(&out); err != nil {
			return err
		}
		*l = out
		return nil
	case yaml.ScalarNode:
		if n.Tag == "!!null" || n.Tag == "!!bool" {
			// cloud-init treats "sudo: false" as "no sudoers entry".
			return nil
		}
		var s string
		if err := n.Decode(&s); err != nil {
			return err
		}
		if s != "" {
			*l = []string{s}
		}
		return nil
	default:
		return fmt.Errorf("line %d: expected a string or a list", n.Line)
	}
}

// Command is one entry of runcmd/bootcmd.
//
// cloud-init turns the list into a shell script with util.shellify
// (cloud-init a819f4a2, cloudinit/util.py:2359-2393): a string element is
// written to the script verbatim, a list element has every word wrapped in
// single quotes (with embedded quotes escaped as '\”) and joined by spaces,
// and a nil element (a bare YAML comment) is skipped entirely.
type Command struct {
	// Line is the shell text shellify would have produced.
	Line string
	// Skip is true for a nil element.
	Skip bool
}

// UnmarshalYAML implements yaml.Unmarshaler.
func (c *Command) UnmarshalYAML(n *yaml.Node) error {
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			c.Skip = true
			return nil
		}
		var s string
		if err := n.Decode(&s); err != nil {
			return fmt.Errorf("line %d: %w", n.Line, err)
		}
		c.Line = s
		return nil
	case yaml.SequenceNode:
		var argv []string
		if err := n.Decode(&argv); err != nil {
			return fmt.Errorf("line %d: %w", n.Line, err)
		}
		parts := make([]string, 0, len(argv))
		for _, a := range argv {
			parts = append(parts, shellQuote(a))
		}
		c.Line = strings.Join(parts, " ")
		return nil
	default:
		return fmt.Errorf("line %d: command must be a string or a list of strings", n.Line)
	}
}

// shellQuote reproduces the quoting in cloud-init's util.shellify.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// lines returns the non-skipped shell lines of a command list.
func lines(cmds []Command) []string {
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		if !c.Skip {
			out = append(out, c.Line)
		}
	}
	return out
}

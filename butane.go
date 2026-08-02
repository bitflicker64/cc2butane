package cc2butane

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// The structs below are the subset of the Butane "flatcar" v1.1.0 schema this
// spike emits. They are deliberately a private mirror of
// github.com/coreos/butane/base/v0_5 rather than the real types: the upstream
// structs carry no omitempty tags, so marshalling them would emit every field
// of the schema. Correctness of the emitted YAML is not assumed from these
// definitions; it is checked by running the output through the real Butane
// library (see validate_test.go).
//
// flatcar 1.1.0 is the variant/version pair that Butane translates to Ignition
// spec 3.4: butane v0.29.0, config/config.go:81 registers
// RegisterTranslator("flatcar", "1.1.0", flatcar1_1.ToIgn3_4Bytes).

const (
	// Variant is the Butane variant emitted.
	Variant = "flatcar"
	// Version is the Butane spec version emitted; it translates to Ignition 3.4.
	Version = "1.1.0"
)

// Config is a Butane config document.
type Config struct {
	Variant string   `yaml:"variant"`
	Version string   `yaml:"version"`
	Passwd  *Passwd  `yaml:"passwd,omitempty"`
	Storage *Storage `yaml:"storage,omitempty"`
	Systemd *Systemd `yaml:"systemd,omitempty"`
}

// Passwd holds account configuration.
type Passwd struct {
	Users []PasswdUser `yaml:"users,omitempty"`
}

// PasswdUser is one entry of passwd.users.
type PasswdUser struct {
	Name              string   `yaml:"name"`
	Gecos             string   `yaml:"gecos,omitempty"`
	Groups            []string `yaml:"groups,omitempty"`
	HomeDir           string   `yaml:"home_dir,omitempty"`
	PasswordHash      string   `yaml:"password_hash,omitempty"`
	PrimaryGroup      string   `yaml:"primary_group,omitempty"`
	Shell             string   `yaml:"shell,omitempty"`
	SSHAuthorizedKeys []string `yaml:"ssh_authorized_keys,omitempty"`
}

// Storage holds filesystem configuration.
type Storage struct {
	Directories []Directory `yaml:"directories,omitempty"`
	Files       []File      `yaml:"files,omitempty"`
}

// Directory is one entry of storage.directories.
type Directory struct {
	Path string `yaml:"path"`
	Mode *Mode  `yaml:"mode,omitempty"`
}

// File is one entry of storage.files.
//
// Append is a SIBLING of Contents, not a field inside it: butane v0.29.0,
// base/v0_5/schema.go:62-70 declares File.Append []Resource next to
// File.Contents Resource. A file may carry one or the other.
type File struct {
	Path      string     `yaml:"path"`
	Mode      *Mode      `yaml:"mode,omitempty"`
	User      *NodeName  `yaml:"user,omitempty"`
	Group     *NodeName  `yaml:"group,omitempty"`
	Overwrite *bool      `yaml:"overwrite,omitempty"`
	Contents  *Resource  `yaml:"contents,omitempty"`
	Append    []Resource `yaml:"append,omitempty"`
}

// Resource is file content, given inline or by source URL.
type Resource struct {
	Inline *string `yaml:"inline,omitempty"`
	Source *string `yaml:"source,omitempty"`
}

// NodeName names a user or group by name.
type NodeName struct {
	Name string `yaml:"name"`
}

// Systemd holds unit configuration.
type Systemd struct {
	Units []Unit `yaml:"units,omitempty"`
}

// Unit is one entry of systemd.units.
type Unit struct {
	Name     string `yaml:"name"`
	Enabled  *bool  `yaml:"enabled,omitempty"`
	Contents string `yaml:"contents,omitempty"`
}

// Mode is a file mode rendered as an octal YAML integer.
//
// Butane reads mode as a plain integer, so 420 and 0644 are the same value;
// rendering octal only makes the output readable by humans who think in
// permission bits.
type Mode int

// MarshalYAML implements yaml.Marshaler.
func (m Mode) MarshalYAML() (any, error) {
	return &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!int",
		Value: fmt.Sprintf("0%o", int(m)),
	}, nil
}

func modePtr(m int) *Mode {
	v := Mode(m)
	return &v
}

func strPtr(s string) *string { return &s }

func boolPtr(b bool) *bool { return &b }

// Marshal renders the config as Butane YAML.
func (c *Config) Marshal() ([]byte, error) {
	var buf yamlBuffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type yamlBuffer struct{ b []byte }

func (y *yamlBuffer) Write(p []byte) (int, error) {
	y.b = append(y.b, p...)
	return len(p), nil
}

func (y *yamlBuffer) Bytes() []byte { return y.b }

package cc2butane_test

import (
	"encoding/json"
	"strings"
	"testing"

	butane "github.com/coreos/butane/config"
	"github.com/coreos/butane/config/common"
	ign3_4 "github.com/coreos/ignition/v2/config/v3_4"

	"cc2butane"
)

// translate runs generated Butane YAML through the real Butane library and
// then parses the result with the real Ignition 3.4 parser. Any report entry
// at all -- error or warning -- fails the test.
func translate(t *testing.T, butaneYAML []byte) []byte {
	t.Helper()

	ignJSON, rpt, err := butane.TranslateBytes(butaneYAML, common.TranslateBytesOptions{
		Raw: true,
		// Inline resources are otherwise gzipped, which makes the resulting
		// Ignition impossible to eyeball. Correctness is unaffected.
		TranslateOptions: common.TranslateOptions{NoResourceAutoCompression: true},
	})
	if err != nil {
		t.Fatalf("butane translation failed: %v\nreport:\n%s\ninput:\n%s", err, rpt.String(), butaneYAML)
	}
	if len(rpt.Entries) != 0 {
		t.Fatalf("butane translation produced report entries:\n%s\ninput:\n%s", rpt.String(), butaneYAML)
	}

	cfg, irpt, err := ign3_4.Parse(ignJSON)
	if err != nil {
		t.Fatalf("ignition 3.4 parse failed: %v\nreport:\n%s", err, irpt.String())
	}
	if len(irpt.Entries) != 0 {
		t.Fatalf("ignition 3.4 parse produced report entries:\n%s", irpt.String())
	}
	if got := cfg.Ignition.Version; got != "3.4.0" {
		t.Fatalf("ignition version = %q, want 3.4.0", got)
	}
	return ignJSON
}

// TestGeneratedConfigsAreValidIgnition is the load-bearing test: everything
// this transpiler can emit must survive the real Butane library and come out
// as valid Ignition 3.4 with an empty report.
func TestGeneratedConfigsAreValidIgnition(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{
			name: "write_files only",
			in: `#cloud-config
write_files:
- path: /etc/plain.conf
  content: |
    hello
`,
		},
		{
			name: "write_files with owner, mode, append and base64",
			in: `#cloud-config
write_files:
- path: /etc/owned.conf
  owner: core:core
  permissions: '0600'
  content: secret
- path: /etc/appended.conf
  append: true
  content: |
    extra line
- path: /etc/binary.bin
  encoding: base64
  permissions: '0644'
  content: aGVsbG8gd29ybGQK
`,
		},
		{
			name: "users with sudo",
			in: `#cloud-config
users:
- name: capi
  gecos: CAPI user
  groups: sudo, docker
  homedir: /home/capi
  shell: /bin/bash
  primary_group: capi
  passwd: $6$rounds=4096$abcdefgh$hash
  sudo: ALL=(ALL) NOPASSWD:ALL
  ssh_authorized_keys:
  - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5 capi@example
`,
		},
		{
			name: "runcmd only",
			in: `#cloud-config
runcmd:
- echo one
- [echo, two, "three four"]
`,
		},
		{
			name: "bootcmd and runcmd",
			in: `#cloud-config
bootcmd:
- echo early
runcmd:
- echo late
`,
		},
		{
			name: "everything together",
			in: `## template: jinja
#cloud-config
write_files:
- path: /etc/kubernetes/pki/ca.crt
  owner: root:root
  permissions: '0640'
  content: |
    -----BEGIN CERTIFICATE-----
    MIIBkTCB+w==
    -----END CERTIFICATE-----
users:
- name: capi
  sudo: ALL=(ALL) NOPASSWD:ALL
bootcmd:
- echo early
runcmd:
- echo late
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, mode := range []struct {
				name string
				opts cc2butane.Options
			}{
				{"continue", withFailure(cc2butane.FailureContinue)},
				{"abort", withFailure(cc2butane.FailureAbort)},
				{"continue-report", withFailure(cc2butane.FailureContinueReport)},
				{"remain-after-exit", withGuard(cc2butane.GuardRemainAfterExit)},
			} {
				t.Run(mode.name, func(t *testing.T) {
					res, err := cc2butane.Convert([]byte(tc.in), mode.opts)
					if err != nil {
						t.Fatalf("Convert: %v", err)
					}
					translate(t, res.Butane)
				})
			}
		})
	}
}

// TestBase64ContentRoundTrips checks that base64 write_files content reaches
// Ignition byte-for-byte through the data URL.
func TestBase64ContentRoundTrips(t *testing.T) {
	res, err := cc2butane.Convert([]byte(`#cloud-config
write_files:
- path: /etc/binary.bin
  encoding: base64
  content: aGVsbG8gd29ybGQK
`), cc2butane.DefaultOptions())
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	ignJSON := translate(t, res.Butane)

	var cfg struct {
		Storage struct {
			Files []struct {
				Path     string `json:"path"`
				Contents struct {
					Source string `json:"source"`
				} `json:"contents"`
			} `json:"files"`
		} `json:"storage"`
	}
	if err := json.Unmarshal(ignJSON, &cfg); err != nil {
		t.Fatalf("unmarshal ignition: %v", err)
	}
	if len(cfg.Storage.Files) != 1 {
		t.Fatalf("got %d files, want 1", len(cfg.Storage.Files))
	}
	src := cfg.Storage.Files[0].Contents.Source
	if !strings.Contains(src, "aGVsbG8gd29ybGQK") {
		t.Errorf("ignition source %q does not carry the original base64 payload", src)
	}
}

// TestIgnitionAcceptsTmpAndRunPaths records what Ignition actually does with
// destinations under /tmp and /run. The clc.go package comment says Ignition
// cannot place files there the way cloud-init does; this pins down whether
// that is a validation error or a silent no-op.
func TestIgnitionAcceptsTmpAndRunPaths(t *testing.T) {
	res, err := cc2butane.Convert([]byte(`#cloud-config
write_files:
- path: /tmp/marker
  content: x
- path: /run/cluster-api/placeholder
  content: y
`), cc2butane.DefaultOptions())
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	if len(res.Warnings) != 2 {
		t.Errorf("got %d warnings, want 2 (one per tmpfs path): %v", len(res.Warnings), res.Warnings)
	}

	// The point of the assertion: Butane and Ignition accept these paths
	// without complaint. Nothing in the toolchain will tell an operator that
	// the files are useless, which is why the transpiler warns.
	translate(t, res.Butane)
}

func withFailure(f cc2butane.FailureMode) cc2butane.Options {
	o := cc2butane.DefaultOptions()
	o.Failure = f
	return o
}

func withGuard(g cc2butane.GuardMode) cc2butane.Options {
	o := cc2butane.DefaultOptions()
	o.Guard = g
	return o
}

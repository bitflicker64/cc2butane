package cc2butane_test

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cc2butane"
)

var update = flag.Bool("update", false, "rewrite golden files")

// TestGolden is the table-driven cloud-config in / Butane YAML out suite.
// Each case reads testdata/<name>.yaml and compares against
// testdata/<name>.butane.yaml.
func TestGolden(t *testing.T) {
	cases := []string{
		"write_files",
		"users",
		"runcmd",
		"bootcmd_and_runcmd",
		"capi_worker",
	}

	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			in, err := os.ReadFile(filepath.Join("testdata", name+".yaml"))
			if err != nil {
				t.Fatalf("read input: %v", err)
			}

			res, err := cc2butane.Convert(in, cc2butane.DefaultOptions())
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}

			golden := filepath.Join("testdata", name+".butane.yaml")
			if *update {
				if err := os.WriteFile(golden, res.Butane, 0o644); err != nil {
					t.Fatalf("write golden: %v", err)
				}
				return
			}

			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("read golden (run with -update to create): %v", err)
			}
			if string(res.Butane) != string(want) {
				t.Errorf("output differs from %s\n--- got ---\n%s\n--- want ---\n%s", golden, res.Butane, want)
			}

			// Every golden output must also be real, valid Ignition.
			translate(t, res.Butane)
		})
	}
}

// TestShellifyParity checks the runcmd quoting against cloud-init's
// util.shellify: a string element goes through verbatim, a list element is
// single-quoted word by word with embedded quotes escaped as '\”.
func TestShellifyParity(t *testing.T) {
	res, err := cc2butane.Convert([]byte(`#cloud-config
runcmd:
- echo raw > /etc/x && echo done
- [echo, "it's", "a b"]
- null
`), cc2butane.DefaultOptions())
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	body := fileContents(t, res.Config, "/etc/cc2butane/runcmd.sh")

	for _, want := range []string{
		"echo raw > /etc/x && echo done\n",
		`'echo' 'it'\''s' 'a b'` + "\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("script missing %q:\n%s", want, body)
		}
	}
	// A nil element is skipped entirely by shellify, so it must not leave a
	// stray line behind.
	if strings.Contains(body, "null") {
		t.Errorf("nil command should be skipped:\n%s", body)
	}
}

// TestPermissionsDecoding pins the two cloud-init rules from
// cc_write_files.decode_perms: a string is octal, an int is decimal.
func TestPermissionsDecoding(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"permissions: '0600'", "mode: 0600"}, // octal string
		{"permissions: 0600", "mode: 0600"},   // YAML octal literal
		{"permissions: 644", "mode: 01204"},   // decimal int, cloud-init footgun
		{"", "mode: 0644"},                    // DEFAULT_PERMS
	}
	for _, tc := range cases {
		src := "#cloud-config\nwrite_files:\n- path: /etc/x\n  content: y\n"
		if tc.in != "" {
			src += "  " + tc.in + "\n"
		}
		res, err := cc2butane.Convert([]byte(src), cc2butane.DefaultOptions())
		if err != nil {
			t.Fatalf("Convert(%q): %v", tc.in, err)
		}
		if !strings.Contains(string(res.Butane), tc.want) {
			t.Errorf("input %q: want %q in output:\n%s", tc.in, tc.want, res.Butane)
		}
	}
}

// TestAppendIsSiblingOfContents guards the schema detail that append and
// contents are peers on a Butane file, not nested.
func TestAppendIsSiblingOfContents(t *testing.T) {
	res, err := cc2butane.Convert([]byte(`#cloud-config
write_files:
- path: /etc/appended
  append: true
  content: more
`), cc2butane.DefaultOptions())
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}
	out := string(res.Butane)
	if strings.Contains(out, "contents:") {
		t.Errorf("appending file must not emit contents:\n%s", out)
	}
	if !strings.Contains(out, "append:\n        - inline: more") {
		t.Errorf("append must be a top-level list of resources:\n%s", out)
	}
	// Ignition rejects overwrite=true with no source, so an appending file
	// must not carry overwrite.
	if strings.Contains(out, "overwrite:") {
		t.Errorf("appending file must not set overwrite:\n%s", out)
	}
	translate(t, res.Butane)
}

// TestJinja covers header stripping and refusal of live constructs.
func TestJinja(t *testing.T) {
	t.Run("header stripped", func(t *testing.T) {
		res, err := cc2butane.Convert([]byte("## template: jinja\n#cloud-config\nruncmd:\n- echo hi\n"),
			cc2butane.DefaultOptions())
		if err != nil {
			t.Fatalf("Convert: %v", err)
		}
		if strings.Contains(string(res.Butane), "template: jinja") {
			t.Errorf("jinja header leaked into output")
		}
	})

	for _, tc := range []struct {
		name, src, wantSubstr string
	}{
		{
			name:       "expression refused",
			src:        "## template: jinja\n#cloud-config\nruncmd:\n- echo {{ ds.meta_data.local_hostname }}\n",
			wantSubstr: "expression",
		},
		{
			name:       "statement refused",
			src:        "## template: jinja\n#cloud-config\nruncmd:\n- echo a\n{% if x %}\n",
			wantSubstr: "statement",
		},
		{
			name:       "comment refused",
			src:        "## template: jinja\n#cloud-config\n{# a note #}\nruncmd:\n- echo a\n",
			wantSubstr: "comment",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := cc2butane.Convert([]byte(tc.src), cc2butane.DefaultOptions())
			if err == nil {
				t.Fatalf("expected an error")
			}
			if !strings.Contains(err.Error(), tc.wantSubstr) {
				t.Errorf("error %q does not name the construct %q", err, tc.wantSubstr)
			}
			if !strings.Contains(err.Error(), "line") {
				t.Errorf("error %q does not give a location", err)
			}
		})
	}

	t.Run("no header means no scan", func(t *testing.T) {
		// Without the header cloud-init would not render this either, so a
		// brace sequence is just data.
		res, err := cc2butane.Convert([]byte("#cloud-config\nwrite_files:\n- path: /etc/x\n  content: \"{{ not a template }}\"\n"),
			cc2butane.DefaultOptions())
		if err != nil {
			t.Fatalf("Convert: %v", err)
		}
		if !strings.Contains(string(res.Butane), "{{ not a template }}") {
			t.Errorf("content should pass through untouched:\n%s", res.Butane)
		}
	})
}

// TestUnsupportedKeysRejected checks that keys carrying real boot behaviour
// fail loudly instead of vanishing.
func TestUnsupportedKeysRejected(t *testing.T) {
	_, err := cc2butane.Convert([]byte(`#cloud-config
runcmd:
- echo hi
ntp:
  enabled: true
disk_setup:
  /dev/sdb: {}
`), cc2butane.DefaultOptions())
	if err == nil {
		t.Fatalf("expected an error for unsupported keys")
	}
	for _, want := range []string{"ntp", "disk_setup"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestOwnerParsing covers the "user:group" forms clc.go's parseOwner handles.
func TestOwnerParsing(t *testing.T) {
	cases := []struct{ owner, want string }{
		{"root:root", "user:\n        name: root\n      group:\n        name: root"},
		{"root", "user:\n        name: root"},
		{"", ""},
	}
	for _, tc := range cases {
		res, err := cc2butane.Convert([]byte("#cloud-config\nwrite_files:\n- path: /etc/x\n  content: y\n  owner: "+tc.owner+"\n"),
			cc2butane.DefaultOptions())
		if err != nil {
			t.Fatalf("Convert(%q): %v", tc.owner, err)
		}
		out := string(res.Butane)
		if tc.want == "" {
			if strings.Contains(out, "user:") || strings.Contains(out, "group:") {
				t.Errorf("owner %q should emit neither user nor group:\n%s", tc.owner, out)
			}
			continue
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("owner %q: want %q in:\n%s", tc.owner, tc.want, out)
		}
	}
}

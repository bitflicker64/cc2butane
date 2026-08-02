package cc2butane_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"cc2butane"
)

// The tests in this file are the empirical half of the spike. They do not
// assert on generated text; they run the generated artifacts and record what
// actually happens, so the tradeoffs written up in NOTES.md are measured
// rather than assumed.

// fileContents returns the inline contents of a generated file.
func fileContents(t *testing.T, cfg *cc2butane.Config, path string) string {
	t.Helper()
	if cfg.Storage == nil {
		t.Fatalf("no storage section")
	}
	for _, f := range cfg.Storage.Files {
		if f.Path == path {
			if f.Contents == nil || f.Contents.Inline == nil {
				t.Fatalf("file %s has no inline contents", path)
			}
			return *f.Contents.Inline
		}
	}
	t.Fatalf("file %s not found", path)
	return ""
}

// unitContents returns the contents of a generated unit.
func unitContents(t *testing.T, cfg *cc2butane.Config, name string) string {
	t.Helper()
	if cfg.Systemd == nil {
		t.Fatalf("no systemd section")
	}
	for _, u := range cfg.Systemd.Units {
		if u.Name == name {
			return u.Contents
		}
	}
	t.Fatalf("unit %s not found", name)
	return ""
}

// TestFailureSemantics runs a generated runcmd script whose middle command
// fails, under each failure mode, and records which commands ran and what the
// script exited with.
//
// The reference behaviour is cloud-init's: util.shellify (cloud-init a819f4a2,
// cloudinit/util.py:2366-2368) writes "#!/bin/sh" and the commands, with no
// "set -e", so later commands still run and the exit status is the status of
// the last command alone.
func TestFailureSemantics(t *testing.T) {
	const cc = `#cloud-config
runcmd:
- echo one
- false
- echo three
`

	cases := []struct {
		name     string
		mode     cc2butane.FailureMode
		wantRan  []string
		wantExit int
	}{
		{
			// Cloud-init parity. Note wantExit is 0: "echo three" succeeded,
			// and its status is the script's status, so the earlier failure is
			// completely invisible to systemd.
			name:     "continue",
			mode:     cc2butane.FailureContinue,
			wantRan:  []string{"one", "three"},
			wantExit: 0,
		},
		{
			// clc.go parity. "echo three" never runs.
			name:     "abort",
			mode:     cc2butane.FailureAbort,
			wantRan:  []string{"one"},
			wantExit: 1,
		},
		{
			// Runs everything like cloud-init but surfaces the failure.
			name:     "continue-report",
			mode:     cc2butane.FailureContinueReport,
			wantRan:  []string{"one", "three"},
			wantExit: 1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			opts := cc2butane.DefaultOptions()
			opts.Failure = tc.mode
			opts.ScriptDir = dir
			opts.StateDir = filepath.Join(dir, "state")

			res, err := cc2butane.Convert([]byte(cc), opts)
			if err != nil {
				t.Fatalf("Convert: %v", err)
			}

			script := filepath.Join(dir, "runcmd.sh")
			body := fileContents(t, res.Config, script)
			if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
				t.Fatalf("write script: %v", err)
			}

			out, err := exec.Command("/bin/sh", script).CombinedOutput()
			exit := 0
			if ee, ok := err.(*exec.ExitError); ok {
				exit = ee.ExitCode()
			} else if err != nil {
				t.Fatalf("running script: %v", err)
			}

			var ran []string
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if line = strings.TrimSpace(line); line != "" {
					ran = append(ran, line)
				}
			}
			if strings.Join(ran, ",") != strings.Join(tc.wantRan, ",") {
				t.Errorf("commands that ran = %v, want %v (output: %q)", ran, tc.wantRan, out)
			}
			if (exit == 0) != (tc.wantExit == 0) {
				t.Errorf("exit status = %d, want %d", exit, tc.wantExit)
			}
		})
	}
}

// TestContinueReportLosesShellState measures the cost of FailureContinueReport:
// because each command runs in a subshell, state set by one command is not
// visible to the next, which is a real behaviour change from cloud-init.
func TestContinueReportLosesShellState(t *testing.T) {
	const cc = `#cloud-config
runcmd:
- FOO=bar
- echo "FOO=[$FOO]"
`
	run := func(mode cc2butane.FailureMode) string {
		dir := t.TempDir()
		opts := cc2butane.DefaultOptions()
		opts.Failure = mode
		opts.ScriptDir = dir
		opts.StateDir = filepath.Join(dir, "state")

		res, err := cc2butane.Convert([]byte(cc), opts)
		if err != nil {
			t.Fatalf("Convert: %v", err)
		}
		script := filepath.Join(dir, "runcmd.sh")
		if err := os.WriteFile(script, []byte(fileContents(t, res.Config, script)), 0o700); err != nil {
			t.Fatalf("write script: %v", err)
		}
		out, _ := exec.Command("/bin/sh", script).CombinedOutput()
		return strings.TrimSpace(string(out))
	}

	if got := run(cc2butane.FailureContinue); got != "FOO=[bar]" {
		t.Errorf("continue mode: got %q, want %q (cloud-init keeps shell state across commands)", got, "FOO=[bar]")
	}
	if got := run(cc2butane.FailureContinueReport); got != "FOO=[]" {
		t.Errorf("continue-report mode: got %q, want %q (subshells drop the assignment)", got, "FOO=[]")
	}
}

// TestSentinelGuard checks the once-only mechanism end to end: the script
// creates the marker the unit gates on, and it does so before running the
// commands, so a failing run is not retried.
func TestSentinelGuard(t *testing.T) {
	const cc = `#cloud-config
runcmd:
- false
`
	dir := t.TempDir()
	state := filepath.Join(dir, "state")

	opts := cc2butane.DefaultOptions()
	opts.ScriptDir = dir
	opts.StateDir = state

	res, err := cc2butane.Convert([]byte(cc), opts)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}

	sentinel := filepath.Join(state, "runcmd.done")
	unit := unitContents(t, res.Config, "cc2butane-runcmd.service")
	if !strings.Contains(unit, "ConditionPathExists=!"+sentinel) {
		t.Fatalf("unit does not gate on the sentinel:\n%s", unit)
	}

	script := filepath.Join(dir, "runcmd.sh")
	if err := os.WriteFile(script, []byte(fileContents(t, res.Config, script)), 0o700); err != nil {
		t.Fatalf("write script: %v", err)
	}

	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("sentinel exists before the first run")
	}

	// The commands fail, and the sentinel must still be there afterwards:
	// cloud-init writes its semaphore before the module body runs
	// (cloud-init a819f4a2, cloudinit/helpers.py:83-96) and does not clear it
	// on failure (clear_on_fail defaults to false, helpers.py:64-71), so a
	// failed runcmd is not retried on the next boot.
	_ = exec.Command("/bin/sh", script).Run()

	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("sentinel missing after a failing run, so the unit would re-run: %v", err)
	}
}

// TestRemainAfterExitGuardIsNotPersistent records the difference between the
// two guard options: RemainAfterExit alone leaves nothing on disk, so the
// guard cannot survive a reboot.
func TestRemainAfterExitGuardIsNotPersistent(t *testing.T) {
	const cc = `#cloud-config
runcmd:
- echo hi
`
	dir := t.TempDir()
	state := filepath.Join(dir, "state")

	opts := cc2butane.DefaultOptions()
	opts.Guard = cc2butane.GuardRemainAfterExit
	opts.ScriptDir = dir
	opts.StateDir = state

	res, err := cc2butane.Convert([]byte(cc), opts)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}

	unit := unitContents(t, res.Config, "cc2butane-runcmd.service")
	if strings.Contains(unit, "ConditionPathExists") {
		t.Errorf("remain-after-exit guard should not emit ConditionPathExists:\n%s", unit)
	}
	if !strings.Contains(unit, "RemainAfterExit=yes") {
		t.Errorf("unit missing RemainAfterExit=yes:\n%s", unit)
	}

	script := filepath.Join(dir, "runcmd.sh")
	body := fileContents(t, res.Config, script)
	if strings.Contains(body, "runcmd.done") {
		t.Errorf("remain-after-exit guard should not write a sentinel:\n%s", body)
	}
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatalf("write script: %v", err)
	}
	if err := exec.Command("/bin/sh", script).Run(); err != nil {
		t.Fatalf("script failed: %v", err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Errorf("state directory was created; nothing should persist in this mode")
	}
}

// TestBootcmdIsUnguarded pins the frequency difference: cloud-init's cc_bootcmd
// declares PER_ALWAYS, so bootcmd must run on every boot and must not be given
// a once-only guard, while runcmd is PER_INSTANCE and must be guarded.
func TestBootcmdIsUnguarded(t *testing.T) {
	res, err := cc2butane.Convert([]byte(`#cloud-config
bootcmd:
- echo early
runcmd:
- echo late
`), cc2butane.DefaultOptions())
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}

	boot := unitContents(t, res.Config, "cc2butane-bootcmd.service")
	if strings.Contains(boot, "ConditionPathExists") {
		t.Errorf("bootcmd unit must not be guarded (cc_bootcmd is PER_ALWAYS):\n%s", boot)
	}
	run := unitContents(t, res.Config, "cc2butane-runcmd.service")
	if !strings.Contains(run, "ConditionPathExists=!") {
		t.Errorf("runcmd unit must be guarded (cc_scripts_user is PER_INSTANCE):\n%s", run)
	}
	if !strings.Contains(run, "After=cc2butane-bootcmd.service") {
		t.Errorf("runcmd unit must be ordered after the bootcmd unit:\n%s", run)
	}
}

// TestSystemdAnalyzeVerify runs the generated units through systemd's own
// verifier. The scripts are materialised at the paths the units reference so
// that ExecStart resolves and the check is not weakened.
func TestSystemdAnalyzeVerify(t *testing.T) {
	bin, err := exec.LookPath("systemd-analyze")
	if err != nil {
		t.Skip("systemd-analyze not available")
	}

	dir := t.TempDir()
	opts := cc2butane.DefaultOptions()
	opts.ScriptDir = dir
	opts.StateDir = filepath.Join(dir, "state")

	res, err := cc2butane.Convert([]byte(`#cloud-config
bootcmd:
- echo early
runcmd:
- echo late
`), opts)
	if err != nil {
		t.Fatalf("Convert: %v", err)
	}

	for _, kind := range []string{"bootcmd", "runcmd"} {
		p := filepath.Join(dir, kind+".sh")
		if err := os.WriteFile(p, []byte(fileContents(t, res.Config, p)), 0o700); err != nil {
			t.Fatalf("write script: %v", err)
		}
	}

	var units []string
	for _, u := range res.Config.Systemd.Units {
		p := filepath.Join(dir, u.Name)
		if err := os.WriteFile(p, []byte(u.Contents), 0o644); err != nil {
			t.Fatalf("write unit: %v", err)
		}
		units = append(units, p)
	}

	out, err := exec.Command(bin, append([]string{"verify"}, units...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("systemd-analyze verify failed: %v\n%s", err, out)
	}
	// verify exits 0 for warnings too, so inspect the text as well. Only lines
	// naming our own units matter: verify also walks the host's unit tree and
	// reports unrelated problems there.
	t.Logf("systemd-analyze verify output:\n%s", out)
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, opts.UnitPrefix+"-") {
			continue
		}
		if strings.Contains(line, "Failed to") || strings.Contains(line, "Unknown key") ||
			strings.Contains(line, "Unknown section") || strings.Contains(line, "Invalid") ||
			strings.Contains(line, "not executable") {
			t.Errorf("systemd-analyze verify reported a problem: %s", line)
		}
	}
}

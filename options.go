package cc2butane

import "path"

// FailureMode selects what a synthesized command script does when one of the
// commands exits non-zero.
type FailureMode int

const (
	// FailureContinue runs every command regardless of earlier failures. This
	// is cloud-init's real behaviour: util.shellify emits "#!/bin/sh" and
	// nothing else, with no "set -e" (cloud-init a819f4a2,
	// cloudinit/util.py:2366-2368). The script's exit status is therefore the
	// status of the LAST command only, so an early failure is invisible to the
	// caller. This is the default because it preserves the semantics of an
	// existing cloud-config.
	FailureContinue FailureMode = iota

	// FailureAbort stops at the first failing command via "set -e". This is
	// what CAPI's existing Ignition path does for its single special case
	// (cluster-api ca5c3054, bootstrap/kubeadm/pkg/ignition/clc/clc.go:215).
	// It does NOT match cloud-init.
	FailureAbort

	// FailureContinueReport runs every command like FailureContinue but
	// remembers the first non-zero status and exits with it, so systemd sees a
	// failed unit. Each command runs in a subshell, which is the cost: state
	// changes such as "export" or "cd" no longer leak into later commands the
	// way they do under cloud-init.
	FailureContinueReport
)

// GuardMode selects how a synthesized unit avoids running more than once.
type GuardMode int

const (
	// GuardSentinel writes a marker file under the state directory and gates
	// the unit on ConditionPathExists=!<marker>. The marker lives on the root
	// filesystem, so the guard survives reboots. This matches cloud-init's
	// once-per-instance semaphore.
	GuardSentinel GuardMode = iota

	// GuardRemainAfterExit relies only on Type=oneshot plus
	// RemainAfterExit=yes. systemd keeps the unit "active" once it has run, so
	// nothing re-triggers it within a boot, but that state lives in systemd's
	// runtime memory and is gone after a reboot. Provided for comparison; it
	// does not give once-per-instance semantics.
	GuardRemainAfterExit
)

// Options controls the lowering.
type Options struct {
	// Failure selects the command-script failure semantics.
	Failure FailureMode
	// Guard selects the once-only mechanism for runcmd.
	Guard GuardMode
	// UnitPrefix prefixes synthesized unit and script names.
	UnitPrefix string
	// ScriptDir is where synthesized scripts are written.
	ScriptDir string
	// StateDir is where sentinel files are written. It must be on the root
	// filesystem: Ignition runs before /run and /tmp are mounted, so a
	// sentinel there would not behave as a persistent marker.
	StateDir string
}

// DefaultOptions returns the defaults: cloud-init failure parity and a
// persistent sentinel.
func DefaultOptions() Options {
	return Options{
		Failure:    FailureContinue,
		Guard:      GuardSentinel,
		UnitPrefix: "cc2butane",
		ScriptDir:  "/etc/cc2butane",
		StateDir:   "/var/lib/cc2butane",
	}
}

func (o *Options) applyDefaults() {
	d := DefaultOptions()
	if o.UnitPrefix == "" {
		o.UnitPrefix = d.UnitPrefix
	}
	if o.ScriptDir == "" {
		o.ScriptDir = d.ScriptDir
	}
	if o.StateDir == "" {
		o.StateDir = d.StateDir
	}
}

func (o Options) unitName(kind string) string { return o.UnitPrefix + "-" + kind + ".service" }

func (o Options) scriptPath(kind string) string { return path.Join(o.ScriptDir, kind+".sh") }

func (o Options) sentinelPath(kind string) string { return path.Join(o.StateDir, kind+".done") }

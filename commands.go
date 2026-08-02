package cc2butane

import (
	"fmt"
	"strings"
)

// Script mode for synthesized command scripts. cloud-init writes its runcmd
// script with mode 0700 (cc_runcmd.py calls util.write_file(out_fn, content,
// 0o700)); the same is used here.
const scriptMode = 0o700

// kind names for the two command lists.
const (
	kindBoot = "bootcmd"
	kindRun  = "runcmd"
)

// lowerCommands turns a command list into a script file plus a systemd unit.
//
// once controls whether a persistent guard is emitted. It is true for runcmd
// and false for bootcmd, because the two modules have different frequencies in
// cloud-init:
//
//	cc_runcmd      frequency: PER_INSTANCE (cc_runcmd.py meta)
//	cc_scripts_user frequency: PER_INSTANCE (cc_scripts_user.py meta) -- this is
//	                the module that actually executes the runcmd script
//	cc_bootcmd     frequency: PER_ALWAYS   (cc_bootcmd.py:29 and :20)
//
// so bootcmd runs on every boot and must NOT be guarded.
func (o Options) lowerCommands(kind string, cmds []string, once bool, haveBoot bool) (File, Unit) {
	script := o.script(kind, cmds, once)
	file := File{
		Path:      o.scriptPath(kind),
		Mode:      modePtr(scriptMode),
		Overwrite: boolPtr(true),
		Contents:  &Resource{Inline: strPtr(script)},
	}
	return file, o.unit(kind, once, haveBoot)
}

// script renders the shell script for a command list.
func (o Options) script(kind string, cmds []string, once bool) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("# Lowered from cloud-config \"" + kind + "\".\n")

	switch o.Failure {
	case FailureAbort:
		b.WriteString("# Failure mode: abort. Diverges from cloud-init, which does not set -e.\n")
		b.WriteString("set -e\n")
	case FailureContinueReport:
		b.WriteString("# Failure mode: continue, but report the first failure as the exit status.\n")
		b.WriteString("# Each command runs in a subshell, so cd/export do not carry over.\n")
	default:
		b.WriteString("# Failure mode: continue. Matches cloud-init: util.shellify emits no set -e,\n")
		b.WriteString("# so a failing command does not stop the ones after it.\n")
	}

	if once && o.Guard == GuardSentinel {
		sentinel := o.sentinelPath(kind)
		b.WriteString("# Once-only marker. Created BEFORE the commands run, mirroring cloud-init:\n")
		b.WriteString("# the semaphore is written before the module body executes and is not\n")
		b.WriteString("# cleared when the body raises, so a failed run is not retried.\n")
		b.WriteString("mkdir -p " + shellQuote(o.StateDir) + "\n")
		b.WriteString(": > " + shellQuote(sentinel) + "\n")
	}
	b.WriteString("\n")

	if o.Failure == FailureContinueReport {
		b.WriteString("__rc=0\n")
		b.WriteString("__note() { if [ \"$__rc\" -eq 0 ]; then __rc=$1; fi; }\n")
		for _, c := range cmds {
			b.WriteString("( " + c + " ) || __note $?\n")
		}
		b.WriteString("exit \"$__rc\"\n")
		return b.String()
	}

	for _, c := range cmds {
		b.WriteString(c + "\n")
	}
	return b.String()
}

// unit renders the systemd unit for a command list.
func (o Options) unit(kind string, once bool, haveBoot bool) Unit {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString(fmt.Sprintf("Description=Lowered cloud-config %s\n", kind))

	if kind == kindBoot {
		// cloud-init runs bootcmd from the network stage, whose unit declares
		// Before=network-online.target (cloud-init a819f4a2,
		// systemd/cloud-init-network.service.tmpl). Mirroring that placement
		// keeps bootcmd early, before anything that waits for the network.
		b.WriteString("After=local-fs.target\n")
		b.WriteString("Before=network-online.target\n")
	} else {
		// cloud-init executes the runcmd script from cc_scripts_user, which
		// runs in the final stage. cloud-final.service declares
		// "After=network-online.target time-sync.target cloud-config.service
		// rc-local.service" and "Wants=network-online.target"
		// (cloud-init a819f4a2, systemd/cloud-final.service).
		//
		// cloud-final.service also declares After=multi-user.target. That is
		// not reproduced here: this unit is WantedBy=multi-user.target, and
		// ordering it after the target it is pulled in by would stall the
		// target rather than order the unit. cloud-init gets away with it
		// because cloud-final is WantedBy=cloud-init.target instead.
		b.WriteString("After=network-online.target\n")
		b.WriteString("After=time-sync.target\n")
		b.WriteString("Wants=network-online.target\n")
		if haveBoot {
			// Explicit edge. Relying on the transitive
			// bootcmd -> network-online.target -> runcmd path would work only
			// while network-online.target is actually part of the transaction.
			b.WriteString("After=" + o.unitName(kindBoot) + "\n")
		}
	}

	if once && o.Guard == GuardSentinel {
		b.WriteString("ConditionPathExists=!" + o.sentinelPath(kind) + "\n")
	}

	b.WriteString("\n[Service]\n")
	b.WriteString("Type=oneshot\n")
	// RemainAfterExit keeps the unit active after ExecStart returns, which is
	// what makes After= on it mean "after the commands finished" rather than
	// "after it was started".
	b.WriteString("RemainAfterExit=yes\n")
	b.WriteString("ExecStart=" + o.scriptPath(kind) + "\n")
	b.WriteString("StandardOutput=journal+console\n")

	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")

	return Unit{
		Name:     o.unitName(kind),
		Enabled:  boolPtr(true),
		Contents: b.String(),
	}
}

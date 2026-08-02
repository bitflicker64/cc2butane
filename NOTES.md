# Notes

What I read, what I ran, and what I concluded. Every claim points at a file and
line I actually opened. Where I could not work something out from the source, it
says so.

Revisions:

- cluster-api `ca5c3054b8d6d5c47de3f1d372992f5d4fcd2cec`
- cloud-init `a819f4a295f9463bed9c486be90af50d085b3a52`
- butane `v0.29.0`, ignition `v2.26.0` (Go modules)

---

## 0. The clc.go special case, and where the mv sits

`bootstrap/kubeadm/pkg/ignition/clc/clc.go` writes two files and one unit:

- `/etc/kubeadm.sh`, mode `0700` (clc.go:212-214)
- `/etc/kubeadm.yml`, mode `0600` (clc.go:226-231)
- `kubeadm.service`, `Type=oneshot`, `ConditionPathExists=/etc/kubeadm.yml`,
  `After=network.target`, `WantedBy=multi-user.target` (clc.go:93-107)

The script body, clc.go:215-225, in order:

```
215       set -e
216-218   {{ range .PreKubeadmCommands }}
220       {{ .KubeadmCommand }}
221       mkdir -p /run/cluster-api && echo success > /run/cluster-api/bootstrap-success.complete
222       mv /etc/kubeadm.yml /tmp/
223-225   {{ range .PostKubeadmCommands }}
```

The `mv` sits after the kubeadm command and after the success marker, but before
the post-kubeadm commands. Put that together with the `set -e` on line 215 and
there is a retry boundary in the middle of the script:

| what fails | reaches the mv? | `/etc/kubeadm.yml` next boot | unit re-runs? |
|---|---|---|---|
| a pre-kubeadm command | no | still there | yes, retried |
| the kubeadm command | no | still there | yes, retried |
| a post-kubeadm command | yes | gone | no |

So clc.go retries the whole script, pre-kubeadm commands included, until the
join succeeds. Those pre-kubeadm commands therefore have to be idempotent. A
post-kubeadm failure is permanent.

That looks deliberate to me, but I want to be clear it is my reading. The
package comment (clc.go:19-35) only explains that the `mv` makes the script run
once. It says nothing about retry, and nothing in the file marks the placement
as load-bearing.

One thing that confused me at first: the `/tmp` destination does not matter.
What stops the re-run is that `/etc/kubeadm.yml` is gone from `/etc`. Moving it
to a tmpfs just means the copy does not sit on disk forever. clc.go:24-27 says
this in prose.

---

## 1. Failure semantics: set -e or continue-on-error?

cloud-init is continue-on-error. At four separate levels. `set -e` does not
match it, which means the existing clc.go special case already diverges from the
cloud-init path it says it is aligning with.

The thing that took me longest to find is that `runcmd` is not executed by the
module that reads it. The chain:

1. `cc_runcmd` only writes a script. `cc_runcmd.py:44-48` shellifies the list and
   writes it to `<instance>/scripts/runcmd` with mode `0700`. It executes
   nothing. Frequency is `PER_INSTANCE` (cc_runcmd.py:30).

2. `util.shellify` emits no `set -e`. `util.py:2359-2393`. The whole header is
   one line, `content += "#!/bin/sh\n"` at util.py:2366-2368, then one line per
   element. No `set -e`, no `set -o pipefail`, no trap. I grepped all of
   `cloudinit/` for `set -e` and got nothing back.

   Element handling in the same function: a `str` goes in verbatim
   (util.py:2380-2382); a `list` or `tuple` has every word single-quoted with
   embedded quotes escaped as `'\''` and joined with spaces (util.py:2374-2379);
   `None`, which is what a bare YAML comment decodes to, is skipped completely
   (util.py:2384-2385).

3. `cc_scripts_user` executes it and swallows per-script failures.
   `cc_scripts_user.py:36-38` calls `subp.runparts` on the instance scripts
   directory. Frequency `PER_INSTANCE` (cc_scripts_user.py:23). `runparts`
   (`subp.py:350-389`) runs each executable, catches `ProcessExecutionError`,
   appends the name to `failed`, and moves on to the next script
   (subp.py:370-374). Only after the loop does it raise `RuntimeError`
   (subp.py:385-389).

4. A failing module does not stop later modules. `config/modules.py:_run_modules`
   wraps each one in `try/except Exception`, logs, appends to `failures`, and
   continues (modules.py:307-310).

When command N of `runcmd` fails, commands N+1 onwards still run. The script's
exit status is whatever the last command returned.

`bootcmd` works the same way. `cc_bootcmd.py:43` shellifies, `cc_bootcmd.py:53`
runs `["/bin/sh", tmpf.name]`. Plain `sh`, no `-e`.

### What I measured

`TestFailureSemantics` builds a `runcmd` of `echo one` / `false` / `echo three`,
generates the script, and runs it under `/bin/sh` on the test host:

| mode | commands that ran | script exit status |
|---|---|---|
| `continue` (default, cloud-init parity) | `one`, `three` | 0 |
| `abort` (`set -e`, clc.go parity) | `one` | 1 |
| `continue-report` | `one`, `three` | 1 |

The first row is the one that surprised me. Under faithful cloud-init semantics
the script exits 0 even though a command failed, because `echo three` succeeded
and its status is the script's status. A synthesized systemd unit will report
success for a `runcmd` that half worked.

cloud-init does catch this, but only because `runparts` looks at each script's
exit status and raises. That signal lives in `runparts`. Once the script is the
entire unit, there is nothing left to notice.

### The tradeoff, and what I picked

`continue` is the default. It keeps the meaning of an existing cloud-config
intact. The cost is the row above: a failed command is invisible to systemd, and
later commands run against a machine that is not in the state they expect.

`abort` fails fast and reports honestly. The cost is that it quietly changes
behaviour of configs written against cloud-init. A `runcmd` whose third entry is
expected to fail harmlessly, say a probing `test` or a `systemctl stop` of
something that is not running, will now truncate the rest of bootstrap. With
hand-written `preKubeadmCommands` that is a real risk.

`continue-report` runs everything but exits with the first non-zero status, so
systemd sees the failure. It has a cost I did not anticipate until I ran it.
`TestContinueReportLosesShellState` shows it: `FOO=bar` followed by
`echo $FOO` prints `bar` under `continue` and prints nothing under
`continue-report`, because each command runs in a subshell. cloud-init's flat
script lets state carry between commands. This mode does not.

I defaulted to `continue` because a transpiler should not change what a config
means. If I were shipping this I would use `continue-report` and accept the lost
shell state, because a bootstrap failure that reports success is worse than a
lost `cd`.

---

## 2. Once-only guard, and where the sentinel goes

`ConditionPathExists` on a sentinel under `/var/lib`, written before the
commands run. `RemainAfterExit` on its own is not a once-only guard. And the
guard belongs on `runcmd` only.

### bootcmd and runcmd do not have the same frequency

This is the part the question as posed glosses over:

- `cc_runcmd`, `PER_INSTANCE` (cc_runcmd.py:30)
- `cc_scripts_user`, the module that actually executes the script,
  `PER_INSTANCE` (cc_scripts_user.py:23)
- `cc_bootcmd`, `PER_ALWAYS` (cc_bootcmd.py:22 and :28)

`PER_ALWAYS` bypasses the semaphore entirely. `has_run` returns `False`
immediately for it (helpers.py:99-101). So `bootcmd` runs on every boot, and
giving it a once-only guard would change its behaviour. This spike guards
`runcmd` and leaves `bootcmd` alone, which `TestBootcmdIsUnguarded` pins down.
Applying one guard uniformly to both lists would be wrong for one of them.

### Mark before running, and do not clear on failure

cloud-init writes its semaphore before the module body runs.
`FileSemaphores._acquire` (helpers.py:83-96) writes the file and then returns
the lock, and `Runners.run` (helpers.py:141-159) enters that lock before calling
the functor. On failure the file is cleared only if `clear_on_fail` is set
(helpers.py:64-71), and the module runner never sets it: modules.py:297-299
calls `cc.run(run_name, mod.handle, func_args, freq=freq)` with no
`clear_on_fail`, so it defaults to `False` (cloud.py:59).

A `runcmd` that fails is therefore not retried on the next boot. That is the
opposite of what clc.go does for pre-kubeadm commands.

So the synthesized script creates its sentinel as the first thing it does, not
the last. `TestSentinelGuard` runs a script whose only command is `false` and
checks the sentinel is there afterwards.

### Where the sentinel can live

Ignition's files stage runs in the initramfs, against the future root mounted at
`/sysroot`. Upstream that unit is `dracut/30ignition/ignition-files.service`.
Flatcar does not ship the upstream dracut module. It carries its own copy in
flatcar/bootengine as `dracut/53ignition/ignition-files.service`, with the same
two lines that matter:

```
ConditionPathExists=/etc/initrd-release
ExecStart=/usr/bin/ignition --root=/sysroot --platform=${PLATFORM_ID} --stage=files
```

A config entry for `/run/x` is written to `/sysroot/run/x`, on the root
filesystem. It is then invisible for the whole life of the booted system, and
the reason is worth stating precisely, because "a tmpfs gets mounted later" is
not quite it. systemd mounts a tmpfs on `/run` as PID 1 inside the initrd
(`mount-setup.c`, `MNT_FATAL`), and `switch-root.c` carries that same mount onto
the new root with `MS_BIND|MS_REC`, noting in a comment that mounts set up in
`/run` are expected to be maintained. So the on-disk `/sysroot/run` content is
shadowed from switch-root onward. There is no separate post-boot mount event.

`/tmp` gets the same outcome by a different route, through systemd's
`tmp.mount`, which ships statically enabled and which I could not find masked
anywhere in Flatcar. That last step is absence-of-override reasoning rather than
a mount table read off a booted node, so treat the `/tmp` half as less firm than
the `/run` half.

Ignition documents the hazard. `docs/operator-notes.md` has a section on making
changes to `/proc`, `/sys`, `/dev`, `/tmp` or `/run` which says that at the time
Ignition runs none of those paths are mounted, so writing to them will not have
the desired effect. What is not documented is any enforcement.
`TestIgnitionAcceptsTmpAndRunPaths` feeds `/tmp/marker` and
`/run/cluster-api/placeholder` through the real Butane library and the real
Ignition 3.4 parser, and both accept them with a completely empty report. I also
checked `flatcar/container-linux-config-transpiler` v0.9.4, which is what
Cluster API actually uses today rather than Butane, and it is equally silent.
The hazard is written down, and nothing in any of the three toolchains will stop
you walking into it. That is why the converter emits its own warning for
anything under `/tmp`, `/run` or `/var/run`.

The sentinel goes in `/var/lib/<prefix>/`, on the root filesystem. That is where
cloud-init keeps its own semaphores too, via `paths.get_ipath("sem")`
(helpers.py:132).

### The options I compared

| option | survives reboot? | notes |
|---|---|---|
| `ConditionPathExists=!<sentinel>` under `/var/lib`, written first (default) | yes | cloud-init parity. No retry on failure. |
| `ConditionPathExists=<trigger>` under `/etc`, removed by the script (clc.go's shape) | yes | Retry behaviour is tunable by where the removal sits, which is what clc.go exploits. Needs Ignition to write the trigger file. |
| `RemainAfterExit=yes` alone | no | Stops a re-trigger within one boot. The state is in systemd's runtime memory. `TestRemainAfterExitGuardIsNotPersistent` checks nothing at all is written to disk in this mode. |
| sentinel under `/run` | no | Would be once per boot, and Ignition cannot seed it anyway. |

`RemainAfterExit=yes` is still set in the default mode, for an unrelated reason.
It keeps the unit active after `ExecStart` returns, which is what makes another
unit's `After=` on it mean "after the commands finished" instead of "after it
was started".

The clc.go shape is better when a file already exists that means "work
outstanding". clc.go has one, `/etc/kubeadm.yml`, and deleting it is meaningful.
For a general lowering there is no such file, and inventing a trigger file only
to delete it is worse than a plain done-marker.

---

## 3. Ordering

`runcmd` mirrors `cloud-final.service`, `bootcmd` mirrors the network stage, and
bootcmd-before-runcmd comes from an explicit `After=` edge rather than from
transitivity.

Which stage each list runs in, from `config/cloud.cfg.tmpl`:

| list | module | module list | stage |
|---|---|---|---|
| `bootcmd` | `cc_bootcmd` | `cloud_init_modules` (:108, `- bootcmd` at :112) | network |
| `runcmd` | `cc_runcmd`, writes only | `cloud_config_modules` (:137, `- runcmd` at :181) | config |
| `runcmd` | `cc_scripts_user`, executes | `cloud_final_modules` (:187, `- scripts_user` at :210) | final |

That split matters. `runcmd` is parsed in the config stage but executed in the
final stage, so the unit to imitate is `cloud-final.service`, not
`cloud-config.service`. I had the wrong one until I traced where the script
actually gets run.

`systemd/cloud-final.service`:

```
4  After=network-online.target time-sync.target cloud-config.service rc-local.service
5  After=multi-user.target
7  Wants=network-online.target cloud-config.service
31 WantedBy=cloud-init.target
```

`systemd/cloud-init-network.service.tmpl:30` gives the network stage
`Before=network-online.target`, so `bootcmd` runs before anything waits on the
network.

### What this emits

`<prefix>-bootcmd.service`:

```
After=local-fs.target
Before=network-online.target
```

`<prefix>-runcmd.service`:

```
After=network-online.target
After=time-sync.target
Wants=network-online.target
After=<prefix>-bootcmd.service      (only when bootcmd is present)
ConditionPathExists=!/var/lib/<prefix>/runcmd.done
```

Both get `Type=oneshot`, `RemainAfterExit=yes`, `WantedBy=multi-user.target`.

Two things from cloud-final I did not copy. `After=multi-user.target` is one:
cloud-final can declare it because it is `WantedBy=cloud-init.target`, but these
units are `WantedBy=multi-user.target`, and ordering a unit after the target
that pulls it in stalls the target instead of ordering the unit. The other is
`cloud-config.service` and `rc-local.service`, since there is no cloud-init on
the target machine to order against.

### Getting bootcmd before runcmd

An explicit `After=<prefix>-bootcmd.service` on the runcmd unit, emitted only
when there is a `bootcmd` list.

The transitive path does work: bootcmd is `Before=network-online.target`, runcmd
is `After=network-online.target`. But it only holds while
`network-online.target` is in the boot transaction at all. Right now the runcmd
unit's own `Wants=` pulls it in, so it holds. It stops holding the moment
somebody edits that `Wants=` out. The explicit edge is one line and does not
depend on a third unit being present.

`After=` and not `Requires=`. cloud-init's stages are ordered but not
conditional on each other, since a failing module does not stop later stages
(modules.py:307-310). `Requires=` would make a failed `bootcmd` cancel `runcmd`,
and cloud-init does not do that.

`RemainAfterExit=yes` is what makes the `After=` edge mean the right thing. A
`Type=oneshot` unit without it deactivates as soon as `ExecStart` returns.

### How far I actually verified this

`TestSystemdAnalyzeVerify` writes both units and both scripts into a temp
directory, with `ExecStart` pointing at the real script paths so the check is
not weakened, and runs `systemd-analyze verify` (systemd 255 on the test host).
It comes back clean.

I did not boot a Flatcar image. Runtime ordering and the guard surviving a real
reboot are reasoned from the unit files plus `systemd-analyze verify`, and are
not observed on a booted machine.

The `/run` shadowing is on firmer ground after a second pass: the mechanism is
pinned to systemd's own source, `mount-setup.c` for the initrd tmpfs and
`switch-root.c` for carrying it across, and Ignition's operator notes state the
consequence directly. The `/tmp` half rests on `tmp.mount` being enabled by
default and not masked in Flatcar, which is an absence-of-override argument. I
have not read a mount table off a running node for either.

---

## Things that contradict, or complicate, the brief

1. `set -e` does not match cloud-init. The brief asks which of the two matches
   cloud-init's real behaviour, and the answer is continue-on-error, with no
   ambiguity. That means the clc.go special case already diverges from the
   cloud-init path it is meant to align with. clc.go is coherent on its own
   terms, since the `set -e` and `mv` interaction is exactly what buys it
   retry-until-join-succeeds. But a general lowering that copies `set -e` across
   from it would not be a faithful cloud-init lowering.

2. The once-only question has a different answer for each list. `bootcmd` is
   `PER_ALWAYS` (cc_bootcmd.py:22) and must not be guarded at all. Asking where
   the sentinel should live as one question for both lists assumes a symmetry
   that is not there.

3. A realistic CAPI worker cloud-config cannot be lowered faithfully, for a
   reason that has nothing to do with commands. `node.go:22-31` writes
   `/run/kubeadm/kubeadm-join-config.yaml` and `/run/cluster-api/placeholder`,
   and `node.go:35` writes the success marker into `/run/cluster-api/`. Ignition
   accepts those paths without complaint and the files never appear on the
   booted system. A general transpiler therefore cannot reproduce CAPI's own
   output without relocating the `/run` paths, which changes the kubeadm command
   line. `testdata/capi_worker.yaml` shows it: conversion succeeds, and two of
   the three files it emits are useless.

   I first wrote that this is why clc.go exists as a special case. That is not
   supported and I have removed it. clc.go passes user `WriteFiles` paths through
   verbatim (clc.go:188) with no `/run` guard anywhere, and it uses `/run` itself
   at clc.go:221 from the runtime script, which is fine because that runs after
   boot. Its stated reason for putting things in `/etc` is one-shot semantics
   (clc.go:22-24), not shadowing. A general CLC transpiler was impossible anyway,
   since CLC has no equivalent of `runcmd` or `bootcmd`.

   The live consequence is smaller but real: because clc.go passes user paths
   through, a `/run/...` entry in a user's KubeadmConfig `files` list is accepted
   by every tool in the chain and then silently vanishes at boot.

4. `permissions` has a footgun that survives translation.
   `cc_write_files.decode_perms` (cc_write_files.py:120-138) parses a string as
   octal but takes an int as decimal. So `permissions: '0644'` is mode `0644`,
   while `permissions: 644` is decimal 644, which is `0o1204` and sets the
   setuid bit. I replicated it rather than fixing it, and pinned it with
   `TestPermissionsDecoding`, because fixing it would change what an existing
   config means. YAML rescues the common case by accident: unquoted `0644` has a
   leading zero, so the parser resolves it as octal 420 and the result is right.

5. Butane will not tell you when a config is nonsense. Every questionable thing
   I tried, `/tmp` paths and `/run` paths, translated to Ignition 3.4 with an
   empty report. So did `container-linux-config-transpiler` v0.9.4, which is the
   one CAPI actually uses. Validation catches schema errors and not semantic
   ones, which is worth knowing before leaning on it. The hazard itself is
   documented in Ignition's `operator-notes.md`, so this is a gap between the
   docs and the tooling rather than an unknown.

## Confirmed as the brief stated

Checked while working, all as described. `Append` is a sibling of `Contents` in
butane v0.29.0 `base/v0_5/schema.go:62-70`. flatcar `1.1.0` is the variant that
translates to Ignition 3.4 (`config/config.go:81`). The admission webhook
rejects `bootCommands` under Ignition
(`bootstrap/kubeadm/webhooks/admission/kubeadmconfig.go:296-304`). The Jinja
header is exactly `## template: jinja`
(`cloudinit/handlers/jinja_template.py:37`), and CAPI emits it at
`bootstrap/kubeadm/pkg/cloudinit/cloudinit.go:35`.

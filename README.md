# cc2butane

A spike. It converts a small subset of cloud-config into a Butane `flatcar`
1.1.0 config, which Butane then translates to Ignition spec 3.4.

The transpiler is the smaller half of this. The reason it exists is to work out
how to lower `runcmd` and `bootcmd` onto systemd units so the semantics match
what cloud-init actually does. [NOTES.md](NOTES.md) is the real output. It
answers the failure-semantics, once-only-guard and ordering questions with
citations into cloud-init, cluster-api and ignition.

This is prototype code. Nothing here has been run against a booted machine.

## What it converts

| cloud-config | Butane |
|---|---|
| `write_files[].path` | `storage.files[].path` |
| `write_files[].permissions` | `storage.files[].mode` |
| `write_files[].content` | `storage.files[].contents.inline` |
| `write_files[].owner` (`"u:g"`) | `storage.files[].user.name` and `.group.name` |
| `write_files[].encoding: base64` | `storage.files[].contents.source` as a `data:;base64,` URL |
| `write_files[].append: true` | `storage.files[].append[]`, which is a sibling of `contents` rather than nested inside it |
| `users[]` | `passwd.users[]` (`passwd` to `password_hash`, `homedir` to `home_dir`, plus `groups`, `gecos`, `shell`, `primary_group`, `ssh_authorized_keys`) |
| `users[].sudo` | a synthesized `/etc/sudoers.d/<name>`, mode `0600` |
| `runcmd` | a synthesized script plus a guarded systemd oneshot unit |
| `bootcmd` | a synthesized script plus an unguarded systemd oneshot unit |

A leading `## template: jinja` header is accepted and stripped. If the header
was there, the body is then scanned, and conversion is refused if any live
`{{ }}`, `{% %}` or `{# #}` construct is left. The error gives the construct and
its line and column. If the header is absent nothing is scanned, because without
it cloud-init would not render the file either.

`bootcmd` is unguarded because cloud-init's `cc_bootcmd` is `PER_ALWAYS` and
runs on every boot. `runcmd` is guarded because the module that executes it is
`PER_INSTANCE`. NOTES.md section 2 has the detail.

## What it refuses to convert

Everything else, and it says so instead of dropping it. Any top-level key it
does not recognise, such as `ntp`, `disk_setup`, `fs_setup`, `mounts` or
`packages`, is a hard error naming the key and its line. These keys change what
a machine does at boot, and a Butane config that quietly omits them still looks
valid.

Also not handled:

- Jinja rendering. Templates are refused, never expanded.
- `gzip` and `gz+base64` content encodings. Only `base64` and `b64`.
- `users[].lock_passwd` and `users[].inactive`. There is no Butane equivalent,
  so they are ignored with a warning.
- Relocating `/tmp` and `/run` destinations. Ignition writes files from the
  initramfs into `/sysroot`, so anything under a directory that later becomes a
  tmpfs is shadowed and invisible at runtime. Neither Butane nor Ignition
  complains, so the converter warns about it. It does not fix it. This affects
  real CAPI worker configs. See NOTES.md section 3 and item 3 of the
  contradictions list.

## Usage

```
go run ./cmd/cc2butane [-failure MODE] [-guard MODE] [file]
```

Reads stdin when given no file. Butane YAML goes to stdout, warnings to stderr.

- `-failure continue` (default). No `set -e`, which is what cloud-init does.
- `-failure abort`. Uses `set -e`. Matches the clc.go special case, not cloud-init.
- `-failure continue-report`. Runs everything, exits with the first failure's status. Costs you shell state between commands.
- `-guard sentinel` (default). `ConditionPathExists` on a marker under `/var/lib`.
- `-guard remain-after-exit`. `RemainAfterExit` only, which does not survive a reboot. There for comparison.

## Tests

```
go test ./...
go vet ./...
```

Needs Go 1.24 or newer, because Butane does. The ones worth knowing about:

- `validate_test.go` is the one that matters. Every generated config, across all
  failure and guard modes, goes through the real
  `github.com/coreos/butane/config` library and the real
  `github.com/coreos/ignition/v2/config/v3_4` parser, and has to come out as
  valid Ignition 3.4 with an empty report.
- `semantics_test.go` is empirical. It generates the command scripts, runs them
  under `/bin/sh`, and records which commands ran and what the script exited
  with for each failure mode. It also puts the generated units through
  `systemd-analyze verify`, and skips if that is not installed.
- `convert_test.go` holds the table-driven golden tests. `testdata/<name>.yaml`
  in, `testdata/<name>.butane.yaml` out. Regenerate with
  `go test -run TestGolden -update ./...`. Includes `capi_worker`, a worker
  cloud-config reconstructed from `bootstrap/kubeadm/pkg/cloudinit/node.go`.

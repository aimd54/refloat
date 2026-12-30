# Rehearse a migration in one command

`refloat rehearse` checks that your backups would bring an app back on
a new box, before you depend on them. It reads one running compose
project, finds what your restic, borg or kopia repositories hold for
each of its mounts, rebuilds the whole stack from those backups in a
sandbox (an egress-denied network, `rf-drill-` objects only, nothing
published), boots it in dependency order, probes it, and prints the
verdict, the timings and the **recovery closure report**: what a real
restore still needs that no backup contains. It needs no server and no
account, and it only reads the running stack.

You need:

- the `refloat` binary on your PATH
  (`go build -o bin/refloat ./cmd/refloat` builds it into `bin/`);
- the backup tool: restic, borg or kopia, on the PATH, in `.tools/`
  after `make tools`, or named by `REFLOAT_RESTIC_BIN`,
  `REFLOAT_BORG_BIN` or `REFLOAT_KOPIA_BIN`;
- Docker access to the box running the stack (the GET-only observation
  proxy from [socket-proxy.md](socket-proxy.md) is enough);
- the repository, reachable from where you run the command.

```bash
export RESTIC_REPOSITORY=/srv/restic RESTIC_PASSWORD_FILE=/root/.restic-pw
refloat rehearse --project immich
```

For borg or kopia, name the tool with `--kind`. borg reads `BORG_REPO`
and `BORG_PASSPHRASE`. kopia has no repository variable, so give
`--repo`: a path, or an `s3:`, `b2:`, `filesystem:` or `rclone:`
address as in the repository form of the web interface.

```bash
refloat rehearse --project immich --kind borg \
  --repo ssh://backup.internal/./borg --password-file /root/.borg-pw
refloat rehearse --project immich --kind kopia \
  --repo s3:s3.example.com/backups --password-file /root/.kopia-pw
```

To rehearse on the new box, give the sandbox that box's Docker engine
with `--drill-host`. The backup tool still runs where you type the
command and streams the data over. Either forward the new box's socket
over SSH (`ssh://` hosts are not supported directly):

```bash
ssh -NfL /tmp/newbox.sock:/var/run/docker.sock admin@newbox
refloat rehearse --project immich --drill-host unix:///tmp/newbox.sock
```

or run the write-capable `drill-proxy` there, as described in
[socket-proxy.md](socket-proxy.md#remote-or-dedicated-drill-hosts), and
pass `--drill-host tcp://192.0.2.50:2375` (a documentation address; use
the new box's).

The report below comes from the end-to-end test in CI, which rehearses
a two-container lab on a GitHub-hosted runner: nginx serving a backed-up
directory, and postgres rebuilt from a backed-up dump while its data
directory was never backed up.

```text
Rehearsal of compose project rf-e2e: PASSED

Timings
  drill          7.8s
  volume restore 978ms
  dump restore   495ms
  stack boot     3.3s
  total          9.9s

Mounts (2 of 3 backed up)
  backed up  db /dumps <- /tmp/TestRehearseEndToEnd625419110/001/lab/dumps
  NO BACKUP  db /var/lib/postgresql/data (/var/lib/docker/volumes/76474715f37c155b11810cb79eabe5cd13e792c112658670ff50dd06cb600ccb/_data)
  backed up  web /usr/share/nginx/html <- /tmp/TestRehearseEndToEnd625419110/001/lab/html

Recovery closure report for rf-e2e
Recovery point: 2026-12-06 17:46 UTC, the oldest backup this restore used.
The backups it combines span less than a minute.
0 blockers, 1 gap, 2 notes.

Gaps: close these before you rely on this restore.
  - db needs POSTGRES_PASSWORD, and no backup contains it: the drill ran with a placeholder.
    Fix: Keep POSTGRES_PASSWORD for db in your password manager; a real restore must set it again.

Notes: worth knowing, no backup change needed.
  - The drill opened db to the placeholder password it gave your apps, because no backup holds the real ones. Whether your apps' saved database passwords still match was not tested.
    Fix: Keep the database passwords in your password manager and set them exactly as before on the new box.
  - db keeps its database in /var/lib/postgresql/data (host path /var/lib/docker/volumes/76474715f37c155b11810cb79eabe5cd13e792c112658670ff50dd06cb600ccb/_data), which is in no backup; the drill rebuilt it from the database dump instead.
    Fix: Nothing to do while the dump job keeps running: restoring from a dump is the reliable way.

Evidence bundle: /tmp/TestRehearseEndToEnd625419110/004/refloat-rehearse-798688745/evidence/be1893bef722202cbe77a8a01aee02d0.tar.zst
```

Every finding kind is explained in
[drills.md](drills.md#recovery-closure-report).

Exit status: `0` the rehearsal passed, `1` it ran and failed (the
verdict line names the failure class), `2` usage or setup error
(nothing was rehearsed). `--json` prints one object instead, for
scripts: `project`, `verdict` (`passed`, `failed` or `error`),
`failure_class`, `summary`, `error`, `drill_ms`, `total_ms`, `mounts`,
`metrics` (including `closure_blockers` and `closure_gaps`), `closure`
(the report as JSON, `null` when the drill stopped before writing it)
and, with `--keep`, `evidence`. Run `refloat rehearse --help` for every
flag.

Things to know:

- **Docker hosts.** `--source-host` and `--drill-host` take `unix://`
  or `tcp://` addresses and default to `DOCKER_HOST`, then the local
  socket. Docker CLI contexts (`docker context use`) are not read.
- **`tcp://` drill hosts are unauthenticated and unencrypted.** Anyone
  who can reach that port controls Docker on the new box, and your
  restored data crosses the network in clear. Prefer the SSH forward
  above; use a `tcp://` drill-proxy only on a trusted, isolated
  segment. With `--drill-host tcp://...`, TLS settings
  (`DOCKER_CERT_PATH`, `DOCKER_TLS_VERIFY`) are not read.
- **Secrets are placeholders.** No backup holds your passwords, so the
  sandbox runs with `rf-drill-placeholder` and the closure report lists
  every variable a real restore must set again from your password
  manager.
- **Paths must match.** A mount counts as backed up when a snapshot path
  covers its host path exactly as Docker reports it (a bind source, or
  `/var/lib/docker/volumes/<name>/_data`). Backups taken inside a
  container under a different path (a Backrest container mounting
  `/srv` as `/userdata`, say) do not match.
- **Recent snapshots only.** The newest 30 snapshots of each repository
  are considered. A path that only older snapshots contain counts as not
  backed up.
- **Dumps no container mounts** need `--path`: `--path /srv/backups/pg`
  maps that backed-up directory too, so its newest dump is restored.
- **Images.** The sandbox pulls digest-pinned images. An image observed
  without a digest (built locally) must already exist on the drill host.
- **Big libraries.** L4 restores every mapped mount in full; the default
  budgets are 45 minutes and 20 GiB. Raise them with
  `--max-wall-clock 3h --max-scratch-gb 500`.
- **App checks.** Built-in probe specs cover Immich, Paperless-ngx and
  Vaultwarden; other apps get generic checks. `--probes DIR` also loads
  your own specs (`*.yaml`, the format of `probes/` in this repository).
- **Ctrl-C** aborts the drill and removes its sandbox; a second Ctrl-C
  kills the process. `--keep` keeps the temp workspace (store and
  evidence bundle, credentials removed) and prints the bundle's path.
  A password written into a `--repo` URI is not removed: pass it as
  `RESTIC_REST_USERNAME`/`RESTIC_REST_PASSWORD` instead.

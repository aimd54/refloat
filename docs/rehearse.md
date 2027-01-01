# Rehearse a migration in one command

`refloat rehearse` checks that your backups would bring an app back on
a new box, before you depend on them. It reads one compose project
(running, stopped or only created), finds what your restic, borg or
kopia repositories hold for each of its mounts, rebuilds the whole stack
from those backups in a sandbox (an egress-denied network, `rf-drill-`
objects only, nothing published), boots it in dependency order, probes
it, and prints the verdict, the timings and the **recovery closure
report**: what a real restore still needs that no backup contains. It
needs no server and no account, and it only reads the stack.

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

### A drill host with TLS client certificates

A Docker daemon that listens on TCP with `--tlsverify` accepts only
clients holding a certificate signed by your CA. It needs no SSH session
and no proxy. A client certificate gives root-equivalent access to the
new box, so protect `key.pem` like a root password.

Create a CA, a server certificate for the new box and a client
certificate. The `subjectAltName` must hold the address you will pass to
`--drill-host`: `DNS:newbox.internal` for a name, `IP:192.0.2.50` for an
IP address.

```bash
mkdir -m 700 newbox-tls && cd newbox-tls
openssl req -x509 -newkey rsa:4096 -nodes -days 365 -subj "/CN=newbox docker CA" \
  -keyout ca-key.pem -out ca.pem

openssl req -newkey rsa:4096 -nodes -subj "/CN=newbox.internal" \
  -keyout server-key.pem -out server.csr
printf 'subjectAltName=DNS:newbox.internal,IP:192.0.2.50\nextendedKeyUsage=serverAuth\n' > server.ext
openssl x509 -req -days 90 -in server.csr -CA ca.pem -CAkey ca-key.pem \
  -CAcreateserial -extfile server.ext -out server-cert.pem

openssl req -newkey rsa:4096 -nodes -subj "/CN=refloat" \
  -keyout key.pem -out client.csr
printf 'extendedKeyUsage=clientAuth\n' > client.ext
openssl x509 -req -days 90 -in client.csr -CA ca.pem -CAkey ca-key.pem \
  -CAcreateserial -extfile client.ext -out cert.pem
```

Give the client's three files their own directory, copy the server's to
the new box, and leave no other key behind. Whoever holds `ca-key.pem`
can sign a new client certificate, so keep it offline (`/media/offline`
stands for a removable disk):

```bash
mkdir -m 700 client && cp ca.pem client/ && mv cert.pem key.pem client/
scp ca.pem server-cert.pem server-key.pem admin@newbox: && rm server-key.pem
mv ca-key.pem /media/offline/
```

On the new box, move the three files to `/etc/docker/tls`, owned by root,
and start the daemon with these options, keeping the local socket:

```bash
dockerd --tlsverify --tlscacert=/etc/docker/tls/ca.pem \
  --tlscert=/etc/docker/tls/server-cert.pem --tlskey=/etc/docker/tls/server-key.pem \
  -H unix:///var/run/docker.sock -H tcp://0.0.0.0:2376
```

Allow port 2376 only from the machine that runs `refloat`, with a
firewall in front of the new box or by listening on a private address.

Then point the rehearsal at the client directory:

```bash
export DOCKER_TLS_VERIFY=1 DOCKER_CERT_PATH=$PWD/client
refloat rehearse --project immich --drill-host tcp://newbox.internal:2376
```

- Any non-empty `DOCKER_TLS_VERIFY` turns TLS on, `0` included, as in the
  docker CLI. The server certificate is always verified, against `ca.pem`
  only.
- Without `DOCKER_CERT_PATH`, the files are read from `$DOCKER_CONFIG`,
  then `~/.docker`.
- A missing file stops the command, and so does `DOCKER_CERT_PATH` or
  `DOCKER_TLS` without `DOCKER_TLS_VERIFY`. So does a certificate that
  either side refuses (wrong CA, wrong name, expired), before anything is
  created on the drill host.
- The variables apply to every `tcp://` host, `--source-host` and
  `DOCKER_HOST` included, with the same certificates. Unix sockets ignore
  them. To combine a TLS drill host with a source that has no TLS, reach
  the source through a socket, forwarded over SSH if it is remote.
- The engine must be reachable directly: the connections that run
  commands in the sandbox do not go through `HTTPS_PROXY`.

### A database without a backup

The rehearsal fails with `snapshot_missing` when the data directory of a
PostgreSQL, MariaDB or MySQL server is in no snapshot and no backed-up
dump goes to that server. See
[Where a database keeps its data](drills.md#where-a-database-keeps-its-data).

### The report

The report below comes from the end-to-end test, which rehearses a
two-container lab: nginx serving a backed-up directory, and postgres
rebuilt from a backed-up dump while its data directory was never backed
up.

```text
Rehearsal of compose project rf-e2e: PASSED
  L4 passed in 28s; HTTP answer only: web (port 80)

Timings
  drill          28s
  volume restore 2.4s
  dump restore   554ms
  stack boot     14s
  total          29s

Mounts (2 of 3 backed up)
  backed up  db /dumps <- /tmp/TestRehearseEndToEnd721797798/001/lab/dumps
  NO BACKUP  db /var/lib/postgresql/data (/var/lib/docker/volumes/98a671d6fa3421b92ee6eac773c9bdfff81ecdf9d2972e32fb86467fa4ec3d74/_data)
  backed up  web /usr/share/nginx/html <- /tmp/TestRehearseEndToEnd721797798/001/lab/html

Recovery closure report for rf-e2e
Recovery point: 2026-12-30 19:32 UTC, the oldest backup this restore used.
The backups it combines span less than a minute.
0 blockers, 1 gap, 2 notes.

Gaps: close these before you rely on this restore.
  - db needs POSTGRES_PASSWORD, and no backup contains it: the drill ran with a placeholder.
    Fix: Keep POSTGRES_PASSWORD for db in your password manager; a real restore must set it again.

Notes: worth knowing, no backup change needed.
  - The drill opened db to the placeholder password it gave your apps, because no backup holds the real ones. Whether your apps' saved database passwords still match was not tested.
    Fix: Keep the database passwords in your password manager and set them exactly as before on the new box.
  - db keeps its database in /var/lib/postgresql/data (host path /var/lib/docker/volumes/98a671d6fa3421b92ee6eac773c9bdfff81ecdf9d2972e32fb86467fa4ec3d74/_data), which is in no backup; the drill rebuilt it from the database dump instead.
    Fix: Nothing to do while the dump job keeps running: restoring from a dump is the reliable way.

Evidence bundle: /tmp/TestRehearseEndToEnd721797798/004/refloat-rehearse-3282166965/evidence/cea6fc69a8e14c3de03a25237f939137.tar.zst
```

Every finding kind is explained in
[drills.md](drills.md#recovery-closure-report).

Exit status: `0` the rehearsal passed, `1` it ran and failed (the
verdict line names the failure class), `2` usage or setup error
(nothing was rehearsed). `--json` prints one object instead, for
scripts: `project`, `verdict` (`passed`, `failed` or `error`),
`failure_class`, `summary`, `error`, `drill_ms`, `total_ms`, `mounts`,
`outside` and `outside_not_checked` (containers of other projects),
`metrics` (including `closure_blockers` and `closure_gaps`), `closure`
(the report as JSON, `null` when the drill stopped before writing it)
and, with `--keep`, `evidence`. Run `refloat rehearse --help` for every
flag.

Things to know:

- **Docker hosts.** `--source-host` and `--drill-host` take `unix://`
  or `tcp://` addresses and default to `DOCKER_HOST`, then the local
  socket. Docker CLI contexts (`docker context use`) are not read.
- **`tcp://` hosts are unauthenticated and unencrypted by default.**
  Anyone who can reach that port controls Docker on the new box, and your
  restored data crosses the network in clear. Use
  [client certificates](#a-drill-host-with-tls-client-certificates) or
  the SSH forward above; keep a plain `tcp://` drill-proxy to a trusted,
  isolated segment.
- **Secrets are placeholders.** No backup holds your passwords, so the
  sandbox runs with `rf-drill-placeholder` and the closure report lists
  every variable a real restore must set again from your password
  manager.
- **Paths must match.** A mount counts as backed up when a snapshot path
  covers its host path exactly as Docker reports it (a bind source, or
  `/var/lib/docker/volumes/<name>/_data`). Backups taken inside a
  container under a different path (a Backrest container mounting
  `/srv` as `/userdata`, say) do not match.
- **Which snapshots.** The newest 30 snapshots of each repository are
  considered, and beyond them the newest one of each set of backed-up
  paths. With borg, the older sets are limited to 50.
- **Dumps no container mounts** need `--path`: `--path /srv/backups/pg`
  maps that backed-up directory too, so its newest dump is restored.
- **Images.** The sandbox pulls digest-pinned images. An image observed
  without a digest (built locally) must already exist on the drill host.
- **Big libraries.** L4 restores every mapped mount in full; the default
  budgets are 45 minutes and 20 GiB. Raise them with
  `--max-wall-clock 3h --max-scratch-gb 500`.
- **App checks.** Built-in probe specs cover Immich, Paperless-ngx and
  Vaultwarden; other apps get generic checks, and the line under the
  verdict says
  [what the pass rests on](drills.md#what-a-pass-rests-on).
  `--probes DIR` also loads your own specs (`*.yaml`, the format of
  `probes/` in this repository).
- **Ctrl-C** aborts the drill and removes its sandbox; a second Ctrl-C
  kills the process. `--keep` keeps the temp workspace (store and
  evidence bundle, credentials removed) and prints the bundle's path.
  A password written into a `--repo` URI is removed from the evidence
  bundle, but stays in the kept store: pass it as
  `RESTIC_REST_USERNAME`/`RESTIC_REST_PASSWORD` instead.

### Containers of other projects

An app often needs a container that runs in another compose project, or
in none: a reverse proxy, a shared database. The rehearsal does not start
or restore it, but checks whether your backups hold its mounts and prints
a section after the mounts:

```text
Needed from outside this project (not rehearsed, nothing here was restored)
  edge/caddy: publishes port 443 on network proxy, which web uses
    NO BACKUP  /etc/caddy (/srv/caddy)
    in backup  /data <- /srv/caddy-data
  Not checked: 4 other containers share a network with this project (--needs NAME adds one).
```

Each mount that no backup holds is a gap in the closure report. Like
other gaps, it changes neither the verdict nor the exit status.

Sharing a network is not enough to be listed. A running container counts
as needed when one of these holds:

- it shares a user-defined network with the project, and an environment
  variable of the project names it as a host;
- a container of the project has `traefik.*` or `caddy` labels, the
  image name contains `traefik` or `caddy`, and it shares a network or
  runs on the host network;
- it shares a user-defined network and publishes host port 80 or 443, or
  its own port 443 on any host port.

A container that may be needed is marked `(uncertain)` and is a note in
the closure report, with its mounts left out: a traefik, caddy, nginx or
haproxy image on the host network when the project publishes a port, or a
container whose name in your app's environment is also a service of the
project itself.

`--needs NAME` adds a container the rules miss, such as a tunnel client
that publishes no port. `NAME` is a container name or `project/service`;
repeat the flag for several. An unknown name stops the command.

The rules do not read configuration files, look only at containers the
project needs directly, and miss a host inside a JDBC address, in a list
of hosts, or in a variable whose name looks like a secret (`AUTH`, `KEY`).

The report names the containers it lists, with their host paths and the
network they share. It gives only the number of the others, and never
prints an environment or label value. Read a report before sharing it.

# The two-plane security model

Refloat's core security claim: **the observation plane cannot modify
your infrastructure, and the drill plane cannot touch your production
data.** Neither claim asks for trust: both are enforced upstream of
Refloat or by hard rails in code, and both are verifiable.

## Observation plane

What it holds: Docker inventory access and **read-only** backup
repository credentials (restic, borg or kopia).

| Threat | Mitigation |
|---|---|
| Refloat is compromised and tries to modify containers | The GET-only socket proxy refuses every mutating verb before it reaches the daemon |
| Secrets in container env vars, commands or healthchecks leak into the database | Redaction chokepoint before any persistence: values of `*PASSWORD*`, `*PASS*`, `*SECRET*`, `*TOKEN*`, `*KEY*` and similar names are stripped; URL userinfo is masked. In commands and healthchecks, `NAME=value` and `--flag value` / `--flag=value` pairs with a sensitive-looking name, `redis-cli -a <pw>` and the MySQL clients' `-p<pw>` lose their values. In a script that a shell runs, such a value stays when it holds no secret itself: a variable reference (not between single quotes), `$(cat FILE)` or a `printf` verb such as `%s`. A `*_FILE` variable keeps its value only when that is a plain absolute path that is a mount of the container, or lies inside one or inside `/run/secrets`: the path is recorded, never the file's content ([ADR-0008](adr/0008-placeholder-files-for-secrets-that-containers-read-from-a-file.md)). Test-enforced. |
| Repository password theft | Stored age-encrypted at rest; only ever passed to the backup tool's process environment (kopia connects with `--no-persist-credentials`, so it never writes it to disk either) |
| A password written into a repository's address (`rest:https://user:password@host/`) is read from the database or an answer | The address is stored **as given, not encrypted**, in the repository list, in the graph's keys and in the timeline's labels, and it is passed to the tool as part of its address. API answers, runbook exports, drill evidence and error messages show `[REDACTED]` in its place. Give the password in the repository's extra environment instead (`RESTIC_REST_USERNAME` and `RESTIC_REST_PASSWORD`), which is encrypted, and protect the data directory like the credentials themselves. |
| A password written into a Docker address (`tcp://user:password@host:2375`) is read from the settings or an error | Docker never sends it, so Settings and the API refuse a user or a password in a new address. An address stored earlier is shown with `[REDACTED]` and used without them, so errors, drill evidence and logs do not hold them. When it is not clear where the password ends, as with an unencoded `/` in it, all that follows the scheme is hidden and Refloat connects nowhere. The stored address stays in the database until the runner is removed or its address replaced. |
| A password written into the ntfy server URL (`https://user:password@ntfy.internal`) is read from the database or an answer | ntfy receives it, so it is accepted, and stored **as given, not encrypted**. The settings show `[REDACTED]`, a changed URL needs the password again, and delivery errors do not quote the URL. Use an access token instead, which is encrypted. |
| The ntfy access token reaches another server | It is deleted when the scheme, host or port of the server URL changes, and has to be typed again. Redirects are followed only on the same server, or from HTTP to HTTPS on the same host. |
| Backup destruction via refloat's repository access | Refloat runs only read verbs, and never takes a lock: restic with `--no-lock`, borg with `--bypass-lock`, kopia connected `--readonly` so it refuses writes itself ([per tool](backup-tools.md)). Use an append-only or read-only credential for defense in depth. |

### Verify the GET-only proxy yourself

With `deploy/compose.yaml` running:

```bash
# Reading works (this is what refloat does):
docker compose exec refloat /usr/local/bin/refloat 2>/dev/null || true
curl -s --unix-socket /var/run/docker.sock http://d/v1.44/containers/json | head -c 200

# Now impersonate a fully compromised refloat. From inside its network,
# every write is refused by the proxy:
docker run --rm --network refloat_observe curlimages/curl:latest \
  -s -o /dev/null -w '%{http_code}\n' \
  -X POST http://socket-proxy:2375/v1.44/containers/create
# → 403 (or connection refused): the mutating verb never reaches the daemon
```

The same check against a container stop, image pull, or volume delete
returns the same refusal. The proxy, not Refloat's good behavior, is
the enforcement point.

## Drill plane

What it holds: a write-capable Docker endpoint (opt-in `--profile
drill`) used to build restore sandboxes.

Hard rails, enforced in the runner code and covered by tests:

- every created object is named `rf-drill-*` **and** labeled
  `app.refloat.io/drill=true`; list/remove operations are label-filtered
  so the runner *cannot see* anything else, and the Docker collector
  leaves out what carries the label
- sandbox networks are `internal: true`, no egress, ever; a full
  resurrection (L4) keeps a stack's original service and container names
  resolvable only as aliases *inside* that internal network
- no published ports; probes run via `docker exec`: either directly in
  the target (SQL, healthchecks) or from a pinned busybox utility
  container that reaches services over the sandbox network (HTTP/TCP)
- images are pulled **by the digest recorded at observation time**,
  never by tag. The one relaxation: L4 may reuse an image that is
  already present locally by tag when no digest was ever observed for
  that container: it still never *pulls* by tag. Utility images (the
  L3 postgres, the L4 busybox) are pinned by digest in code.
- resource caps (memory/CPU), wall-clock budgets, scratch quotas,
  concurrency 1, allowed time windows
- production volumes are never referenced in any runner code path;
  restores land only in fresh `rf-drill-` volumes: L4 restores full
  mount data into them by streaming each snapshot directory through the
  daemon, never mounting anything from the host. A secret file that no
  restored volume holds is copied into the sandbox's own container
- secrets recovered during a drill live in memory only and join the
  run's redaction set, as do the repository's credentials and a password
  in its address, so transcripts and evidence stay clean
- inside an L4 sandbox, PostgreSQL servers trust connections from the
  sandbox network (a drill-supplied `pg_hba.conf`, see below) so apps
  can log in with placeholder credentials; the drill host is refused
- the sandbox of a drill that a stop of Refloat interrupted is removed at
  the next start; other orphaned drill objects go by TTL, across
  every configured runner

Restored data is your data (photos and documents, PII by definition), so
drills execute only on your hardware, and evidence bundles favor
transcripts over data dumps.

### Database auth inside the sandbox

L4 starts each PostgreSQL server of a resurrected stack with
`-c hba_file=/rf-drill/pg_hba.conf`, a file that trusts the local
socket and TCP connections from the sandbox network's own subnet
(`samenet`) ([drills.md](drills.md#database-auth-inside-the-sandbox)
explains why placeholders need it). Trust auth is normally a hole; here
it is acceptable because:

- **Nobody else can connect.** The sandbox network is `internal: true`
  and no port is published. The drill host still holds the network's
  gateway address and can reach the containers through it, so the file
  rejects each gateway address before its trust line, and any other
  source address matches no line and is refused. The only clients are
  the stack's own restored containers and the drill's utility container.
- **It guards no real secret.** Every credential the apps hold inside
  the sandbox is the public constant `rf-drill-placeholder`, so a
  password check could only compare one placeholder with another, or
  fail against a production hash nobody in the drill knows. The
  restored data is protected by the sandbox's isolation (first point),
  not by database passwords.
- **It cannot escape the drill.** The file is copied into the
  container's writable layer, outside the data directory: it is never
  written into restored data, never backed up, and it is deleted with
  the container when the drill ends.
- **Production is never touched.** Drill containers mount only fresh
  volumes: the `rf-drill-` volumes the drill creates, and the anonymous
  volumes Docker creates for an image's `VOLUME` paths. A production
  database never sees this file.

MariaDB and MySQL have no such file: their accounts live in the data
directory. L4 changes them in the drill's disposable copy, with an SQL
file that the server runs from `/rf-drill/init.sql` at each start
([ADR-0006](adr/0006-second-password-for-mariadb-and-mysql-inside-the-l4-sandbox.md)).
The same limits hold, with these differences:

- **The drill host is locked out by account.** The file first creates a
  locked anonymous account for each gateway address and locks the
  accounts defined for one, on MariaDB also those limited by a netmask.
  The server matches the host part of an account first, so any login from
  the host meets a locked account.
- **Production's passwords stay valid in the copy.** The placeholder is
  added as a second password, so other containers of the stack can log in
  with either.
- **The copy differs from the backup** by the extra passwords, the
  lockout and the drill's own account, `rf_drill`, which has a random
  password and logs in over the local socket only. It is deleted with the
  drill; the backup is only read.
- **A dump of all databases can lift the lockout** until the restart that
  follows it. No other container of the stack that depends on the database
  has started by then.

This costs fidelity: L4 cannot tell you that a database password in
your password manager is wrong. Drill evidence says so explicitly (an
`auth` step per relaxed server).

### Remote runners

A drill may target a named runner: a second Docker engine, reached over
`tcp://` or a socket forwarded with SSH (see
[socket-proxy.md](socket-proxy.md)). Two things to keep in mind:

- The remote endpoint is **write-capable and root-equivalent** on that
  box. Treat it like the local drill socket: run the filtering
  `drill-proxy` in front of it, publish it on that box's loopback address
  and reach it through an SSH tunnel, or bind it to a trusted interface.
  The in-code `rf-drill-` prefix and
  label rails apply identically over a remote connection.
- restic still runs **on the Refloat host** and streams restores to the
  remote engine over the Docker API. So the Refloat host, not just the
  remote box, needs to reach the backup repository, and repository
  credentials stay on the Refloat host as they do for a local drill. An
  in-sandbox restic worker (for repositories only the remote box can
  reach, and to keep bulk data off the Refloat host) is a planned
  follow-up; until then, remote runners assume a repo the Refloat host
  can read.

## Trust boundaries

```
[you] ──HTTPS──> [refloat UI/API]        argon2id auth, cookie sessions, CSP
[refloat] ──GET only──> [socket-proxy] ──ro socket──> [dockerd]
[refloat] ──read verbs, --no-lock──> [restic repo]
[refloat] ──POST, label-scoped──> [drill-proxy] ──> [dockerd]   (opt-in)
```

Threats that remain yours to manage: the host itself, the raw socket
mount on the proxies (use rootless Docker or a dedicated VM for
paranoia), and physical access to the `data/` directory (contains the
age key; `age.key` is the one file to protect and back up).

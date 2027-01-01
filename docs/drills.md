# Restore drills

A backup that has never been restored is a hypothesis, not a backup.
Drills test the hypothesis on a schedule, in isolation, within budgets,
and record evidence.

## Levels

| Level | Name | What actually happens | Default cadence |
|---|---|---|---|
| L0 | Config resurrection | The service's compose file is reconstructed from the observed graph (digest-pinned images, `${VAR}` placeholders for secrets). `docker compose config` then validates it where Refloat finds a docker CLI; the container image has none, and the transcript says so | daily |
| L1 | Repo integrity | The tool's own check against the mapped repository: `restic check`, `borg check` or `kopia snapshot verify`. The repository must also list a snapshot of every mapped path | daily |
| L2 | Sample restore | N random files + the newest file restore to scratch, checked against the repository (`restic restore --verify`, `borg extract`, `kopia restore`); measured throughput extrapolates a full-restore estimate | weekly |
| L3 | Data-store restore | The newest PostgreSQL dump found in the mapped snapshot streams into a disposable `postgres:16` sandbox; schema and probe-spec SQL checks must pass | weekly |
| L4 | Full resurrection | The whole stack is rebuilt from observations, every mapped mount's data restored into fresh `rf-drill-` volumes, the containers booted in dependency order on an egress-denied network, a mapped database dump streamed into the stack's own database, then the probe spec's HTTP/TCP/SQL checks run against the live result | monthly |

L3 finds the failure mode that makes backups worthless quietly: a cron
job that has been dumping errors, or truncated dumps that restore zero
tables. A dump that "restores" but contains no data **fails** the drill
(`probe_failure`).

An L1 pass says what it rests on: `L1 passed in 3s; restic checked 12
snapshots, file contents not read`. Of the three tools only borg reads
the stored data during a check; [what L1
reads](backup-tools.md#what-l1-reads) has the details. The transcript
names the newest snapshot of each mapped path and when it was taken. The
drill fails with `snapshot_missing` when a mapped path has no snapshot,
even if the tool finds nothing wrong: an empty repository, or one that
lost the records of its snapshots, passes the tool's check. A lost
snapshot that leaves older ones behind cannot be told from a pruned one,
so look at the date, or at the measured RPO.

L2, L3 and L4 first read the snapshot list of every repository the
service is mapped to, so a backup finished just before the drill is the
one restored, and a pruned snapshot is not chosen. The transcript names
each chosen snapshot and when it was taken. A repository that cannot be
listed, or does not answer within 5 minutes, fails the drill with
`repo_unreachable`, or with `integrity_error` when the tool reports that
files of the repository are lost or damaged. Everything a drill restores
is read from the repository during the run, not from a
[cache](backup-tools.md#caches) of an earlier one. The time spent counts
in the drill's budget. A snapshot path seen for the first time only
becomes a mapping suggestion after the next scan. `refloat rehearse`
reads the list once, before its drill, and the transcript tells when.

L3 and L4 take the newest dump they find. Files named `.sql`, `.sql.gz`,
`.dump`, `.pgdump`, `.pg_dump` or `.backup` are dumps by their name. A
`.bak` file is one only if it starts like the output of `pg_dump`,
`pg_dumpall`, `mariadb-dump` or `mysqldump`, compressed with gzip or not,
and if L3, or a server of the stack in L4, loads dumps of that engine. A
dump made with `--skip-comments` or `--compact` may not be recognised under
that name. The transcript lists the `.bak` files that were ignored. Only
the 20 newest are read.

L4 is the whole hypothesis at once: not "can the config be rebuilt" and
"can the data be restored" as separate proofs, but *does the actual
application come back and answer*. It composes the earlier levels
(L0's reconstructed definition, L2's real restores, L3's dump path) into
one booted stack and probes it end to end. Wall-clock time is the
measured RTO for the service, not just its data layer.

Secrets are never stored, so a resurrected stack starts with drill
placeholders wherever the collector redacted a value; the evidence
lists exactly which environment variables a real restore needs from
your password manager. This is by design: L4 proves the *mechanism*
recovers, and tells you the short list of secrets that make it real.

### Placeholders replace the secret, not the value

The collector stores `[REDACTED]` in place of a secret and keeps the
rest of the value. L4 swaps only that marker for the constant
`rf-drill-placeholder`, so a connection string keeps its user, host and
database:

```
observed  DATABASE_URL=postgres://app:[REDACTED]@db:5432/app
drill     DATABASE_URL=postgres://app:rf-drill-placeholder@db:5432/app
```

The same substitution applies to observed entrypoints, commands and
`CMD-SHELL` healthchecks (`--admin-password [REDACTED]` becomes
`--admin-password rf-drill-placeholder`). The plan notes list every
variable, plus `(entrypoint)`, `(cmd)` or `(healthcheck)`, that a real
restore must fill from your password manager.

### Database auth inside the sandbox

Placeholders cannot match a database role whose password came back from
the backup. A restored PostgreSQL data directory keeps the production
password hashes, and so does a `pg_dumpall` dump, which carries
`ALTER ROLE ... PASSWORD`. An app connecting over TCP with the
placeholder would never log in, and the drill would fail on a good
backup.

So L4 starts every PostgreSQL server of the stack (the official image's
`docker-entrypoint.sh` running `postgres`, including derived images such
as Immich's) with a drill-supplied `pg_hba.conf` that trusts the
stack's own containers and refuses the drill host: the file is copied
to `/rf-drill/pg_hba.conf` in the container before it first starts, and
the server gets `-c hba_file=/rf-drill/pg_hba.conf`. The file lives
outside the data directory, so restored data stays exactly as it was
backed up, and it dies with the container. Dump sidecars and exporters
built on a postgres image keep their own entrypoint and are left alone.

MariaDB and MySQL keep their accounts in the data directory, so L4
changes them in its own copy
([ADR-0006](adr/0006-second-password-for-mariadb-and-mysql-inside-the-l4-sandbox.md)).
A server started by the official image's `docker-entrypoint.sh` runs an
SQL file, kept outside the data directory, that locks out the drill host,
gives every account that has a password the placeholder as a second one,
and creates a local account `rf_drill` for the drill's own checks. The
passwords from production keep working beside it, for apps whose restored
configuration holds them. Neither production nor the backup is written to.

A MariaDB or MySQL dump, plain or gzip, is loaded into a server whose
data directory was not restored. The server then restarts, so that
accounts the dump brought accept the placeholder too. An SQL error fails
the drill, and so does a dump that has the usual header but not the
closing `-- Dump completed` line. The transcript gives the number and
line of an SQL error, not its text, which would quote your data. A dump
made with `--skip-comments` or `--compact` has neither, so the
transcript notes that a dump cut between two statements would go
unnoticed.

A dump of one database usually does not name it, so L4 loads it into the
database that the server's environment names: `MARIADB_DATABASE` or
`MYSQL_DATABASE`, or the file that `MARIADB_DATABASE_FILE` or
`MYSQL_DATABASE_FILE` points to. That file has to be in the sandbox: a
file mounted on its own is restored only when it holds a password or
another secret, not a name, and the server does not start without it.
The drill then fails and names the variable. Set the name itself in the
Compose file, since it is not a secret, or keep the file in a backed-up
folder and mount that folder.

The transcript records an `auth` step for each relaxed server, and the
run's metrics list them under `db_auth_relaxed`. Why this is safe inside
the sandbox: [security-two-plane.md](security-two-plane.md#database-auth-inside-the-sandbox).

### Roles missing from the backup

A `pg_dump` of one database does not contain the server's roles. An app
that logs in with a role of its own (Nextcloud creates one named
`oc_admin`, for example) is then refused by the restored server, and
some apps keep answering HTTP 200 while they are.

L4 therefore starts the same PostgreSQL servers with connection logging
on and reads each server's log once the checks have run, or when a
container does not become ready. The drill fails with `probe_failure`, or
with `start_failure` in the second case, when another container was
refused a role that the server still does not have. The summary names the
role and the database container; the fix is to back up roles too, with
`pg_dumpall`, or with `pg_dumpall --globals-only` beside `pg_dump`. The
names are listed in the metrics under `db_missing_roles`, and the
transcript records a `check:db-roles` step for each server.

A dump can also name a role itself, in a row-level security policy for
example. When `pg_restore` stops with an error over it, L3 and L4 fail with
`restore_error` and name the role.

Refusals of `pg_isready` and of clients inside the database container
are ignored, because healthchecks and wait loops run without a real
role. PostgreSQL 11 and older do not log which program connected: there
the transcript lists the refused roles and the drill does not fail on
them. A login that the app first attempts after the checks is not seen.

### Files that hold a secret

A variable such as `POSTGRES_PASSWORD_FILE` points to a file that holds the
secret, usually a Compose secret. L4 puts a file at that path before the
container starts
([ADR-0008](adr/0008-placeholder-files-for-secrets-that-containers-read-from-a-file.md)):

- When a mapped backup holds the file, the drill uses it, whether it is
  mounted alone or with its folder.
- Otherwise the file holds the placeholder that the plain variable
  (`POSTGRES_PASSWORD`) would get. The closure report lists the file, since
  a real restore needs it.

A backup of a folder counts only when the container finds a file with
content at the path, links followed as in the container. An empty file, a
named pipe, an empty folder or a link that leads nowhere is replaced by the
placeholder. The drill fails with `restore_error` when:

- a folder with files in it stands at the path;
- the file is larger than 1 MiB;
- one container mounts a file of its own over a folder that another
  container uses, and the two would see different content there. Mount the
  secret outside the folder to drill such a stack.

Containers that mount the same host file get the same content. The
transcript has a `secret-file` step that says where each file comes from,
and the metric `secret_files_missing` lists the files that hold a
placeholder.

A secret read from a backup is removed from the evidence and the summary,
also when a program prints it escaped for JSON, a URL or base64. In a file
of several lines, each line of 8 or more characters is removed too. A
secret shorter than 4 characters stays, since removing it would garble
ordinary text, and so does one shorter than about 8 characters inside
base64 text.

This needs the path, which Refloat records only when it is surely one: a
plain absolute path that is a mount of the container, or lies inside one
or inside `/run/secrets`. Any other value is hidden like a password. The
drill then fails with `start_failure` when the container does not start
without the file, and the summary names the variable. The same happens
with an inventory recorded by an older version, until the next run of the
Docker collector.

Variables whose name does not look like a secret's, such as
`POSTGRES_USER_FILE`, get no placeholder. Their file has to be in a
restored folder, or the drill fails and names the variable and the file.

### What a pass rests on

A passed L4 names the evidence behind it, in its summary (`L4 passed in
45s; HTTP answer only: web (port 3000)`), in the Drill Center, in the
runbook, in the output of `refloat rehearse` and in the metrics
`evidence_level`, `evidence_note` and `evidence_checks` (an L1 pass sets
only `evidence_note`):

| Level | What was checked |
|---|---|
| `probe` | The app's [probe spec](probes.md) |
| `tables` | A stack of databases only: user tables were counted |
| `healthcheck` | The container's own healthcheck. Some apps report healthy on empty data |
| `http` | A port answers HTTP with a status below 500. A login page is enough |
| `port` | A port accepts connections, and nothing more is known |
| `process` | The process runs; it exposes no TCP port and has no healthcheck |

The level is that of the weakest app container. Databases and containers
checked only as a process are left out when the stack has an app. Write a
probe spec to get past `healthcheck`, `http` and `port`.

Without a healthcheck, the drill tries every exposed TCP port, published
ones first, and prefers an HTTP answer. An SSH server says nothing about
the app beside it: while only SSH answers and another port is closed, the
app is still starting, and it fails with `start_failure` after 3 minutes.
An open port that is not HTTP waits up to 20 seconds for the container's
closed ports. After the checks, the whole stack must stay up for 5 more
seconds. A container that exits before then fails the drill, and the
result quotes its exit code and last log lines. A one-shot container may
exit with code 0: one that was not running when Refloat observed it, that
publishes no port, and whose restart policy is neither `always` nor
`unless-stopped`.

The stack does not have to run when Refloat observes it: a stopped or
created container gives the same ports, mounts and networks as a running
one.

### What L4 does not prove

A passing L4 means the stack can be rebuilt from your backups and
answers its probes. It does **not** prove:

- **Credentials.** Secrets are placeholders and database auth is
  relaxed to trust, so a wrong or lost password is not detected, nor is
  a production `pg_hba.conf` rule that limits which hosts or databases a
  role may use. The plan notes list what you must have in your password
  manager.
- **Unmapped data.** A mount without a confirmed backup mapping starts
  from the image's defaults (the plan notes list it). The exception is the
  [data directory of a database](#where-a-database-keeps-its-data) that no
  dump replaces: it fails the drill. A mount whose snapshot path is a
  single file is dropped (a `restore` step in the transcript says so),
  unless it is a [secret file](#files-that-hold-a-secret). A bind mount
  missing from the backup starts from the image's directory, so an app
  running under a custom user may be unable to write to it.
- **The outside world.** The sandbox has no egress: SMTP, OAuth/OIDC
  providers, object storage, license servers and other external
  services are unreachable.
- **The exact runtime definition.** Of your compose healthchecks only
  the `CMD-SHELL` form is carried over (healthchecks built into the
  image still run); a `user:` override is applied, except to a
  PostgreSQL, MariaDB or MySQL server whose data directory was not
  restored (the image's default user initialises a fresh one);
  `group_add` is not observed;
  resource limits are the drill's (2 GiB, 2 CPUs per container), and
  ports are never published.
- **MariaDB and MySQL accounts limited to production's subnet.** They are
  refused in the sandbox, as are MariaDB accounts limited by a netmask, so
  an app that uses one fails its drill although
  the backup is good. So does an app that sends a redacted password to an
  account that has none, and, after a dump of all databases, a healthcheck
  that calls MariaDB's `healthcheck.sh`.
- **Other database engines.** Only PostgreSQL, MariaDB and MySQL dumps are
  restored, and only these engines get table checks. The Percona, Bitnami
  and LinuxServer images are not among them. Other databases are verified
  through their own volumes, healthchecks and ports. When the backup
  holds a dump that no server of the stack can take, the stack runs a
  database (MongoDB and the like, not a cache such as Redis), and
  no database data directory was restored, L4 fails with
  `restore_error`: the app would only show an empty install. A
  restored data directory (such as MariaDB's `/var/lib/mysql`) makes the
  dump unnecessary, and the transcript says so. Only the
  default data paths of the common images are recognised: a server started
  with its own `--datadir` or `--dbpath` counts as not restored, unless it
  runs the official MariaDB or MySQL image. A stack
  that runs no database server (an SQLite app) fails over an unused dump
  only when no volume was restored either.

## What a run produces

- **status**: `passed` or `failed`
- **failure taxonomy**: `repo_unreachable`, `snapshot_missing`,
  `integrity_error`, `restore_error`, `start_failure`, `probe_failure`,
  `budget_exceeded`, `internal_error`; the category tells you *what to
  fix*, not just that something broke
- **measured RTO**: wall-clock milliseconds for the restore path
- **metrics**: sampled bytes, throughput, extrapolated full-restore time
- **evidence bundle**: `tar.zst` with a step-by-step `transcript.jsonl`
  (secrets scrubbed) and artifacts like the generated compose file
- **recovery closure report** (L4): `closure.txt` and `closure.json`
  in the bundle: what a real restore still needs that no backup
  contains (see below)

Passes stamp the runbook chapter of the service; failures notify via
ntfy.

## Recovery closure report

A passing L4 drill proves the mechanism recovers. The closure report
lists what a real restore on a new box still needs that no backup
contains, so the result is a to-do list, not just a green light. Every
L4 run writes it, passed or failed (a failed run reports what it had
learned when it stopped):

- `closure.txt` in the evidence bundle, for people
- `closure.json` in the evidence bundle, for tools: `service`,
  `recovery_point`, `skew_ns`, and `findings` (each with `kind`,
  `severity`, `subject`, `detail`, `fix`)
- run metrics `closure_blockers` and `closure_gaps`
- `GET /api/v1/drill-runs/{id}/closure`, which returns `closure.json`
  (404 for runs without a report)
- the Drill Center: an L4 run's transcript view lists the findings above
  the transcript

The **recovery point** is the time of the oldest backup the restore
used: the snapshot time of a restored folder, the file time of a
database dump. A restore is only as fresh as its oldest part.

| Severity | Meaning |
|---|---|
| blocker | The restore cannot bring your data back until you fix it |
| gap | A real restore needs something no backup contains, or pairs data from different days; the drill worked around it |
| info | Worth knowing; no backup change needed |

| Kind | Severity | Raised when |
|---|---|---|
| `secret-required` | gap | A secret was redacted at collection time: an environment variable, or a value in an entrypoint, a command or a `CMD-SHELL` healthcheck (subject `<container> (entrypoint)`, `(cmd)` or `(healthcheck)`). Or a container reads a secret from a file (see [Files that hold a secret](#files-that-hold-a-secret)). No backup holds it, so the drill used a placeholder |
| `unbacked-mount` | gap (**blocker** for a PostgreSQL, MariaDB or MySQL data dir with no dump, info for one rebuilt from a dump) | No confirmed backup mapping covers a mount. Paths the new box provides itself (`/etc/localtime`, `/etc/timezone`, the docker socket, anything under `/proc`, `/sys`, `/dev`, `/run`, `/var/run`) are skipped |
| `file-mount` | gap | The backup holds the mount as a single file; a volume cannot stand in for it, so the drill used the image default and a real restore copies it by hand |
| `unpinned-image` | gap | The image was observed without a digest; on a new box the tag can pull a different version |
| `recovery-point-skew` | gap | The oldest and newest backups the restore used are more than 24 hours apart |
| `live-datadir` | gap | A PostgreSQL, MariaDB or MySQL data dir was restored from a file copy and no dump of it exists |
| `outside-mount` | gap | `refloat rehearse` only: no backup holds a mount of a container outside the project that the app needs (see [rehearse.md](rehearse.md#containers-of-other-projects)) |
| `outside-uncertain` | info | `refloat rehearse` only: a container outside the project may be needed, and was not checked |
| `db-auth-not-verified` | info | The drill opened the database without passwords (a drill-only `pg_hba.conf`), so the passwords your apps store were not tested |

Example: an Immich stack whose photo library is backed up weekly (the
last good run was nine days ago), whose database is dumped daily, and
whose Caddyfile is in no backup.

```text
Recovery closure report for immich
Recovery point: 2026-09-12 03:00 UTC, the oldest backup this restore used.
The backups it combines span 9 days.
0 blockers, 4 gaps, 2 notes.

Gaps: close these before you rely on this restore.
  - caddy mount /etc/caddy/Caddyfile (host path /srv/caddy/Caddyfile) is in no backup: the drill started it from the image defaults.
    Fix: Add /srv/caddy/Caddyfile to a backup, or confirm in Refloat that it holds nothing you need.
  - database needs POSTGRES_PASSWORD, and no backup contains it: the drill ran with a placeholder.
    Fix: Keep POSTGRES_PASSWORD for database in your password manager; a real restore must set it again.
  - immich-server needs DB_PASSWORD, and no backup contains it: the drill ran with a placeholder.
    Fix: Keep DB_PASSWORD for immich-server in your password manager; a real restore must set it again.
  - The immich-server data at /usr/src/app/upload is 9 days older than the database dump: a restore pairs data from 2026-09-12 with data from 2026-09-21.
    Fix: Back up this service in one job (dump the database first, then snapshot every path in the same backup run) so all of its data shares one recovery point.

Notes: worth knowing, no backup change needed.
  - The drill opened database to the placeholder password it gave your apps, because no backup holds the real ones. Whether your apps' saved database passwords still match was not tested.
    Fix: Keep the database passwords in your password manager and set them exactly as before on the new box.
  - database keeps its database in /var/lib/postgresql/data (host path /srv/immich/postgres), which is in no backup; the drill rebuilt it from the database dump instead.
    Fix: Nothing to do while the dump job keeps running: restoring from a dump is the reliable way.
```

### Where a database keeps its data

L4 looks for the data directory where the server does. For PostgreSQL it
is the directory of `-D` or `data_directory` on the command line, else the
`PGDATA` of the container, else the one of its image
(`/var/lib/postgresql/data`, or `/var/lib/postgresql/18/docker` for
`postgres:18`). The mount closest to that directory has to be the one
your backup covers. A volume the image declares can hide a mount above it: with `postgres:17` and a volume on
`/var/lib/postgresql`, the data is in an anonymous volume on
`/var/lib/postgresql/data`, and the closure report names that one.

For MariaDB and MySQL, L4 asks the server of the image, in a container
with the restored volumes, so a `datadir` in a restored option file counts
like `--datadir` on the command line.

The official images create an empty database when they find none, and an
app that creates its tables at the first start would then hide the loss.
So before the stack starts, L4 checks that a data directory your mappings
cover came back with a database in it. When it did not, for example
because the backup job could not read the directory, the drill loads the
mapped dump instead. Without a dump it fails with `snapshot_missing`.

The drill fails in the same way when no mapping covers the volume or bind
mount of the data directory and no mapped dump goes to that server. The
failure names the server, the directory and what to back up, and the
closure report has it as a blocker. This applies to the official
PostgreSQL, MariaDB and MySQL images and those with the same entrypoint. A
database that is meant to be disposable can keep its data in a `tmpfs`:
L4 then starts it empty.

### Consistency check for restored data directories

A copy of a postgres data directory taken while the database runs can
boot and answer every probe while holding half-written pages. When L4
restores a data directory (rather than streaming a dump) for a
PostgreSQL server it started on its drill `pg_hba.conf` (see "Database
auth inside the sandbox"), it runs `pg_amcheck --all --install-missing`
in the drill copy right after the database is ready and before any app
starts. The extension is created in the drill copy only; production is
never touched. Other servers are not checked and get no `consistency`
metric.

| pg_amcheck result | Drill outcome | `consistency` metric |
|---|---|---|
| exit 0 | continues | `passed` |
| exit 2 (corruption found) | fails with `probe_failure`; the output is in the transcript | `corrupt` |
| not installed (PostgreSQL 13 or older) or could not run (exit 1) | continues; the transcript says the check was skipped | `skipped` |

A passing check does not make a live copy safe: it finds damaged pages,
not half-applied transactions. That is why the closure report still
raises `live-datadir` until a dump exists.

## Budgets and windows

Per-drill overrides live in the drill's `budgets` JSON:

```json
{ "max_wall_clock": "30m", "max_scratch_mb": 10240, "sample_files": 5 }
```

`max_wall_clock` is a Go duration (`"45m"`, `"2h"`); `max_scratch_mb`
is in MiB. Unknown keys are ignored.

`max_scratch_mb` counts restored data, not the backup tool's
[cache](backup-tools.md#caches).

Defaults: 5 min (L0) / 20 min (L1) / 30 min (L2, L3) / 45 min (L4) wall,
10 GiB scratch (20 GiB for L4, whose restores are full, not sampled),
5 sampled files, concurrency 1 lab-wide. A time window (e.g. 02:00 –
06:00) restricts when scheduled runs may start; "Run now" bypasses the
window but never the budgets.

## Runners

Each drill picks a **runner**: the Docker engine that builds its
sandbox. The default is local; add a named remote engine (e.g. an
expendable second box) under Settings and the Drill Center offers it per
drill, manual or scheduled. The backup tool still runs on the Refloat host
and streams to the chosen engine, so a remote runner needs the backup
repository reachable from the Refloat host. The runner pulls the images it
lacks itself; an image without a digest must already be there. Setup and
threat model:
[socket-proxy.md](socket-proxy.md#remote-or-dedicated-drill-hosts) and
[security-two-plane.md](security-two-plane.md#remote-runners).

### Interrupted drills

A drill removes its sandbox when it ends, passed or failed. If Refloat
stops while an L3 or L4 runs, the sandbox keeps running on its engine. At
the next start Refloat removes it and records the run as failed, with
`internal_error` and the summary "interrupted: refloat stopped while the
drill ran". The next run of the same drill also removes whatever an
earlier one left, for instance after the connection to a remote runner
broke.

Each start also removes every other drill object older than 24 hours, on
every configured runner. The setting `drill.gc`
(`{"orphan_ttl_hours": 6}`) changes that age.

## Isolation guarantees

See [security-two-plane.md](security-two-plane.md#drill-plane). Short
version: `rf-drill-*` names + labels, internal-only networks, no
published ports, digest-pinned images, resource caps, fresh volumes
only, interrupted sandboxes and orphans removed at startup on every
configured runner. The Docker collector
leaves sandboxes out of the inventory: a drill adds no service, no
timeline entry and nothing to the runbook.

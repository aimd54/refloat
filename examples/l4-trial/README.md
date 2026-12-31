# Ten-app L4 trial

Does `refloat rehearse` bring real self-hosted apps back from their restic
backups **unattended**?
For each app and backup style, `run-trial.sh` starts the app from a compose
file adapted from the project's own example (Jellyfin's is written from its
image; sources and licences are in [THIRD-PARTY.md](THIRD-PARTY.md)), seeds a
little real data through the app's own API, backs it up, runs one rehearsal
with nobody touching anything, tears it all down and appends one row to
`out/results.csv`. `summarize.sh` counts the apps that pass; the trial passes
when at least 5 of the 10 do.

| App | Port | Styles | What it tests |
|---|---|---|---|
| immich | 2283 | dump, live | Immich's own `pg_dumpall` backups (`library/backups/*.sql.gz`), ML container, large-media layout |
| miniflux | 8081 | dump, live | `DATABASE_URL` DSN with the password inside, postgres 18 layout |
| paperless | 8000 | dump, live | existing probe spec; media, data, consume and export dirs |
| nextcloud | 8082 | dump, live | DB password inside the restored `config/config.php`; `oc_*` role missing from a `pg_dump` |
| wordpress | 8084 | dump, live | MariaDB in a service named `db`; a MariaDB dump loaded into it |
| vaultwarden | 8085 | live | existing probe spec; SQLite copied live |
| uptime-kuma | 3001 | live | single-volume SQLite app |
| jellyfin | 8096 | live | config + media restored, cache left out |
| grafana | 3000 | live | plugin preinstall needs egress at boot, which the sandbox denies |
| caddy | 8088 | live | the Caddyfile is deliberately not backed up: the closure report must say so |

Backup styles (`apps/<app>/backup.sh STYLE`):

- **dump**: a database dump the way homelabs do it (the app's own dump job, or
  a host-side `pg_dump`/`mariadb-dump` into `$TRIAL_DATA/<app>/dumps`), then a
  restic backup of the dumps and the app's file volumes. The database data dir
  is **not** backed up. A dump dir no container mounts is passed to rehearse
  with `--path`.
- **live**: a restic backup of every data dir as-is while the app runs,
  database included, with no dump.

## Prerequisites

- A **disposable** Linux host with Docker Engine and the compose plugin
  (2.24 or newer), run as **root**: backups read container-owned files under
  `/var/lib/docker/volumes`, and the trial deletes `$TRIAL_DATA` between runs.
- Internet access (image pulls, the Miniflux feed, the Grafana plugin).
- `jq`, `curl`, `tar`, `zstd` (`apt-get install -y jq curl tar zstd`).
- restic: `make tools` at the repository root (or restic on `PATH`).
- refloat with the `rehearse` subcommand: `make build` at the repository root.
- About 60 GB of free disk for images, data and restored copies. The trial
  seeds one photo into Immich; keep any Immich library you add under the
  drill's scratch budget (20 GiB by default).

## What each run deletes

- The compose project `trial-<app>` with its volumes (`docker compose down -v`),
  before and after the run.
- `$TRIAL_DATA/<app>` and `$TRIAL_DATA/repos/<app>-<style>`. A data dir that
  is not empty and lacks the `.rf-trial-root` marker is refused, and so is any
  path that leads out of it.
- `$OUT/<app>-<style>/` and `$OUT/<app>-<style>.json`, the previous output of
  the same run.

Nothing else is removed. The Immich, Vaultwarden, Jellyfin and Grafana compose
files set fixed container names, so `up` fails, and the row reads
`harness_error`, when the host already runs a container of that name.

## Run

From the repository root:

```bash
sudo env REFLOAT=$PWD/bin/refloat examples/l4-trial/run-trial.sh miniflux   # one app
sudo env REFLOAT=$PWD/bin/refloat examples/l4-trial/run-trial.sh            # all ten
DRY_RUN=1 examples/l4-trial/run-trial.sh miniflux                           # print the plan only
```

Settings (environment variables):

| Variable | Default | Meaning |
|---|---|---|
| `TRIAL_DATA` | `/srv/rf-trial` | all app data and restic repos; wiped per run |
| `OUT` | `examples/l4-trial/out` | results, JSON reports, logs, evidence |
| `REFLOAT` | `refloat` on `PATH` | the refloat binary |
| `RESTIC` | `restic` on `PATH`, else `.tools/restic` | the restic binary |
| `DRILL_HOST` | unset (local engine) | `rehearse --drill-host`, e.g. `tcp://newbox:2375` |
| `MAX_WALL_CLOCK` | unset (L4 default, 45m) | `rehearse --max-wall-clock`, e.g. `90m` |
| `WAIT_TIMEOUT` | `900` | seconds `docker compose up --wait` may take |

Before the first full run, pull every image and record the digests the trial
ran with (drills never pull by tag; they use the digest the running container
reports):

```bash
cd examples/l4-trial
mkdir -p out
for a in apps/*/; do
  docker compose -f "$a/compose.yaml" --env-file "$a/app.env" pull
  docker compose -f "$a/compose.yaml" --env-file "$a/app.env" config --images |
    while read -r img; do
      echo "$img $(docker image inspect --format '{{join .RepoDigests ","}}' "$img")"
    done
done | tee out/digests.txt
```

## Read the results

`out/results.csv` has one row per run, appended; a rerun adds a new row and
`summarize.sh` keeps only the latest row of each app and style:

| Column | Meaning |
|---|---|
| `app`, `backup_style` | which run |
| `verdict` | `passed`, `failed`, `error` (rehearse could not start; nothing rehearsed), `unknown` (no JSON), or `harness_error` (the harness failed before rehearse; does not count, fix and rerun) |
| `failure_class` | the drill's failure kind when it failed |
| `drill_ms` | the drill's wall clock: the measured RTO |
| `closure_blockers`, `closure_gaps` | counts from the recovery closure report |
| `uncovered_mounts` | mounts no snapshot covers |
| `auto_notes` | signatures found in the evidence, e.g. `auto:dump-not-applied`, `auto:pg-auth-failed`, `auto:egress-at-boot`, plus setup errors and leftover drill objects |
| `hand_holding_notes` | empty; **you** fill it in. Start it with `manual:` when you had to intervene, which makes the row not count |

Per run, `out/<app>-<style>.json` is the `rehearse --json` report and
`out/<app>-<style>/` holds `compose.log`, `seed.log`, `backup.log`,
`rehearse.log`, the kept workspace (`tmp/`) and the unpacked evidence bundle
(`evidence/`, with `transcript.jsonl`, `logs-*.txt` and `closure.txt`).

```bash
sh examples/l4-trial/summarize.sh
```

prints a table of the latest verdict per app and style (`passed*` means the
drill passed but the row does not count: closure blockers, suspect evidence or
a `manual:` note), the passing apps, and the trial's result:

```
TRIAL: PASS (6 of 10 apps pass unattended; threshold 5)
```

`PASS_MIN` (default 5) and `APPS_TOTAL` (default 10) change the threshold and
the number of apps expected.

## Results on two machines

On 2026-12-31 the trial ran with `DRILL_HOST` set to a second machine, whose
Docker daemon accepted only
[TLS client certificates](../../docs/rehearse.md#a-drill-host-with-tls-client-certificates).
All ten apps passed in at least one style, with nobody touching anything, and
no drill object was left on the second machine.

| App | dump | live |
|---|---|---|
| caddy | - | passed |
| grafana | - | passed |
| immich | passed | failed |
| jellyfin | - | passed |
| miniflux | passed | passed |
| nextcloud | failed | passed |
| paperless | passed | passed |
| uptime-kuma | - | passed |
| vaultwarden | - | passed |
| wordpress | passed | passed |

The two failures are correct. The live Immich backup lacks a folder that
Immich requires, and the Nextcloud dump lacks the database roles its config
names. Caddy ran on its default configuration, because its Caddyfile is
deliberately not in the backup.

What this run does not show: the two machines were virtual machines on one
host, with the same Docker version (29.1.3), CPU and storage driver. Most
images were already on the second machine. Each app held little data.

To repeat it, follow the TLS setup, then run as root:

```bash
export DOCKER_TLS_VERIFY=1 DOCKER_CERT_PATH=$PWD/newbox-tls/client
export DOCKER_HOST=unix:///var/run/docker.sock
export DRILL_HOST=tcp://newbox.internal:2376 REFLOAT=$PWD/bin/refloat
examples/l4-trial/run-trial.sh
```

`DOCKER_HOST` keeps the docker CLI on the local engine: with
`DOCKER_TLS_VERIFY` set, it otherwise connects to `localhost:2376`.

## Clean up

```bash
sudo rm -rf /srv/rf-trial examples/l4-trial/out
```

## Tests

The harness has shell tests that need only `sh` and `jq` (fake `docker`,
`restic` and `refloat` stand in):

```bash
sh examples/l4-trial/test/run-tests.sh
```

<!-- markdownlint-disable MD033 MD041 -->
<img align="right" src="docs/assets/mark-light.svg#gh-light-mode-only" alt="" width="72" height="72">
<img align="right" src="docs/assets/mark-dark.svg#gh-dark-mode-only" alt="" width="72" height="72">
<!-- markdownlint-enable MD033 MD041 -->

# Refloat

**Rehearse moving a Docker Compose stack to a new box, from its backups,
before moving day.**

![On the old box, the Compose stack photos is backed up to a repository. On
the new box, an isolated sandbox with no internet restores the volumes, loads
the database dump, boots the containers in dependency order and checks that
they answer. The rehearsal passes, and the recovery closure report lists what
is in no backup: two passwords and a
Caddyfile.](docs/assets/rehearsal-light.svg#gh-light-mode-only)
![On the old box, the Compose stack photos is backed up to a repository. On
the new box, an isolated sandbox with no internet restores the volumes, loads
the database dump, boots the containers in dependency order and checks that
they answer. The rehearsal passes, and the recovery closure report lists what
is in no backup: two passwords and a
Caddyfile.](docs/assets/rehearsal-dark.svg#gh-dark-mode-only)

`refloat rehearse` reads a running stack, rebuilds it from its restic, borg or
kopia backups in a disposable sandbox, and checks that it answers. It then
prints what a real restore would still be missing. The same engine also runs
as a service with a web interface, which repeats restore drills on a schedule
and keeps their evidence.

This is a real run on Immich with nearly 2,000 photos, backed up with restic:

![A terminal records refloat rehearse on the Compose project photos.
restic lists one snapshot of 3.3 GiB. The rehearsal restores the library,
loads the database dump and boots Immich in the sandbox. The report then says
PASSED, with the time each step took, and the recovery closure report lists no
blocker and two gaps: the database password of PostgreSQL and of Immich, which
no backup contains.](docs/assets/rehearsal-recording-light.gif#gh-light-mode-only)
![A terminal records refloat rehearse on the Compose project photos.
restic lists one snapshot of 3.3 GiB. The rehearsal restores the library,
loads the database dump and boots Immich in the sandbox. The report then says
PASSED, with the time each step took, and the recovery closure report lists no
blocker and two gaps: the database password of PostgreSQL and of Immich, which
no backup contains.](docs/assets/rehearsal-recording-dark.gif#gh-dark-mode-only)

Waits are cut where a highlighted line says so, and the times are the ones Refloat
measured. The photos in that library are
[CC0](https://creativecommons.org/publicdomain/zero/1.0/) pictures from
[iNaturalist Open Data](https://github.com/inaturalist/inaturalist-open-data).
[The script](examples/rehearsal-recording/README.md) makes the recording again
from any folder of photos.

## Try it

The demo runs the web interface over a simulated lab with three weeks of
history. It needs no backups and no access to Docker:

```bash
docker run --rm -p 127.0.0.1:8080:8080 -e REFLOAT_DEMO=1 \
  ghcr.io/aimd54/refloat:0.1.1
```

Open <http://127.0.0.1:8080>:

![The Services page of the demo: six services, each with its restore
confidence and the age of its newest backup. Photos is sound, Password vault
is weak, and four are at risk, among them Documents, whose last backup is four
days old.](docs/assets/services-light.png#gh-light-mode-only)
![The Services page of the demo: six services, each with its restore
confidence and the age of its newest backup. Photos is sound, Password vault
is weak, and four are at risk, among them Documents, whose last backup is four
days old.](docs/assets/services-dark.png#gh-dark-mode-only)

Open *Documents* to see why its drills fail, or press **Run now** on a drill in
the Drill Center. Without Docker, run `go run ./cmd/refloat -demo` in a
checkout. [Demo mode](docs/demo-mode.md) explains what is simulated.

## Reading the closure report

Every rehearsal ends with a verdict and a
[recovery closure report](docs/drills.md#recovery-closure-report). Each finding
comes with a fix:

| Severity | Meaning | Examples |
|---|---|---|
| **blocker** | The restore cannot bring your data back | A PostgreSQL, MariaDB or MySQL data directory with neither a backup nor a dump |
| **gap** | A real restore needs something no backup contains, or pairs data from different days | A password, a folder outside the backups, an image without a digest, a database directory copied without any dump |
| **info** | Worth knowing, no change to the backups needed | A database directory that was rebuilt from its dump |

The report also gives the recovery point, which is the time of the oldest
backup used, and how far apart the backups are.

## What it works with

| Part | Supported |
|---|---|
| Backup repositories | [restic, borg and kopia](docs/backup-tools.md), opened with read-only commands |
| Database dumps | PostgreSQL, MariaDB and MySQL, loaded into the stack's own database server |
| The running stack | A Compose project, read through the Docker API; a [GET-only proxy](docs/socket-proxy.md) is enough |
| The sandbox | The local Docker engine, or another box's with `--drill-host` |
| App checks | [Probe specs](docs/probes.md) for Immich, Paperless-ngx and Vaultwarden, generic checks for other apps, or your own specs |

## Run it on your data

1. Build the binary in a checkout with `make build`, and put `bin/refloat` on
   your PATH. The backup tool must be there too.
2. Forward the new box's Docker socket. Skip this step and `--drill-host` to
   rehearse on the local engine:

   ```bash
   ssh -NfL /tmp/newbox.sock:/var/run/docker.sock admin@newbox
   ```

3. Rehearse one Compose project. Add `--kind borg` or `--kind kopia` if the
   repository is not restic:

   ```bash
   refloat rehearse --project immich --repo sftp:nas:/restic \
     --password-file ~/.restic-pw --drill-host unix:///tmp/newbox.sock
   ```

4. Close the gaps in the report, and rehearse again. The command exits with 0
   when the rehearsal passed, 1 when it failed and 2 when it could not start;
   `--json` prints the result for scripts.

The [rehearsal guide](docs/rehearse.md) has every option and a sample report.
To repeat drills on a schedule, install the service with the
[quickstart](docs/quickstart.md). It sends no telemetry.

## Status

Pre-alpha: settings and the API can change between versions.

In an unattended [trial](examples/l4-trial/README.md) in December 2026, nine
apps were rebuilt from restic backups and passed the checks, in at least one of
the backup styles tried: Immich, Paperless-ngx, Nextcloud, WordPress, Miniflux,
Vaultwarden, Jellyfin, Uptime Kuma and Grafana. Two backups failed, as they
should: an Immich copy without a folder Immich requires, and a Nextcloud dump
without its database roles. The results were the same with the sandbox on the
app's own Docker engine and on a second machine. Each app held a small amount
of test data.

Kubernetes: `refloat kube-report` is an experimental, read-only report on one
namespace. It lists the newest Longhorn backup recorded for each volume claim,
and the Secrets and ConfigMaps that no volume backup holds. It restores
nothing, so it does not show that a restore works: see
[the guide](docs/kubernetes.md).

Secrets are replaced by placeholders in the sandbox, so a pass does not prove
that your saved passwords work. The guide to drills lists
[what else a pass does not prove](docs/drills.md#what-l4-does-not-prove).

## More

[Restore drills](docs/drills.md) |
[Security model](docs/security-two-plane.md) |
[Demo lab](examples/demo-lab/README.md) |
[Design](docs/design/design-v0.1.md) |
[Decision records](docs/adr/README.md) |
[Contributing](CONTRIBUTING.md) |
[Security](SECURITY.md)

Refloat is under AGPL-3.0-only, and the probe specs in `probes/` are under
Apache-2.0: see [LICENSING.md](LICENSING.md).

Refloat is an independent personal project, unaffiliated with any company or
organization. Docker is a trademark of Docker, Inc., and MySQL is a trademark
of Oracle. Other product names belong to their respective owners.

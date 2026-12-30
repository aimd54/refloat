# Demo lab

A miniature "production" stack for trying Refloat without pointing it
at your real infrastructure: nginx frontend, PostgreSQL, and a sidecar
that produces `pg_dump` files on a loop: the classic homelab backup
shape, including the failure modes Refloat exists to catch.

## Run it

```bash
docker compose up -d
sh seed.sh                      # seed data, first dump, restic repo with snapshots
```

`seed.sh` prints the repository path and password to paste into
Refloat.

Running Refloat from `deploy/compose.yaml`? Mount the repo into the
container (e.g. `- ./examples/demo-lab/repo:/backups/demo-repo:ro`) and
add it under that container path. Refloat runs as uid and gid 65532, and
restic keeps its files private to their owner: grant read access now, and
again after each backup
([local repositories](../../docs/backup-tools.md#local-repositories)):

```bash
sudo chgrp -R 65532 repo
sudo chmod -R g+rX repo
```

## What to do with it

1. In Refloat, run the wizard: connect Docker, add the printed restic
   repo, watch `demo-lab` appear as a service.
2. Triage suggests the dump-volume mapping: confirm it. RPO flips
   from "unknown" to a measured age.
3. Schedule drills: L1 (integrity), L2 (sample restore), and **L3**:
   it will find the newest `demoapp-*.dump`, stream it into a
   disposable postgres sandbox, and verify the `album`/`photo` tables
   contain rows.
4. Export the runbook and read the demo-lab chapter: digest-pinned
   compose reconstruction, restore steps, and the verification stamps
   your drills just earned.

## Break it on purpose

The interesting demos are failures:

- **Truncated dump:** `docker compose exec demo-dumper sh -c 'echo garbage > /dumps/demoapp-broken.dump'`
  then run L3: the newest "dump" fails with a clear taxonomy category
  instead of silently pretending the backup works.
- **Stale backups:** stop the dumper (`docker compose stop demo-dumper`)
  and stop taking snapshots; the measured RPO ages until it breaches the
  policy and the daily report fires.
- **Wrong password:** edit the repo password in Refloat's settings to
  something wrong and run L1 → `repo_unreachable`.

Everything here uses throwaway names and passwords; the "secrets" are
intentionally fake.

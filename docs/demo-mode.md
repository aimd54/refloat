# Demo mode

Demo mode runs Refloat against a simulated lab, so you can see every page
with three weeks of history behind it before connecting anything. It needs
no Docker engine, no backup repository and no account.

```bash
docker run --rm -p 127.0.0.1:8080:8080 -e REFLOAT_DEMO=1 \
  ghcr.io/aimd54/refloat:0.1.2
# or, from a checkout:
go run ./cmd/refloat -demo
```

Open http://127.0.0.1:8080. A line at the top of every page says you are
in the demo.

## What you are looking at

One host, `lab-host`, runs six services: photos, documents, a password
vault, home automation, a media server and a reverse proxy. Backups go
to a local restic repository every few hours or daily, and to an offsite
kopia repository weekly. The history tells a small story:

- **Photos** is in good shape: fresh backups, recent L1–L3 drills passed.
- **Documents** is at risk: its backup job stalled four days ago, so its
  measured RPO breaches the gold policy, and its last two L3 drills
  failed a probe.
- **Password vault** passed its drills, but weeks ago, so its confidence
  has decayed.
- **Home automation** and **media server** each have a backup the
  heuristics could only guess at; both wait in Triage.
- **Reverse proxy** has no backup at all.

The Timeline shows the lab drifting: a container removed, a broker
added, images upgraded.

## How it works

Only the edges of Refloat are simulated. The demo feeds an invented
Docker engine and invented restic and kopia repositories through the
real collectors, so the graph, the services, the mapping heuristics, measured
RPO, confidence scores, the timeline and the runbook all come from the
same code as a real install. Drills run through the real engine too, with
their evidence and transcripts, but each level acts out its steps instead
of restoring anything.

It stays live: the repositories keep taking snapshots as time passes, and
**Run now** on any drill shows it running for a few seconds before it
finishes.

## What it will not do

- Everything lives in a temporary data directory that is deleted when the
  server stops. `REFLOAT_DATA_DIR` is ignored, so a demo never touches a
  real installation's data.
- There is no sign-in: every request acts as a built-in demo user. Do not
  expose a demo to a network you do not trust.
- Anything that would reach outside the simulation is refused: adding or
  removing repositories, checking a drill runner, sending a test
  notification, storing tokens, and setting up self-protection. No
  notifications are sent.

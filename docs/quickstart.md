# Quickstart

Goal: from nothing to a first runbook, scheduled restore drills and one
app rebuilt from its backups in a sandbox, in about 30 minutes plus the
time that rebuild takes.

To check once whether your backups would bring an app back on a new
box, with no server, run `refloat rehearse`: see
[rehearse.md](rehearse.md). The steps below set Refloat up to drill
continuously.

## 1. Install (2 min)

```bash
mkdir refloat && cd refloat
curl -sSLO https://raw.githubusercontent.com/aimd54/refloat/main/deploy/compose.yaml
docker compose up -d
```

Open http://127.0.0.1:8080 and create the admin account.

The reference deployment gives Refloat **read-only** Docker access
through a GET-only socket proxy: it observes your lab, it cannot touch
it. See [security-two-plane.md](security-two-plane.md) to verify that
claim yourself with curl.

Prefer a bare binary? `go build ./cmd/refloat` produces a single
self-contained executable (UI embedded); it needs your backup tool
(`restic`, `borg` or `kopia`) on the PATH, or its `REFLOAT_*_BIN`
variable set ([backup tools](backup-tools.md)).

### Running a modified build

Refloat is under the AGPL: whoever can reach a modified version over a
network must be offered its source. The interface has a **Source code**
link for this, on the sign-in page, in the rail and in Settings. By
default it leads to the published repository at the commit the binary was
built from. If you changed the code, point it at your own:

```bash
REFLOAT_SOURCE_URL=https://git.example/me/refloat/tree/my-commit
```

Building the image from an unmodified checkout, pass the commit so the
link is exact: `docker build --build-arg COMMIT=$(git rev-parse HEAD) .`
Refloat logs a warning at startup when it cannot tell that the link
matches the build.

## 2. Mount a local repository (5 min)

Skip this step if your backup repository is remote (`s3:`, `rest:`,
`sftp:`, `ssh://`).

A repository on this machine has to be visible inside the container. In
`compose.yaml`, add a line under the `volumes:` of the `refloat` service,
with your own path on both sides:

```yaml
    volumes:
      - refloat_data:/data
      - /srv/backups/app:/srv/backups/app:ro   # borg: leave out :ro
```

Refloat does not run as root, and backup tools keep their files private.
Give its group, 65532, read access:

```bash
sudo chgrp -R 65532 /srv/backups/app
sudo chmod -R g+rX /srv/backups/app
docker compose up -d
```

Add the `chgrp` and `chmod` lines at the end of your backup job too: the
next backup writes new files that Refloat cannot read otherwise. More in
[local repositories](backup-tools.md#local-repositories).

## 3. Run the wizard (10 min)

The first-run wizard walks through:

1. **Connect Docker**: trigger the collector, watch entities appear.
2. **Add your backup repository**: restic, borg or kopia, with its
   address and password (stored age-encrypted, only ever handed to the
   tool's own process; see [backup tools](backup-tools.md)). The address
   of a local repository is its path inside the container.
   Refloat reads the repository right away and shows how many snapshots
   it holds, or why it cannot be read; **Try again** reads it once more.
3. **Live inventory**: services synthesized from Compose projects.
4. **Triage**: confirm which backup paths belong to which services, and
   reject a path proposed for the wrong one. Near-certain matches are
   confirmed for you. This is the moment "probably backed up" becomes a
   **measured RPO**.
5. **First runbook**: export the Markdown recovery document and
   schedule drills: daily L1 (repository integrity) and weekly L2 (verified
   sample restore). The wizard schedules these two levels only.

## 4. Rebuild one app from its backups (10 min, plus the drill)

An L4 drill starts a copy of an app from its backups, in a sandbox
without internet access, and checks that it answers. It needs three more
things.

1. **Map the database dump.** The wizard matches the folders your
   containers mount. The folder your backup job writes dumps to is often
   not one of them. In **Triage**, under "Add a mapping manually", choose
   the service and the repository, and enter the folder's path as it is in
   the backup, for example `/srv/app/dumps`. Do the same for any other
   folder of the app that the wizard did not propose.
2. **Enable the drill plane**, a second Docker proxy that may create
   containers:

   ```bash
   docker compose --profile drill up -d
   ```

   Then, in **Settings**, under "Drill runners (remote engines)", add a
   runner named `sandbox` with the Docker host `tcp://drill-proxy:2375`.
   Refloat checks it right away and shows the engine that answers, or what
   to correct.
   What this proxy allows: [drill plane](socket-proxy.md#drill-plane-optional-opt-in).
3. **Schedule the drills.** In the **Drill Center**, under "Schedule a drill",
   choose the service, level L4 and the runner `sandbox`. An empty
   schedule means once a month. If the app has a PostgreSQL dump, add L3
   the same way; it runs once a week.

Press **Run now** beside the L4 drill. When it has finished, **transcript**
in "Recent runs" shows each step and, above them, the
[recovery closure report](drills.md#recovery-closure-report): what a real
restore still needs that no backup contains. The same report is
`closure.txt` in the **bundle**. If the drill fails, its failure category
says [what to fix](drills.md#what-a-run-produces).

## 5. Let the drills run (ongoing)

- **L0** rebuilds a service's compose file from the graph.
- **L1** runs the backup tool's own check against your repository, which
  must hold a snapshot of the service's data.
- **L2** restores real sampled files to scratch, verifies them and
  extrapolates a full-restore time.
- **L3** restores your newest PostgreSQL dump into a disposable,
  internet-less sandbox container and probes the schema.
- **L4** rebuilds the whole stack in such a sandbox from its backups,
  loads its PostgreSQL, MariaDB or MySQL dump, checks that it answers,
  and writes the recovery closure report.

Every pass stamps the runbook: *"this procedure last worked on
&lt;date&gt;, took &lt;time&gt;, evidence attached."* Every failure
notifies through ntfy, once it is set up in Settings.

Regenerate the runbook whenever the Studio flags it stale, and keep a
printed or off-site copy (open the export's HTML and "Save as PDF"): the
tool assumes it will itself be a casualty of the disaster it documents.

## 6. Let Refloat drill itself (recommended)

The scariest failure is losing the box Refloat runs on. So point Refloat at
the backup of **its own** data directory and let it prove that restore too.

First, back up Refloat's data volume (`refloat_data`, mounted at the data dir
the card shows) to a restic repository: it holds `refloat.db` **and** the age
key. Without the age key, restored credentials are unrecoverable, so make sure
the backup covers it.

Then, in **Settings → Self-protection (Refloat drills itself)**:

1. Choose that repository and the backed-up path.
2. Refloat creates a `refloat` service and schedules weekly L1 + monthly L2
   drills against it: the same machinery it runs on everything else.

Now Refloat's own recoverability is measured and stamped like any other
service. If it ever can't restore itself, you hear about it before you need to.

# Refloat: Design Document

**Name:** Refloat ([Appendix: Naming](#appendix-naming))
**Version:** v0.1, draft for review
**Date:** July 2026
**Target license:** Apache-2.0 (superseded: AGPL-3.0-only, see [D14](deviations-v0.1.md))
**Audience:** self-hosters running Docker Compose (the Kubernetes and Proxmox support described below is not built, except for an experimental read-only report on a Kubernetes namespace; see [Roadmap](#roadmap))

> **One-liner:** Refloat rehearses a homelab migration: it rebuilds a running Docker Compose stack from its backups in a sandbox, on another box if you name one, checks that it answers, and lists what a real restore would still be missing. The same engine runs as a service that documents the lab, repeats the drills on a schedule and keeps the evidence.

---

## Problem statement

Every homelab needs three documents: a service inventory ("what runs where"), a dependency map ("what breaks if this dies"), and a recovery runbook ("how do I rebuild from nothing"). The community consensus in 2026 is still to produce these *by hand*: run an nmap sweep, keep a wiki, review it monthly. In practice the wiki drifts within weeks of any change, and the runbook, if it exists at all, has never been executed end to end.

Backups have the same problem in a worse form. Most labs *make* backups (restic, borg, kopia, `pg_dump`, vzdump) and monitor that the *job* ran. Almost nobody verifies that the *result* is restorable, because manual restore testing is tedious, risky (you might clobber production), and easy to postpone forever. This is Schrödinger's backup: its state is unknown until the one moment you cannot afford a failure. The enterprise world solved this with money: AWS Backup restore testing, Axcient AutoVerify, Commvault verification, commercial dependency mappers like Faddom and Lansweeper. The self-hosted, application-aware tools are few and young ([Prior art and gap analysis](#prior-art-and-gap-analysis)).

Four concrete pain vectors:

1. **Documentation drift.** The wiki says Immich runs on `node2` with volume `photos`; reality moved on two migrations ago. Stale documentation is worse than none: it is confidently wrong at the worst moment.
2. **Schrödinger's backup.** The cron job reports success. Whether the snapshot actually contains a consistent database, whether the restore procedure still works against the current image version, and how long a restore takes are all unknown.
3. **Bus factor.** In most households exactly one person can operate the lab. If that person is unavailable (travel, illness, worse) the family loses access to photos, documents, and passwords, with no map of where anything lives.
4. **Rebuild anxiety.** "If this SSD dies tonight, what is affected, in what order do I bring things back, and how long will it take?" Nobody can answer with numbers, only with hope.

The advice content exists in abundance (guides, blog posts, checklists: all saying "document your lab" and "test your restores"). Tools that boot a whole application from its backup exist but stay small. That fits an unserved need, and it fits equally well a problem people have decided to live with. Whether people use the migration rehearsal is what will tell the two apart.

## Prior art and gap analysis

A survey of the adjacent landscape, and why each item is not this project:

| Project / product | What it does | Why it isn't Refloat |
|---|---|---|
| **HLBuilder** | Design-time planning: draw your intended lab on a canvas, get hardware recommendations, planned IPAM, shopping list | Opposite data-flow direction: human → tool, desired state only, no connection to running infrastructure. AGPL-3.0. Potentially complementary (import a design, diff against reality) |
| **NetBox / Infrahub** | Enterprise infrastructure source-of-truth | Manually populated (or enterprise discovery add-ons), heavyweight, DCIM-oriented, no DR focus, intimidating for homelab scale |
| **Faddom, Lansweeper** | Automatic dependency mapping and topology | Commercial, agent/appliance-based, enterprise pricing |
| **Uptime Kuma, Beszel, Netdata, Grafana stacks** | Monitoring: is it up *right now* | Answers availability, not recoverability. No dependency semantics, no documentation output, no backup awareness |
| **Backrest** | Web UI for restic: schedules backups and `restic check`, discovers Compose stacks to back up | Checks the repository's integrity; its documentation describes no restore drill |
| **Volumerize, docker-stack-backup scripts, muesli/docker-backup, and dozens of similar scripts** | Create backups; some offer manual restore, `--dry-run` restore, or checksum "verify" | They make backups. None schedules application-level restores into isolated environments with health validation, RTO measurement, and reporting |
| **Resistro, Databasus** | Automated restore-testing for databases; Databasus restores into a throwaway database container and compares it with the source | Validates the DB slice, not the application (volumes + config + media + service composition). No lab inventory, no runbook, no dependency graph |
| **Dockstash** | Backs up Docker stacks with restic; its restore drill restores to scratch and compares files with the source | A file-level check, like Refloat's L2: the application is not started |
| **DockNest** | Backup tool that restores an app's latest backup onto a test server, starts it, and checks that its services stay healthy, with an optional web check | The closest in purpose. It tests the backups it made itself; Refloat reads repositories written by other tools |
| **ComposeDrill, RestoreProof, restic-verify** | Young projects that boot an application from its backup and check it | ComposeDrill needs its own recovery bundle, RestoreProof is an agent plugin, and the boot step of restic-verify is optional and configured by hand |
| **FireDrill** | Restores database dumps, and Kubernetes namespaces through Velero, into disposable sandboxes | Its Docker sandbox holds one database container, not a Compose stack |
| **Kymaros** | Kubernetes operator for sandboxed restores with health checks | Kubernetes only; archived in November 2026 |
| **AWS Backup restore testing, Axcient AutoVerify, Commvault** | Scheduled restore validation, VM boot screenshots | Cloud/MSP enterprise products. Not self-hosted, not aware of OSS application stacks, not priced or shaped for homelabs |
| **Velero** | Kubernetes backup/restore engine | An engine, not a verifier: no continuous app-level validation drills, no documentation output, K8s-only |
| **Rundeck / PagerDuty Runbook Automation** | Executes hand-written runbooks | Automation of runbooks a human already wrote. Refloat *generates* the runbook from observed state and *verifies* it |
| **coroot and eBPF service maps** | Observability with automatic service maps | Live traffic topology for debugging, K8s-centric, no persistence-layer awareness, no DR dimension |

The rows on Backrest, Databasus, Dockstash, DockNest, ComposeDrill, RestoreProof, restic-verify, FireDrill and Kymaros were checked on 2026-12-29 against each project's documentation or source; none of these tools was run.

**Where Refloat fits:** booting an application from its backup is no longer unique to it. Refloat combines three things: (1) it discovers a running Compose stack through read-only connections, (2) it rebuilds that stack from the restic, borg or kopia repositories already in use, in isolation, and probes the result, and (3) it reports what a real restore would need that no backup contains. As a service it also generates living documentation (inventory, dependency graph, impact analysis, recovery runbook) from the observed state.

The two pillars reinforce each other and set the project apart: **drills need the inventory** (you cannot resurrect a service without knowing its volumes, images, and dependencies), and **the runbook is only trustworthy because of the drills** (every restore command carries a "last executed successfully on <date>" stamp). A competitor copying one pillar without the other ships a strictly weaker product.

## Goals

- **G1: Fifteen minutes to first value.** One container, pointed at a Docker socket and a restic repo, produces a live inventory and a first exportable runbook in under 15 minutes, on hardware as small as a Raspberry Pi 4 or N100 mini-PC.
- **G2: Verified documentation.** Every restore instruction in the runbook is generated from observed state and stamped with the date and duration of its last successful automated execution. The tagline capability: *a runbook whose commands are CI-tested.*
- **G3: Compose-first, Kubernetes-equal.** Docker/Compose users are the majority and get a first-class experience; Kubernetes (including K3s + GitOps setups) is a peer, not an afterthought. Proxmox and bare-metal hosts are visible layers of the same graph. Only the Compose half is built; for Kubernetes there is an experimental read-only report ([Roadmap](#roadmap)).
- **G4: Measured recovery objectives.** RPO is measured from backup repositories (age of the newest relevant snapshot), RTO is measured by actually performing restores. Both are numbers with evidence, not estimates.
- **G5: Everything exports.** Markdown, HTML, printable PDF, JSON graph, Mermaid/D2 diagrams. The disaster scenario assumes Refloat itself is down; its output must be useful as plain files on a shelf.
- **G6: Safe by architecture.** Zero write access to production infrastructure, enforced by the credential model, not by promises (see [The two-plane security model](#the-two-plane-security-model)).

## Non-goals

Fences matter as much as features. Refloat is **not**:

- **A monitoring or alerting system.** It does not ping your services or page you at 3 a.m. Uptime Kuma and friends exist and are excellent. Refloat answers "could I recover?", never "am I up?". The only alerts it emits concern recoverability: a failed drill, a breached RPO policy, runbook drift.
- **A backup tool.** It never creates backups. It observes and verifies backups made by restic, borg, kopia, vzdump, database dumps, and similar. This keeps Refloat complementary to, never competing with, the tools it depends on, and keeps its write-surface at zero.
- **A dashboard/homepage.** No app-launcher tiles, no weather widgets.
- **Configuration management or auto-remediation.** No writes to production, ever. No "click to fix". Refloat will tell you the restore command; running it against production is deliberately a human act.
- **An enterprise CMDB.** No multi-tenancy, no approval workflows, no ITIL vocabulary in v0.x.
- **A SaaS.** No cloud component, no account, no telemetry by default, fully air-gap capable.

## Product principles

1. **Read-only by design.** The observation plane physically cannot mutate user infrastructure: it holds only read-scoped credentials (auditor roles, view-only tokens, GET-only socket proxies). Safety is a property of the architecture.
2. **Evidence over vibes.** Every statement in the UI and the runbook links back to a raw observation or a drill log. A confidence score always shows its inputs.
3. **Agentless-first.** APIs and sockets before agents. An optional SSH collector exists for bare-metal hosts, with a documented, restricted command allowlist, but no resident daemons on user machines.
4. **The runbook must survive Refloat.** Exports are self-contained plain files. The tool assumes it will itself be a casualty of the disaster it documents.
5. **Local-first.** Runs offline, air-gapped, forever. Internet access is only needed for optional features (probe library updates, release checks) and each is individually disableable.
6. **Boring technology.** A single static binary, an embedded database, no message broker, no microservices. Complexity budget is spent on the drill engine, nowhere else.
7. **Community probes over built-in cleverness.** Application knowledge (how to health-check a restored Immich) lives in an open, versioned, contributable spec library: the project's community flywheel.

## Personas and scenarios

**P1: "Compose Chris."** A NUC and a NAS, ~25 containers across a handful of Compose projects, restic to the NAS and Backblaze B2. Wants to stop wondering whether the photo backup would actually come back. Success for Chris: a weekly digest saying "all 25 services documented, 6 drilled this week, Immich restores in 11 minutes, everything green."

**P2: "K3s Kim."** Three-node K3s, ArgoCD, CloudNativePG, volumes on Longhorn or NFS. Wants drills to run as Jobs in a quota-limited namespace and runbooks organized per namespace. Success for Kim: Refloat deployed via Helm, read-only ClusterRole, drill Jobs visible in Argo like everything else.

**P3: "The Successor."** A non-technical partner or family member who inherits the lab in an emergency. Never opens the web UI. Success: a single printed **emergency card**: what this system is, where the photos and documents physically live, how to reach them if the lab is off, where the password manager is, whom to call.

**P4: "Migrating Max."** Moving apartments or replacing hardware. Uses L4 drills as a *rehearsal mechanism*: resurrect the whole lab on the new box from backups alone, measure real cutover time, find the missing pieces before moving day. `refloat rehearse` does this for one Compose project at a time ([rehearse.md](../rehearse.md)).

Two scenarios that must work end to end:

- **S1: The bad upgrade.** A schema migration bricks a service on Tuesday. The service page shows the last successful L4 drill from Sunday against the pre-migration snapshot, with the exact restore commands and an 11-minute measured RTO. The user restores with confidence instead of spelunking through GitHub issues at midnight.
- **S2: The absent operator.** The operator is unreachable. The Successor takes the printed emergency card, follows five non-technical steps, and reaches the family photo archive directly on the NAS without touching a terminal.

---

## System architecture

### Overview

```
                        ┌─────────────────────────────────────────────┐
                        │                 REFLOAT CORE                │
                        │  ┌───────────┐ ┌──────────┐ ┌────────────┐  │
   read-only creds ────▶│  │ Collector │ │  Graph   │ │  Runbook   │  │
                        │  │ Scheduler │▶│  Engine  │▶│  Generator │  │
                        │  └───────────┘ └──────────┘ └────────────┘  │
                        │        │             │             │        │
                        │  ┌───────────┐ ┌──────────┐ ┌────────────┐  │
                        │  │   Drill   │ │  Store   │ │  Exporters │  │
                        │  │ Scheduler │ │ (SQLite) │ │ md/html/pdf│  │
                        │  └─────┬─────┘ └──────────┘ └────────────┘  │
                        └────────┼────────────────────────────────────┘
                                 │ drill-plane creds (separate, scoped)
                                 ▼
                        ┌─────────────────┐     ┌──────────────────┐
                        │  DRILL RUNNER   │ ... │  DRILL RUNNER    │
                        │ local / remote  │     │  k8s Jobs        │
                        │ sandboxed exec  │     │  quota'd ns      │
                        └─────────────────┘     └──────────────────┘

  Observed sources (read-only):        Verified sources (read-only):
  Docker API · Kubernetes API ·        restic · borg · kopia ·
  Proxmox API · UniFi API ·            vzdump/PBS · pg_dump artifacts
  SSH (allowlisted) · NUT
```

Core is a single Go binary embedding the web UI. Collectors and the drill scheduler are goroutines inside it. Drill runners are the only components that execute anything, and they live behind a separate credential boundary ([The two-plane security model](#the-two-plane-security-model)). State lives in SQLite by default (PostgreSQL optional for larger installs).

### The two-plane security model

The central design tension: the product promise is "read-only by design", yet restore drills must, by definition, create containers, volumes, and networks somewhere. Resolving this honestly, rather than hand-waving it, is a core differentiator, because the target audience is precisely the crowd that reads the fine print on Docker socket access.

**Observation plane.** Every collector authenticates with credentials that *cannot* write: Proxmox `PVEAuditor` role tokens, a Kubernetes `ClusterRole` limited to `get/list/watch`, a UniFi read-only local account, restic/borg/kopia repository access used only for `snapshots`/`stats`/`check`/`restore` (restic write operations are never invoked; append-only repo credentials are recommended and documented), and the Docker Engine API behind a GET-only socket proxy (a ready-to-paste `docker-socket-proxy` configuration ships in the docs, with `POST=0` and only the required read endpoints enabled). The core process holds no write credential to any production system. This is verifiable by the user in five minutes, and the documentation walks them through verifying it.

**Drill plane.** Drills execute in explicitly provisioned, disposable contexts that the user creates on purpose:

- **`runner-remote` (recommended):** a sacrificial machine or VM (an old laptop, a Proxmox VM) reachable over SSH or Docker TLS. Worst case blast radius: a box whose job is to be expendable.
- **`runner-k8s`:** Jobs in a dedicated `refloat-drills` namespace with a `ResourceQuota`, a default-deny `NetworkPolicy`, and no access to production PVCs.
- **`runner-local` (convenience):** the same Docker host, through a *second* socket-proxy profile that allows create/start/remove, but the runner enforces that every object it touches carries the `rf-drill-` name prefix and the `app.refloat.io/drill=true` label, and it refuses to operate on anything else. Documented as the lower-isolation option.

Production volumes are never mounted into drill contexts under any code path; restores always target freshly created, prefixed volumes. The two planes use different credential stores, and the UI displays them as separate trust zones.

### Collectors

Each collector is pull-based on its own schedule, emits typed observations, and retains the raw API payload (compressed, retention-limited) as evidence. Planned set:

- **`docker`**: containers, images (with digests), volumes, bind mounts, networks, healthchecks, restart policies, and Compose metadata via `com.docker.compose.*` labels, which yields project/service grouping for free.
- **`compose-fs`** *(optional)*: reads Compose files from a path or git checkout to capture *desired* state, enabling desired-vs-running drift detection.
- **`kubernetes`**: workloads, pods, PVCs, StorageClasses, Services/Ingresses, plus recognized CRDs (CloudNativePG `Cluster`s get first-class treatment: Refloat understands their backup/WAL configuration). Namespace-scopable.
- **`proxmox`**: nodes, VMs/LXCs, storage, disks with serials and SMART, vzdump job results; Proxmox Backup Server integration in a later cycle.
- **`unifi`**: clients, switches, port assignments, VLANs; maps hosts to physical switch ports for the runbook's network chapter.
- **`nut`**: UPS status and which hosts are powered by which UPS (`POWERED_BY` edges feed the boot-order planner).
- **`host-ssh`** *(optional)*: key-based, with a strict command allowlist (`lsblk`, `df`, `systemctl list-units`, `smartctl` via a documented sudoers snippet) for bare-metal services outside containers.
- **`backup-restic` / `backup-borg` / `backup-kopia`**: repository inventory: snapshots, tags, paths, sizes, timestamps. The newest relevant snapshot's age *is* the measured RPO per service.
- **`db-dumps`**: recognizes `pg_dump`/`mysqldump` artifacts inside repos or on paths via naming patterns, mapped to services in the triage queue ([Service identity and mapping](#service-identity-and-mapping)).
- **Later:** TrueNAS/ZFS (`zpool status`, dataset snapshots), Synology, Home Assistant, Tailscale/Headscale (documenting the remote-access entry points is runbook gold).

### Entity graph and inference

**Nodes:** `Host`, `Hypervisor`, `VM`, `LXC`, `Container`, `ComposeProject`, `K8sWorkload`, `Volume`, `BindMount`, `Disk`, `Dataset`, `Network`, `VLAN`, `SwitchPort`, `UPS`, `BackupRepo`, `BackupSnapshot`, `Service` (the logical unit users think in), `Endpoint`.

**Edges:** `RUNS_ON`, `MOUNTS`, `STORED_ON`, `ATTACHED_TO`, `MEMBER_OF`, `DEPENDS_ON`, `BACKED_UP_BY`, `POWERED_BY`, `EXPOSES`, `ROUTES_TO`.

Dependency inference draws from sources in decreasing order of confidence:

1. **Explicit**: Compose `depends_on`, Kubernetes `ownerReferences`, probe-spec `requires`.
2. **Structural**: shared network membership plus an environment variable resolving to another service's DNS name (`DATABASE_URL=postgres://immich-db:5432/...` creates a high-confidence `DEPENDS_ON` edge). Env values are scanned for *hostnames only*; secrets are never persisted ([Security model and threat considerations](#security-model-and-threat-considerations)).
3. **Heuristic**: image-based conventions from the probe library.
4. **Observed traffic** *(deferred, opt-in)*: conntrack/eBPF sampling is explicitly out of scope until v1.x; it drags in agents and privacy questions that the first releases do not need.

**Provenance is a first-class property.** Every node and edge is tagged `observed` (raw API fact), `inferred` (rule id + confidence 0–1 + human-readable explanation), or `asserted` (user-confirmed or user-created). The UI renders the three classes distinctly; runbook generation only trusts `observed`, `asserted`, and `inferred` above a configurable threshold. Conflicts between an assertion and fresh observations surface as review tasks rather than silent overwrites: the original observation is never destroyed, and resolution is a layer on top of evidence, not a mutation of it. This is the same discipline entity-resolution systems use, and it is what keeps the graph trustworthy after two years of lab churn.

**Impact analysis** is reverse reachability: select `Disk sdb` → "2 volumes, 5 containers, 3 services affected (Immich, Paperless-ngx, CNPG replica)". The **what-if simulator** marks any node failed and recomputes, answering P4-style questions ("what actually depends on the NAS?") before hardware changes.

### Service identity and mapping

The genuinely hard problem is the join: {containers} × {backup snapshot paths} × {probe specs} → logical **Services**. Automatic mapping uses Compose project labels, Kubernetes `app.kubernetes.io/*` labels, restic tags, and volume-name/path heuristics. Everything ambiguous lands in a **triage queue**: "restic path `/srv/immich/library` looks like it belongs to service *Immich*: confirm?" A confirmation becomes an `asserted` mapping and persists across restarts and re-discovery. Design target: after 20 minutes of triage on a 30-service lab, mappings are ≥95% resolved and stay resolved.

### Snapshots, drift, and the timeline

Every collection cycle produces a content-addressed graph snapshot; diffs between snapshots drive a **timeline** view: new container appeared, image tag changed, volume grew 40%, *backups for service X stopped four days ago* (an RPO breach, one of the few notifications Refloat will ever send). Exported runbooks record the graph hash they were generated from, so the UI can show "your printed runbook is stale in 3 places" and list exactly which pages to re-print.

### Runbook generator

Output structure, in reading order for a stressed human:

1. **Cover**: lab name, generation date, and the verification summary: "34 of 41 restore procedures executed successfully within the last 30 days."
2. **Emergency card** (one page, non-technical, printable on its own): what this system is, where photos/documents physically live, how to reach them if everything is off (e.g., direct NAS access steps), where credentials live (*a reference to the password manager and its location, never a secret itself*), whom to call. Written for persona P3.
3. **Hardware and network**: hosts with disk serials, VLAN map, switch-port assignments, WAN/VPN entry points (which WireGuard endpoint, which port).
4. **Boot order**: a topological sort of the dependency graph across layers: power → network → storage → hypervisor → data stores → applications. Regenerated, not hand-maintained.
5. **Per-service chapters**: identity and purpose, where it runs, image@digest, volumes and sizes, config locations, backup repo + newest snapshot + measured RPO, the concrete restore procedure templated from observed state, and the **verification stamp**: *"last executed successfully 2026-07-12, RTO 11m42s, drill #182, evidence bundle eb-4f21"*. This stamp is the product.
6. **Total-loss scenario**: rebuild from bare metal, ordered, with the measured cumulative time.

Formats: Markdown (canonical), HTML, print-CSS PDF, JSON graph, Mermaid/D2 diagram sources. Optional git auto-commit of exports for the docs-as-code crowd. Templates are user-overridable (Go templates); French localization is the first i18n target after English.

### Drill engine

A **drill** is a scheduled verification job against a Service, at one of five levels of increasing cost and confidence:

| Level | Name | What it proves | Typical cadence |
|---|---|---|---|
| **L0** | Config resurrection | The runtime definition (Compose project / manifests) can be reconstructed from observations alone, no data involved | on change |
| **L1** | Repo integrity | `restic check` / `borg check` / `kopia verify` passes; repo reachable, structure sound | daily |
| **L2** | Sample restore | N random files + the newest files restore to scratch and match repo checksums; measured throughput extrapolates full-restore time | weekly |
| **L3** | Data-store restore | The DB dump or DB volume restores into an ephemeral engine container (`postgres:16` etc.); integrity probes pass (key tables non-empty, migrations table present, newest row within RPO window) | weekly |
| **L4** | Full resurrection | The entire service stack reconstructs in a sandbox from backups alone, starts, passes application-level probes; wall-clock **RTO** measured; evidence captured | monthly |

**L4 mechanics.** The runner renders the service definition with the project renamed to `rf-drill-<svc>-<ts>`, creates fresh prefixed volumes, restores backup data into them, attaches everything to a dedicated network with **egress denied by default** (a restored Nextcloud must not email users, a restored *arr must not hit indexers, a restored anything must not phone home), publishes no ports (probes run from inside the sandbox network), starts containers in probe-spec order, waits for readiness, runs the checks, records wall-clock time as measured RTO, captures evidence (probe transcripts, container log tails, optionally a headless-browser screenshot of the login page for web apps), then tears everything down and reclaims space.

**What L4 does not prove.** Every secret is a placeholder PostgreSQL trusts the sandbox network, and MariaDB and MySQL accept the placeholder beside the real passwords, so a pass does not show that the restored passwords work. External services are unreachable because egress is denied. The full list is in [drills.md](../drills.md#what-l4-does-not-prove).

**Recovery closure report.** Every L4 run lists what a real restore would need that no backup contains, such as secrets, mounts in no backup and unpinned images ([drills.md](../drills.md#recovery-closure-report)). `refloat rehearse` runs one L4 drill from the command line, without the service, and prints this report.

**Hard safety rails**, enforced in the runner, not in documentation:

- production volumes are never mounted; only `rf-drill-*` objects may be created, started, or removed
- default-deny egress in every sandbox; DNS resolves only within the sandbox
- budgets: max scratch disk, max wall-clock duration, CPU/memory limits, concurrency 1 by default, allowed time windows (e.g., 03:00–06:00)
- drill-time secrets (a DB password recovered from a backup) live only in the runner's memory and are redacted from logs and evidence
- images are pinned by the digest recorded at observation time: a drill never pulls `:latest`
- orphan GC: anything labeled `app.refloat.io/drill=true` older than its TTL is reaped on runner start

**Failure taxonomy**: each failure mode maps to distinct guidance: repo unreachable · expected snapshot missing · restore error · container start failure · probe failure · timeout/budget exceeded. A probe failure on a successfully restored stack is the interesting case (the backup may be fine but the procedure is wrong) and is reported as its own category.

### Restore Confidence Score

Per service, 0–100, with the formula always visible in the UI (*evidence over vibes*):

```
score = W(depth) × recency_decay(Δt_since_pass, τ) × rpo_factor × volume_coverage
```

where `W(depth)` weights the deepest recently-passed drill level, `recency_decay` halves confidence over a configurable τ (default 45 days), `rpo_factor` penalizes backups older than the service's RPO policy, and `volume_coverage` is the fraction of the service's mounted data actually present in a verified repo. Services carry a user-set criticality tier (gold/silver/bronze) that weights the lab-wide score and sets default drill cadence. Deliberately no streaks, no shame mechanics: one calm weekly digest and factual numbers.

### Probe library

Application knowledge lives in `probes/`, under Apache-2.0, one YAML spec per app. Draft spec:

```yaml
apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata:
  name: immich
match:
  images: ["ghcr.io/immich-app/immich-server*"]
  compose_service_hints: ["immich-server", "immich_server"]
requires: [postgres, redis]
volumes:
  - role: media-library
    mount_hints: ["/usr/src/app/upload"]
restore:
  order: [postgres, redis, immich-server]
  ready:
    http: { path: /api/server-info/ping, expect_status: 200, timeout: 120s }
checks:
  - name: assets-present
    sql:  { engine: postgres, query: "SELECT count(*) FROM assets", expect: "> 0" }
  - name: api-alive
    http: { path: /api/server-info/statistics, expect_status: 200 }
success: all
```

When no spec matches, a **generic fallback** applies: the container's own `HEALTHCHECK` if defined, else TCP/HTTP 200 on the first exposed port. The fallback keeps every app drillable at L4 in degraded mode; the spec library upgrades the signal. Launch target: specs for the top 50 selfhosted apps (Immich, Paperless-ngx, Jellyfin, Nextcloud, Vaultwarden, Home Assistant, the *arr family, Gitea/Forgejo, Grafana, Uptime Kuma…), seeded by the maintainer, grown by contribution: this is the project's community flywheel and its lowest-friction "good first PR".

### Data model and storage

SQLite (WAL mode) by default; PostgreSQL optional. Core tables: `entities(id, kind, natural_key, attrs_json, first_seen, last_seen)`, `edges(src, dst, kind, provenance, confidence, evidence_ref)`, `observations(collector, ts, payload_zst)` with retention policy, `services`, `mappings`, `probes`, `drills`, `drill_runs(status, rto_ms, evidence_bundle)`, `runbook_exports(graph_hash, format, path)`, `settings`, `users`. Evidence bundles are tarballs on disk, pruned by policy.

**Dogfooding requirement (v0.2):** Refloat backs up its own SQLite database and evidence directory through whatever repo the user configures, and *drills its own restore*. A recoverability tool that cannot prove its own recoverability is disqualified from the conversation it wants to start.

---

## Security model and threat considerations

Refloat's own database is a treasure map of the user's lab: topology, versions, backup locations, entry points. That makes the app itself the most sensitive service it documents, and it must behave accordingly.

**Authentication and exposure.** Local accounts (argon2id) by default; optional OIDC (Authentik, Keycloak, Pocket ID) for SSO labs. The documentation's default stance is *do not expose Refloat publicly*: access it over the lab VPN. Sane session handling, CSP, and no third-party assets (fully self-contained UI, air-gap friendly).

**Secrets.** Credentials for collectors and runners are encrypted at rest with an `age` key supplied at startup (file or environment). Wherever a reference suffices, "the credentials are in Vaultwarden under *NAS admin*", Refloat stores the reference, not the secret. Environment variables captured during observation are filtered through a redaction list (`*PASSWORD*`, `*SECRET*`, `*TOKEN*`, `*KEY*`…) *before* persistence; only hostnames extracted for dependency inference survive.

**Telemetry.** None. No phone-home, no update pings unless the user enables the release-check toggle. An optional, documented, opt-in anonymous counter may exist someday; default-off is a product identity commitment.

**Supply chain.** Signed releases (cosign), SBOM published per release, SLSA-style provenance, digest-pinned base images, DCO on contributions. The target audience notices these things, and a recoverability tool with a sloppy supply chain would be self-parody.

**Drill-plane threats.** A backup could contain hostile content (a compromised image reference, a config that exfiltrates). Mitigations: drills run from digests recorded at observation time, with no egress, no published ports, resource caps, non-root where the app allows, on an expendable runner. Restored data is user PII by definition (photos, documents), so drills execute only on user hardware, evidence bundles favor transcripts over data dumps, and evidence retention defaults are short.

**Docker socket honesty.** The docs state plainly that even read-only socket access reveals a lot, present the socket-proxy configuration as the norm, and show the user how to verify with `curl` that write endpoints are rejected. Trust is built by explaining the risk better than the critics would.

## API and extensibility

- **REST + OpenAPI**, with read-only API tokens so Homepage/Homarr widgets and scripts can display confidence scores.
- **`/metrics`** (Prometheus): drill outcomes, measured RPO/RTO per service, confidence scores, collector freshness. Homelabbers will pull these into Grafana within a week of release; that dashboard screenshot is organic marketing.
- **Notifications:** ntfy, Gotify, Apprise, generic webhook. Only recoverability events (drill failed, RPO breach, weekly digest, runbook drift).
- **Collector SDK:** a small Go interface for in-tree collectors; an external gRPC collector protocol is deliberately deferred until at least three concrete third-party requests exist.
- **Probe spec** as the primary public extension surface ([Probe library](#probe-library)).

## UX outline

**Onboarding wizard:** choose a first collector → paste read-only credentials (with copy-paste snippets for creating them) → watch the inventory populate live → confirm a handful of service mappings → export a first Markdown runbook. Target: under 15 minutes, and the wizard's last screen offers to schedule the first L1/L2 drills.

**Primary views:** Graph (cytoscape.js; filters by provenance and confidence; impact mode), Services (list with confidence scores and RPO/RTO columns), Service detail (evidence tabs: observations, mappings, drills, runbook chapter preview), Drill Center (queue, calendar, budgets, evidence viewer with transcript replay), Runbook Studio (template selection, live preview, export, git sync, staleness diff), Timeline (drift), Triage (mapping confirmations, conflict resolutions).

**Design language:** calm and print-conscious. This is a tool people consult under stress; the emergency card and runbook PDFs are typographic first-class citizens, not afterthoughts. Accessibility (keyboard, contrast) from v0.1; the Successor persona may be using it on a bad day.

## Deployment

A single multi-arch container (`amd64`/`arm64`, distroless) plus an optional runner image. A two-service Compose file is the canonical install; a Helm chart serves the K8s crowd. Idle footprint target: under 150 MB RAM, negligible CPU, suitable for a Pi 4. Air-gapped installation documented from day one (image tarballs, offline probe-library bundle).

## Technology choices

| Concern | Choice | Rationale |
|---|---|---|
| Core language | Go | single static binary, cross-compilation, ecosystem fit (all major collectors have Go clients), CNCF native |
| UI | React + TypeScript + Vite + Tailwind, embedded via `go:embed` | boring, hireable, no server-side rendering complexity |
| Graph rendering | cytoscape.js | proven at this scale, avoids canvas re-invention |
| Store | SQLite (WAL) default, PostgreSQL optional | zero-dependency install first |
| Backup tool integration | pinned subprocess invocation with `--json` parsing | restic/borg/kopia have no stable embedding APIs; version pinning + output contracts tested in CI |
| PDF | print-CSS via headless Chromium in CI-built export path, with pure-HTML print fallback | decision open ([Open questions](#open-questions)) |
| Scheduling | in-process cron | no external queue |
| License | **Apache-2.0** | non-negotiable: the CNCF path requires it, and it maximizes adoption. (Contrast: HLBuilder's AGPL forecloses that route.) Superseded by [D14](deviations-v0.1.md). |
| Contributions | DCO, CODEOWNERS, governance doc early | signals seriousness before the first external maintainer arrives. Outside `probes/`, code contributions are not accepted for now ([ADR-0005](../adr/0005-agpl-for-refloat-apache-for-probes.md)). |

## Roadmap

Progress is tracked in [milestones.md](../milestones.md).

**v0.1: MVP (shipped).** Docker + restic collectors; graph with provenance; service mapping triage; Markdown runbook export (including emergency card); drills L0-L2 for any service and L3 for PostgreSQL dumps; probe specs for Immich, Paperless-ngx, and Vaultwarden; ntfy notifications; Compose deployment.

**v0.2: Full resurrection (built).** L4 on the local engine or a named remote one; drift timeline; Prometheus metrics; borg + kopia; print-ready HTML runbook; self-drill dogfooding.

**Migration rehearsal (built, current focus).** The recovery closure report, `refloat rehearse`, and an unattended [trial on real apps](../../examples/l4-trial/README.md). The trial has run with the sandbox on the app's own Docker engine and on a second machine across a network.

**Kubernetes report (experimental).** `refloat kube-report` prints a read-only report on one namespace: the newest completed backup of each claim, with Longhorn as the first backup source, and the Secrets and ConfigMaps that no volume backup holds. It restores nothing and proves no restore. The server and the web interface do not use it. See [kubernetes.md](../kubernetes.md), [ADR-0007](../adr/0007-read-only-recovery-report-for-kubernetes-longhorn-first.md) and [D15](deviations-v0.1.md).

**Withdrawn.** The earlier plans for v0.3, v0.4 and v1.0 no longer stand: the resident Kubernetes collector and the Kubernetes runner; Proxmox, UniFi and NUT collectors; the what-if simulator, desired-vs-running drift, OIDC, D2 exports and French localization; the target of 30 probe specs and the CNCF application (see [D14](deviations-v0.1.md)). Other sections of this document still describe some of these as part of the original design; none is built or scheduled.

**Explicitly deferred:** eBPF/conntrack traffic inference, HA deployments, resident agents, multi-tenancy, any SaaS component.

## Community and positioning strategy

**Positioning sentence:** *"Backrest backs up; Uptime Kuma watches; Refloat proves you can come back."* Refloat works with the backup tools its audience already runs.

**What the pitch leads with:** the migration rehearsal. A move to a new box gives the work a date, and the closure report gives the user a list of things to fix. Resident mode, the scheduled service described in [System architecture](#system-architecture), comes second, for users who want the drills to continue after the move. The restore confidence score and the lab score stay in the product and out of the pitch.

**Launch:** the demonstration is `refloat rehearse` on Immich, with its closure report. The earlier launch plan, including a probe-contribution bounty board for the top 50 apps, is withdrawn.

**CNCF angle** (dropped, see [D14](deviations-v0.1.md))**:** the Sandbox pitch is *application-level restore validation and generated recovery documentation*: a verification layer the backup/DR segment of the landscape lacks (engines create and restore; nothing continuously proves restorability at the application level, on-prem, vendor-neutrally). Prerequisites before applying: Apache-2.0 (done by construction), adoption evidence, ≥3 maintainers not from one household, governance docs, and ideally one conference talk ("Schrödinger's backup: continuous restore verification for everyone").

## Risks and mitigations

- **Socket-access fear** → GET-only proxy as the documented norm, verifiable claims, honest threat-model page. The security-conscious crowd converts into the loudest advocates when treated as adults.
- **Drill cost on modest hardware** → L1/L2 defaults, budgets and time windows, `runner-remote` guidance ("your old laptop is your disaster-recovery datacenter").
- **Probe rot as apps evolve** → generic fallback keeps L4 functional; a weekly CI job runs every spec against upstream `latest` images and auto-files issues on breakage.
- **Scope creep toward monitoring** → the [Non-goals](#non-goals) are a fence, and every feature request gets tested against it in the issue template.
- **An adjacent project pivots into discovery** → what sets this project apart is the drill engine + evidence model + probe library, which require the whole system; partial copies ship a weaker promise ([Prior art and gap analysis](#prior-art-and-gap-analysis)). Interop beats rivalry: an HLBuilder design could be imported as desired state and compared with reality.
- **Restored PII in drills** → local-only execution, transcript-not-data evidence, short retention defaults, redaction list.
- **Solo-maintainer bandwidth** → weekend-sized milestones, v0.1 scope is sacred, "no" is the default answer to feature requests, and the probe library is designed to grow without the maintainer.

## Success criteria

- **TTFR** (time to first runbook) p50 < 15 minutes, measured via opt-in wizard feedback.
- One verified L4 resurrection of a flagship app (Immich) demonstrated in a < 3-minute video.
- The testimonial that matters: *"Refloat told me my backup was broken before I needed it."* One authentic instance of that sentence in the wild is worth more than a thousand stars, though the stars will follow it.

## Open questions

1. PDF pipeline: headless-Chromium quality vs. dependency-free print-CSS; decide during v0.2.
2. Evidence retention defaults: how short is short enough for PII comfort without destroying diagnostic value?
3. `compose-fs` desired-state ingestion: is it worth having? (Not planned; Refloat documents *reality*, not intent.)
4. Probe spec expressiveness: fixed matchers (current draft) vs. CEL expressions; freeze only after ten real specs are written.
5. Confidence-score weights: publish the default formula and let early users bikeshed it in the open; the discussion itself is community-building.
6. How much UniFi detail belongs in the runbook before it becomes noise? (Likely answer: switch-port table yes, per-client inventory no.)
7. Should L3 support MySQL/MariaDB at v0.1, or is PostgreSQL-first acceptable for the initial audience? (Current lean: PostgreSQL-first; the flagship probe apps are Postgres-backed.)

---

## Appendix: Naming

**Refloat** means to set a grounded ship afloat again, which is what a restore does for a lab. A check for collisions found no backup or infrastructure project of that name; the nearest are a skateboard firmware package and a float parser for Go.

## Appendix: Glossary

**RPO** (Recovery Point Objective): the maximum acceptable age of the newest backup, here *measured* as the age of the newest relevant snapshot, not declared. **RTO** (Recovery Time Objective): how long recovery takes, here *measured* by actually performing it in a drill. **Drill**: a scheduled, isolated, automated verification of recoverability at levels L0–L4 ([Drill engine](#drill-engine)). **Evidence bundle**: the retained artifacts (transcripts, log tails, timings) proving a drill's outcome. **Emergency card**: the one-page, non-technical recovery entry point for a non-operator ([Runbook generator](#runbook-generator)). **Provenance**: whether a graph fact is observed, inferred, or asserted ([Entity graph and inference](#entity-graph-and-inference)). **Two-plane model**: the credential separation between read-only observation and sandboxed drill execution ([The two-plane security model](#the-two-plane-security-model)).

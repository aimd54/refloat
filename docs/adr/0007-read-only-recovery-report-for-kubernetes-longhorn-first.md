# ADR-0007: A read-only recovery report for Kubernetes, on Longhorn first

- Status: accepted
- Date: 2026-12-30
- Deciders: aimd54

## Context

Refloat observes Docker Compose projects and reads restic, borg and kopia
repositories. On Kubernetes, volumes are often backed up by the storage
layer instead, in a format those tools cannot read. Someone who runs apps
there has the same question as a Compose user: would these backups bring
the app back, and what would still be missing?

To learn what a tool can find out through the cluster's API, three
restores were done by hand on 2026-12-30, each into a disposable
namespace, from the backups of Longhorn v1.12, a storage system for
Kubernetes that backs up its own volumes:

| Restore | Volumes restored in | Application answered after |
| --- | --- | --- |
| An app with SQLite and files | 35 s | 22 s |
| An app with PostgreSQL, from its live volume | 21 s | 62 s, image pull included |
| The same app, from a `pg_dump` file | 17 s | 12 s |

The records of both apps came back. The PostgreSQL app stored no media
files, so restoring those was not proven. The restores also showed:

- Longhorn records which volume each backup belongs to. A claim leads to
  its backups through the API alone, with no name to guess.
- What no backup held was the same in kind each time: Secrets, ConfigMaps
  and the manifests. The workload names the Secrets it needs, and often
  the keys in them.
- The backup target reported itself available while the storage behind it
  was off. Only the time of its last sync stopped moving.
- A dump was almost a day older than the volume backup beside it.
- A backup's size says little about its content: an empty 20 GiB volume
  made a backup of about 500 MiB.

The fields involved were read in the source of Longhorn v1.12.0 and
v1.12.2 on 2026-12-31. They are in the API group `longhorn.io`, version
`v1beta2`, on objects in the namespace Longhorn is installed in, by
default `longhorn-system`:

| Fact | Where |
| --- | --- |
| The claim's Longhorn volume | `spec.volumeName` of the claim, then `spec.csi.volumeHandle` of the persistent volume, when `spec.csi.driver` is `driver.longhorn.io` |
| The backup's volume | the label `backup-volume` on the `backups` object, set when it is created; `status.volumeName`, empty until the backup has been read back from the target |
| The backup is complete | `status.state` is `Completed` |
| The time of the data in it | `status.snapshotCreatedAt`; `status.backupCreatedAt` is when the upload finished |
| Its size | `status.size`, a string of bytes that counts whole backup blocks |
| The target's state | `status.available` and `status.lastSyncedAt` of the `backuptargets` object |
| How often the target is synced | `spec.pollInterval` of the same object; zero turns polling off |

Longhorn writes `available` when an attempt to reach the target ends, so
the value describes the last attempt that ended. `lastSyncedAt` moves
only after a sync that succeeded. With polling off it does not move on a
schedule, and its age alone proves nothing.

## Decision

Refloat reads a Kubernetes namespace and reports what a restore of it
would have and what it would miss. It restores nothing in a cluster.

- The report lists, for each claim of the workloads in the namespace, its
  newest completed backup and the time of the data in it. A claim with no
  backup is a gap.
- It lists the Secrets, with the keys the workloads name, and the
  ConfigMaps. It says that no volume backup holds them, and does not
  claim that they are lost: they may be kept elsewhere, in Git for
  instance.
- It warns when the backup target has not synced recently, whatever
  availability the target reports.
- What it could not read, for lack of a permission or of an answer, is
  stated in the report and never shown as an empty list.
- It never says that a restore works. Its wording and its result differ
  from those of a drill, which is the only thing that proves one.
- Longhorn is the first backup source, behind an interface of its own:
  given a persistent volume, return its backups with their state, data
  time and size. Another source implements the same interface.
- The credentials allow `get` and `list` only: on
  `persistentvolumeclaims`, `pods`, `deployments.apps` and
  `statefulsets.apps` in the namespace, on `persistentvolumes`, which
  belong to the whole cluster, and on `backups`, `backuptargets` and
  `volumes` of `longhorn.io` in Longhorn's namespace. Secrets and
  ConfigMaps are not among them, since both `get` and `list` return their
  content.

## Alternatives

- **Drills in the cluster from the start.** They are what proves a
  backup. They need the right to create and delete volumes beside
  production ones, and RBAC cannot limit that right to a name prefix:
  `resourceNames` takes exact names, and does not apply to `create`. They
  also need a test in each run that the network plugin enforces the
  isolation. That is a separate decision.
- **Restoring the volumes into a Docker sandbox.** Longhorn restores into
  its own volumes, so the data would have to be copied out through a pod,
  and the manifests translated to Compose.
- **`VolumeSnapshot` as the first source.** It is the generic API, but it
  is an extension: its resource definitions, a snapshot controller and a
  snapshot class must be installed, which is not so in every cluster. A
  snapshot may also live on the same storage as the volume it protects.
- **VolSync or K8up first.** Both can write restic repositories, which
  Refloat reads. They were not tried, and are the likely second source.
- **Staying with Compose only.** It adds no second platform to maintain,
  but gives Kubernetes users no answer, although the API already holds most
  of it.

## Consequences

- Refloat can be tried on a cluster with credentials that cannot change
  anything and cannot read a Secret through the API.
- A workload's manifest can hold secrets written directly in its
  environment or its command, and these credentials can read it. Such
  values are redacted before anything is stored or printed, as for Docker
  containers.
- The age of a dump inside a volume is unknown to this report, because it
  opens no volume. The report says so for database workloads.
- Workloads run by an operator, such as a database cluster, may own claims
  that no Deployment or StatefulSet names. They are found through the pods.
  So are DaemonSets, Jobs and CronJobs: one that has no pod when the report
  runs is not seen, and the report states this limit.
- The backups listed are Longhorn's records in the cluster. When the target
  has not synced, they may name a backup that is no longer there.
- The Longhorn resources are its own API and can change between versions.
  Tests run against the versions the documentation names.
- The permissions above were derived from the API calls of the three
  restores, which ran as an administrator. They must be tried alone before
  a release.
- Drills in a cluster need a new record. It has to settle how deletion is
  kept away from production volumes, how a restored volume stays out of
  the scheduled backups, and how isolation is tested in each run.
- Revisit if few users run Longhorn, or if a second source does not fit
  the interface.

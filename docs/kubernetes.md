# Report on a Kubernetes namespace (experimental)

`refloat kube-report` reads one Kubernetes namespace and prints what a
restore of it would have, and what it would miss. It is a report, not a
restore test: it restores nothing, opens no backup, and never says that a
restore works. Only a restore shows that. Refloat's drills do it for
Docker Compose projects, and cannot do it in a cluster.

The command is experimental: its options, its output and its JSON can
change. [ADR-0007](adr/0007-read-only-recovery-report-for-kubernetes-longhorn-first.md)
gives the reasons behind it.

```bash
refloat kube-report --namespace photos
```

## What it reports

- **Claims.** For each persistent volume claim the workloads use, the
  newest completed backup and the time of the data in it. `NO BACKUP` means
  that the backup system answered and records none. `UNKNOWN` means that it
  could not be asked, or that the claim and its volume do not match, with
  the reason. Claims that no workload uses are listed apart. A claim that a
  StatefulSet's replicas need and that does not exist is `UNKNOWN`.
- **Doubts about a backup.** Newer backups that failed or are not finished,
  a record that names another volume (it is not counted), an error recorded
  beside a completed backup, a backup without a data time, and a backup
  target that is not known.
- **Backup targets.** A warning when a target has not synced for three of
  its poll intervals (at least 15 minutes), has never synced, does not
  sync on a schedule, or reports itself unavailable. A target can report
  itself available while its storage is off, so the time of the last sync
  is what counts.
- **Secrets and ConfigMaps.** Those the workloads name, with the keys when
  the workload names them: in `env`, `envFrom`, volumes, projected volumes
  and `imagePullSecrets`, init containers included. No volume backup holds
  them. They are not read, and may be kept elsewhere, in Git for instance.
- **Secrets written in manifests.** The variable, command, probe or lifecycle
  hook that holds what looks like a secret. The value is dropped when the manifest is read
  and is never shown.
- **Databases.** Workloads whose image name is that of a database server.
  The report opens no volume, so it does not know whether one holds a dump,
  nor how old the dump is.
- **Volumes that are not claims**, such as `hostPath` and `nfs`. Their
  backups are not checked.

## Permissions

[`deploy/kubernetes/kube-report-rbac.yaml`](../deploy/kubernetes/kube-report-rbac.yaml)
is an example for the namespace `photos`. Edit the namespace, then:

```bash
kubectl apply -f kube-report-rbac.yaml
```

It creates a service account that may only `get` and `list`:

| Resource | Where |
| --- | --- |
| `persistentvolumeclaims`, `pods`, `deployments.apps`, `statefulsets.apps` | the namespace |
| `backups`, `backuptargets` and `volumes` of `longhorn.io` | Longhorn's namespace |
| `persistentvolumes` | the whole cluster |

Secrets and ConfigMaps are not in the list. A manifest can hold a secret
written in it, though, and these rights can read manifests.

To use the account from outside the cluster, create a token that expires
and put it in a kubeconfig of its own:

```bash
(umask 077; kubectl config view --raw --minify --flatten > report.kubeconfig)
kubectl --kubeconfig report.kubeconfig config unset users
kubectl --kubeconfig report.kubeconfig config set-credentials refloat-report \
  --token "$(kubectl -n refloat create token refloat-report --duration=1h)"
kubectl --kubeconfig report.kubeconfig config set-context --current --user refloat-report
refloat kube-report --kubeconfig report.kubeconfig --namespace photos
```

## Credentials

The command uses `--kubeconfig`, then `$KUBECONFIG`, then
`~/.kube/config`, then the service account of the pod it runs in.
`--context` selects a context of the file.

| Method | Supported |
| --- | --- |
| Token, token file, client certificate | yes |
| Service account of the pod | yes |
| Credential plugin (`exec`), as managed clusters often use | no |
| `auth-provider`, username and password, impersonation (`as`) | no |
| Several files in `$KUBECONFIG` | no |

What is not supported stops the command with an error, and so does a server
address that holds a user name, a query or a fragment. A user without any
credentials gives a warning, and its requests are anonymous.

With `insecure-skip-tls-verify`, or over http, nothing proves which server
answers, so the report could be made up. The command then warns on stderr
and in the report, and `server_authenticated` is `false` in the JSON. It
refuses `insecure-skip-tls-verify` beside a certificate authority.

For a cluster whose kubeconfig uses a plugin, use the service account's
token as above.

## Exit status

The status says how much was read, and nothing about the backups:

| Status | Meaning |
| --- | --- |
| 0 | Everything the report needs was read. It can still list claims without a backup |
| 2 | Usage or setup error, or nothing was read or found |
| 3 | The report is incomplete, and says what is missing |

`--json` prints one object. `restore_tested` is always `false`. In a
script, read `complete`, then the `state` of each entry of `claims`:
`backup_recorded`, `no_backup` or `unknown`. A list that could not be read
is `null`, never empty, and `not_read` gives the reason. A list can also be
partial: `complete` is then `false`. `doubts` and `newer_not_completed` say
what to check about a claim.

A run stops after 5 minutes, or the time given with `--timeout`. What was
not read by then is stated, like any other failure. A list of over 100000
objects counts as not read. Characters that are not printable are shown as
escapes such as `\u000a`.

## Limits

- Longhorn is the only backup source. Field names follow Longhorn v1.12,
  API version `longhorn.io/v1beta2`. A claim on another storage system is
  `UNKNOWN`. Use `--longhorn-namespace` when Longhorn is not in
  `longhorn-system`.
- The backups are Longhorn's records in the cluster. A recorded backup may
  be damaged, or gone from a target that has not synced.
- The permissions and the reading of Longhorn's objects were tested on a
  Kubernetes v1.36 cluster with Longhorn's resource definitions and
  hand-made objects, not with a running Longhorn.
- DaemonSets, Jobs, CronJobs and the workloads of operators are found
  through their pods. One that has no pod when the command runs is missing.
- Services, Ingresses and other manifests are not read, nor are the Secrets
  they name.

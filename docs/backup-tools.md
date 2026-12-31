# Backup tools

Refloat reads backups made by **restic**, **borg** (1.2 or later) and
**kopia**. It never makes, changes or prunes a backup. Each repository
is added once, with its tool, its address and its password. After that,
everything works the same whichever tool made it: measured RPO, triage,
confidence scores and the runbook, and drills L1 to L4.

## Adding a repository

In **Settings → Backup repositories**, or in step 2 of the setup
wizard, pick the tool, then give the address and the password. The
password is stored age-encrypted and only ever passed to the tool's
own process.

| Tool | Address | Password |
|---|---|---|
| restic | any repository URI restic accepts: a path, `s3:`, `rest:`, `sftp:`, … | required |
| borg | a path or an `ssh://user@host/./repo` URL | the passphrase; leave it empty for an unencrypted repository |
| kopia | a path or `filesystem:<path>`; `s3:<endpoint>/<bucket>[/<prefix>]`; `b2:<bucket>[/<prefix>]`; `rclone:<remote>:<path>` | required |

Credentials for remote storage, such as `AWS_ACCESS_KEY_ID` and
`AWS_SECRET_ACCESS_KEY` for S3, `B2_KEY_ID` and `B2_KEY` for B2, or
`BORG_RSH` for an ssh key, go in the repository's extra environment
(`env` in `POST /api/v1/repos`). They are stored encrypted too. For a
restic REST server, use `RESTIC_REST_USERNAME` and
`RESTIC_REST_PASSWORD` there rather than `rest:https://user:password@host/`:
the address itself is stored as given. Refloat shows a password in it as
`[REDACTED]`, up to the last `@` of the address, so an `@` in the path
of such an address hides the host too.

Refloat reads a new repository right away and shows the outcome beside
it: the number of snapshots, or the error the tool gave, with
credentials removed. An empty repository is not an error. **Try again**
reads all the repositories once more; otherwise that happens every hour.
To correct an address or a password, remove the repository in Settings
and add it again.

## Local repositories

A repository on the Docker host has to be mounted into the container, and
readable by the user Refloat runs as: uid and gid 65532 in the image.
restic, borg and kopia keep the files they write private to their owner,
so each backup can add files that Refloat may not read. End your backup
job with these two commands, run as root:

```bash
chgrp -R 65532 /srv/backups/app
chmod -R g+rX /srv/backups/app
```

They let group 65532 read the repository. They give it no write access,
and nothing to other users.

A job that does not run as root can use the same commands once its user
is a member of that group, from its next login on:

```bash
sudo groupadd -g 65532 refloat
sudo usermod -aG refloat backup-user
```

A `:ro` mount suits restic and kopia. Leave `:ro` out for borg:
`borg check` opens the repository's config for writing, and stops when the
mount refuses it. The permissions above still keep Refloat from writing.

An L1 drill that may not read a file fails with `repo_unreachable` and
names the file. That is a permission to fix, not damage: do not run the
repair command the tool may suggest in the transcript. The checks of
restic and kopia do not open the files that hold your data, so for a
repository on this machine Refloat opens each of them itself, without
reading it. For remote storage it does not: a data file that the credential
may not read is found there only by a restore.

A file that is absent from the repository, or cut short, is damage: the
drill fails with `integrity_error` and quotes the first line of the tool's
output that names it. A kopia repository whose index files are all gone
looks empty to kopia and passes its own check; the drill reports it as
damage too.

## Read-only, per tool

| Tool | How Refloat keeps it read-only |
|---|---|
| restic | Only read verbs (`snapshots`, `stats`, `check`, `ls`, `dump`, `restore` into scratch), always with `--no-lock`. |
| borg | Only `info`, `list`, `check`, `extract` and `export-tar`, always with `--bypass-lock`, so not even a lock file is written. Borg's cache and the keys of known repositories live under `<data>/borg`. |
| kopia | Each repository is connected with `--readonly`, so kopia itself refuses any write to the storage, and with `--no-persist-credentials`, so the password is never written to disk. Connections live under `<data>/kopia`, with a cache per repository. Kopia itself writes the storage credentials to the connection: Refloat empties the S3 ones, but the key of a B2 repository stays in that file, readable only by the user Refloat runs as. |

For defense in depth, give Refloat a credential the storage itself
treats as read-only or append-only.

## What each drill runs

| Level | restic | borg | kopia |
|---|---|---|---|
| L1 | `restic check`, then every pack of a local repository is opened | `borg check` | every file of a local repository is opened, then `kopia snapshot verify` and `kopia content verify` |
| L2 | `restic restore --verify` of a sample | `borg extract` of a sample (borg checks every chunk against its id) | `kopia restore` of a sample (kopia checks every object against its hash) |
| L3 / L4 | `restic dump` | `borg extract --stdout`, or `borg export-tar` for a directory | `kopia restore` into scratch, streamed from there, or `kopia restore --mode=tar` for a directory |

### What L1 reads

| | restic | borg | kopia |
|---|---|---|---|
| Index, snapshots and folder listings | read and verified | read and verified | read and verified |
| Files that hold your data: present and complete | yes, by size | yes | yes, by size |
| Files that hold your data: readable by Refloat | local repositories | yes | local repositories |
| Contents of your files | **not read** | read, against the stored checksums | **not read** |

So a restic or kopia L1 passes when bytes inside a data file have changed
and its size has not. L2 reads the contents of the files it samples. To
read everything, run the tool yourself now and then: `restic check --read-data`
or `kopia snapshot verify --verify-files-percent=100`. Both read, and for
remote storage download, the whole repository or every file of every
snapshot: about 3 hours for 1 TB at 100 MB/s. In parts,
`restic check --read-data-subset=1/7` reads a seventh, another one each day
with `2/7` and so on, and `--verify-files-percent=5` a random 5% of the
files.

### Caches

restic, borg and kopia keep a copy of what they read, and would answer from
it when the repository itself is damaged or gone. So a drill does not use the
caches that Refloat keeps for listing snapshots, under `<data>/restic-cache`,
`<data>/borg` and `<data>/kopia`. Each run starts with an empty one, which
its steps share, in `<data>/drill-scratch/<run>/tools`. What a drill checks
or restores was therefore read from the repository during that drill.

- **Size.** The cache holds the index and the folder listings, not the
  contents of your files: about 2 MB for 20,000 files of 280 MB in all. It
  grows with the number of files and has no limit of its own, and it does not
  count in the drill's `max_scratch_mb`. While kopia reads a single file, such
  as a database dump, a full copy of that file lies there too. The transcript
  step `cache` and the metric `tool_cache_bytes` give the size at the end of
  the run.
- **Remote storage.** Every drill from L1 up downloads the index and the
  listings it needs: 1.9 MB with restic and 1.3 MB with kopia in the example
  above, where a filled cache left about 30 kB to download for an L2.
- **Removal.** The folder goes when the run ends. If Refloat stopped during
  the run, the next start removes it.

## Finding the binaries

Refloat looks for each tool in its setting (`collector.restic`,
`backup.borg` or `backup.kopia`, as `{"path": "…"}`). Then it tries the
`REFLOAT_RESTIC_BIN`, `REFLOAT_BORG_BIN` or `REFLOAT_KOPIA_BIN`
variable, then `.tools/<tool>`, then `PATH`.

The container image ships all three, pinned by version and checksum,
with the variables already set:

| Tool | Version | Path in the image |
|---|---|---|
| restic | 0.19.1 | `/usr/local/bin/restic` |
| borg | 1.4.5 | `/usr/local/lib/borg/borg.exe` |
| kopia | 0.23.1 | `/usr/local/bin/kopia` |

Borg is its project's self-contained Linux build, which needs glibc, so
the image's base is distroless `base` rather than `static`. Refloat
itself stays a static binary.

When running Refloat as a binary instead, `make tools` downloads the
same three releases into `.tools/`.

To use another version, put it on the host or mount it into the
container, and point the setting or the variable at it. Borg 1.2 and
later work.

## What differs between the tools

- **Snapshot paths.** Borg records no list of what an archive holds, so
  Refloat reads the backed-up paths off the archive's recorded command
  line. A relative path given to `borg create` stays relative and
  matches no service; give borg absolute paths.
- **Snapshot times.** Borg prints archive times without a time zone, in
  the local time of the process that reads them. Refloat runs borg
  itself, so the times are read in Refloat's own zone.
- **Snapshot IDs.** A kopia snapshot is named by its manifest ID, which
  `kopia snapshot list --manifest-id` shows and `kopia restore` takes.
  The `k...` ID of its contents is not used, since every snapshot with
  the same contents has the same one. A borg archive is named by its
  archive name.
- **Unfinished backups.** kopia saves a partial snapshot when a backup is
  interrupted, reaches `--upload-limit-mb`, or has run for 45 minutes. borg
  saves a `.checkpoint` archive every 30 minutes, and an interrupted backup
  leaves it behind. Both lack files, so they count neither for RPO nor for
  drills. The repository list tells how many are newer than the last full
  snapshot. restic saves nothing of an interrupted backup.
- **Unreadable files.** A backup that could not read some files is saved as
  a full snapshot by all three tools, and counts as one. Watch the exit
  code of the backup job: 3 for restic, 1 for borg and kopia.
- **Owners.** An L4 drill restores the numeric owner and the mode each
  file had, from all three tools and whichever user Refloat runs as.
- **File times.** kopia's tar holds whole seconds, so an L4 drill from
  kopia restores file times without their fraction.
- **Tags.** kopia's `tag:` labels count as tags for the mapping
  heuristics, like restic's. Borg has no tags.

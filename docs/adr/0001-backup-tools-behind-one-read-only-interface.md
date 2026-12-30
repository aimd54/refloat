# ADR-0001: Backup tools behind one read-only interface

- Status: accepted
- Date: 2026-11-17
- Deciders: aimd54

## Context

Refloat measures RPO from backup repositories and proves them with
drills. Through v0.1 it read restic alone, and `internal/restic` was
called directly by the collector and every drill level. borg and kopia
are the other two tools the audience uses most.

What Refloat needs from any of them is small, and all of it is a read:

- the collector lists a repository's snapshots and its size;
- the drills check a repository (L1), list a snapshot, read a file's
  first bytes or stream a file or directory out of it (L3, L4), and
  restore a sample into a scratch directory (L2).

Each tool can keep these reads from writing to a repository:

- restic with `--no-lock`;
- borg with `--bypass-lock`, which writes not even a lock file;
- kopia by connecting with `--readonly`, so kopia itself refuses any
  write to the storage, and `--no-persist-credentials`, so the password
  never reaches disk.

Of the three, only kopia is a Go library, and importing it would bring
kopia's dependency tree into Refloat's static binary. restic publishes
no library API, and borg is Python.

## Decision

`internal/backup` defines the reads above as one interface, `Tool`,
with `Lister` as the collector's part of it. It has no operation that
creates, changes or prunes a backup.

- Each tool implements `Tool` in its own package (`internal/restic`,
  `internal/borg`, `internal/kopia`) by running the tool's own binary,
  with its read-only flags on every call and the password in the
  process environment.
- `internal/backup/tools` opens the right `Tool` for a repository's
  kind. The collector and the drills share it, so neither names a tool.
- A binary is found in its setting, then its `REFLOAT_*_BIN` variable,
  then `.tools/`, then `PATH`.
- `internal/backup/tooltest` is one contract test every implementation
  runs against a real repository it made itself: two snapshots and
  their paths, a listing, a file and a directory dumped, a sample
  restored, a wrong password refused.

## Alternatives

- **restic only.** Keeps the code simplest and leaves out the users of
  the other two tools.
- **A collector and drill path per tool.** Every drill level would
  branch on the kind, and the read-only guarantee would be argued three
  times instead of once.
- **Go libraries where they exist.** Only kopia has one. It would
  enlarge the binary and tie Refloat to kopia's internals, while restic
  and borg would still be driven as processes.

## Consequences

- A new tool is one package implementing `Tool` and passing the
  contract test, plus its kind in the opener and the database.
- What the interface cannot express stays out of Refloat, which is the
  point: a tool feature that writes has no entry point.
- The tools differ in ways the interface hides only partly. borg keeps
  no list of an archive's paths, so they are read off its recorded
  command line, and an archive made from a relative path matches no
  service. borg prints times without a zone, so they are read in
  Refloat's own. `docs/backup-tools.md` lists these differences.
- Each tool's binary must be present where Refloat runs, which is what
  [ADR-0002](0002-runtime-image-on-distroless-base.md) settles for the
  image.
- Revisit if a tool's CLI stops offering a read-only mode, or if a
  stable library API appears for all three.

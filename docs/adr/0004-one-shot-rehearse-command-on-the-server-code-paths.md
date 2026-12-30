# ADR-0004: A one-shot rehearse command on the server's code paths

- Status: accepted
- Date: 2026-12-05
- Deciders: aimd54

## Context

Through v0.1, Refloat ran only as a resident service. Before a first
drill an operator deploys the server, gives it a GET-only Docker socket
proxy, signs in, registers repositories and confirms the mappings that
the name heuristics propose. That suits continuous drills and is
heavy for an operator who only wants to know whether these backups
would bring this app back on a new box.

That question needs the same work the server already does: observe the
compose project, list the snapshots of its repositories, decide which
snapshot path covers each mount, rebuild the stack in an L4 sandbox and
write the recovery closure report. The collectors, the mapping rules
and the drill engine all read and write the SQLite store and keep
secrets age-encrypted in it.

## Decision

`refloat rehearse --project NAME` runs one rehearsal and exits. It is a
subcommand of the same binary; with no arguments, or with server flags
such as `-demo`, the binary runs the server.

- Each run opens a throwaway workspace in a temporary directory: a
  SQLite store, an age key, the tools' caches, drill scratch and the
  evidence bundle. The stages call the server's own code on it: the
  docker collector, the repository collector, `drill.CoveringSubject`
  and the drill engine through `Engine.RunSync`. The workspace is
  deleted at the end; `--keep` keeps the store and the evidence with
  every credential removed.
- Mappings are confirmed automatically, by the rule L4 applies when it
  plans restores, plus one per `--path`. The name heuristics are not
  used, since their guesses wait for a human and no human triages a
  one-shot run.
- `--drill-host` sets the default runner's host (the `drill.runner`
  setting a drill on the local runner reads), so the sandbox can be
  built on the new box while the backup tool runs where the command
  was typed.
- The result is a text report, or one JSON object with `--json`. Exit
  status is 0 when the rehearsal passed, 1 when it failed and 2 when
  nothing could be rehearsed.

## Alternatives

- **A client of the running server's API.** It keeps the server, the
  proxy and the account as prerequisites, which is what the command
  exists to remove.
- **A separate binary with its own pipeline.** A second implementation
  of observation, mapping and L4 would drift from the server's, and a
  rehearsal would stop proving what a scheduled drill proves.
- **An engine mode without the store.** The collectors, mapping and
  drill engine would each need a second path for in-memory state. A
  store in a temporary directory runs the existing paths unchanged.

## Consequences

- A rehearsal and a scheduled L4 drill share one code path, so a fix or
  a limit in one applies to the other.
- Credentials sit on disk for the length of the run, encrypted with an
  age key kept in the same workspace, so the workspace is as sensitive
  as the credentials. `--keep` strips them, but a password written
  into a `--repo` URI stays in the kept store.
- The command often runs as root. Backup tool binaries found in a
  `.tools` directory run only when they and their directory belong to
  root or the current user and are not world-writable.
- Automatic mapping matches paths exactly as Docker reports them, so a
  backup taken inside a container under another path counts as not
  backed up, and a dump directory no container mounts needs `--path`.
- A run takes one repository kind. A project backed up by two tools
  needs two runs.
- Revisit if the store stops being cheap to create per run, or if a
  rehearsal needs a capability the server's code paths cannot offer.

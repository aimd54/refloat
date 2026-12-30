# ADR-0003: Trust auth for postgres inside the L4 sandbox

- Status: accepted
- Date: 2026-12-04
- Deciders: aimd54

## Context

An L4 drill rebuilds a whole stack from its backups in a sandbox and
replaces every secret the collector redacted with the constant
`rf-drill-placeholder`, since no backup holds the real ones. The
restored database does not follow:

- a restored PGDATA keeps each role's production password hash;
- a `pg_dumpall` dump runs `ALTER ROLE ... PASSWORD` with that hash.

When the official postgres image creates a cluster, its entrypoint
writes `host all all all scram-sha-256` into `pg_hba.conf` (`md5`
before PostgreSQL 14), and a restored PGDATA brings production's own
rules. An app that connects over TCP with the placeholder is refused,
so L4 reported `start_failure` on a good backup of any stack whose app
logs in over the network. The drill's own
checks were unaffected: they use `psql` over the Unix socket, which an
image-created cluster trusts.

The sandbox network is `internal: true` with no published port, but
the drill host holds the network's gateway address and can reach the
containers through it.

This record was written on 2026-12-06, after the change was made.

## Decision

L4 starts each postgres server of a rebuilt stack on its own
`pg_hba.conf`, passed as `-c hba_file=/rf-drill/pg_hba.conf` and copied
into the container before it first starts. The file holds, in order:

- `local all all trust`;
- one `reject` line per gateway address of the drill network;
- `host all all samenet trust`.

Any other source matches no line and is refused. A drill network with
no gateway address fails the drill instead of starting a server the
host could log in to.

- Only servers started the official image's way are relaxed. Where the
  collector recorded no entrypoint or command, the image defaults
  decide. Sidecars and exporters built on a postgres image keep their
  own auth.
- The file lives outside PGDATA, so the restored data directory stays
  exactly as backed up.
- Each relaxation is recorded as an `auth` transcript step and in the
  `db_auth_relaxed` metric. The recovery closure report turns it into a
  `db-auth-not-verified` note: an L4 pass does not prove that the apps'
  saved database passwords still match.

## Alternatives

- **Keep the image's auth.** Every stack with a TCP login fails L4 on a
  good backup, which makes the verdict wrong in the common case.
- **Reset each role's password to the placeholder after the restore.**
  It needs to know which role each app uses, runs SQL against the
  restored database, and changes the data L4 is meant to prove.
- **Write the relaxed `pg_hba.conf` into PGDATA.** It modifies the
  restored data directory, and on a dump restore a file placed in the
  empty data directory stops `initdb` from creating the cluster.
- **Trust every TCP source.** The drill host could then log in through
  the gateway with any password.

## Consequences

- Stacks whose apps log in over TCP pass L4 when their backups are
  good, including restores from `pg_dumpall`.
- L4 no longer tests database credentials. The closure report says so
  on every run that relaxed auth, and keeping those passwords is left
  to the operator's password manager.
- The sandbox's isolation carries the protection of the restored data:
  the internal network, no published port and the gateway `reject`
  lines. `docs/security-two-plane.md` describes this trust boundary,
  and a change to the sandbox network must keep the host refused.
  `TestDrillHBARejectsHost` checks it by connecting from the host
  network with a wrong password.
- Revisit if L4 gains a way to restore the real database credentials,
  or if the sandbox network changes shape (published ports, a network
  without a gateway).

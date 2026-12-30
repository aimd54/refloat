# ADR-0006: A second password for MariaDB and MySQL inside the L4 sandbox

- Status: accepted
- Date: 2026-12-29
- Deciders: aimd54

## Context

An L4 drill replaces every secret the collector redacted with the
constant `rf-drill-placeholder`. A restored database still holds
production's password hashes, so an app that sends the placeholder is
refused although the backup is good.
[ADR-0003](0003-trust-auth-for-postgres-inside-the-l4-sandbox.md)
solves this for postgres with a drill-only `pg_hba.conf`. L4 has no
equivalent for MariaDB and MySQL: it starts them with their own auth and
never applies a dump to them.

These servers keep their authentication rules in account tables inside
the data directory, so the question is whether the drill may edit those
tables in its own disposable copy.

Measured on 2026-12-29 with the unmodified official images, servers
MariaDB 11.8.10 and 10.11.20, MySQL 8.4.13 and 8.0.46:

- On a restored directory the placeholder is refused. Production
  passwords work, from the drill host too, through the gateway address.
- On a fresh directory whose password is the placeholder, the host can
  log in as root with that public value.
- `--skip-grant-tables` closes TCP on MySQL. On MariaDB it lets the host
  in under any name.
- SQL passed with `--init-file` can add a password to all accounts and
  keep the existing one. A failing statement ends the file early, the
  server starts anyway, and MariaDB may log nothing.
- The TCP port opens before the init-file has finished, but no login is
  answered until then. The temporary server that initialises a fresh
  directory accepts no TCP.

## Decision

L4 may edit the account tables of the MariaDB or MySQL copy it restored.
It does so only through an SQL file outside the data directory, copied
in before the first start and passed as `--init-file`. On fresh and
restored directories alike, the file, in this order:

1. locks out the drill host: it locks accounts defined for a gateway
   address and creates a locked anonymous account for each one. The
   server matches the host part first, so that account wins over
   `'app'@'%'`. MariaDB ranks an account limited by a netmask, such as
   `'app'@'192.0.2.0/255.255.255.0'`, level with a plain address, so
   there those are locked too. On MariaDB, `FLUSH PRIVILEGES` follows the first
   lock, which is a table update with no effect until then;
2. adds the placeholder as a second password to accounts that have one,
   and keeps production's, which a restored config file may hold;
3. creates `rf_drill`, a local administrative account with a password
   that is random in every drill. The server is
   ready when process 1 is the database server and `rf_drill` can log in
   over the socket, which shows that the whole file ran.

- Only servers started the official image's way are changed, as for
  postgres. A drill network with no gateway address fails the drill.
- Server flags stop password policy plugins from refusing the
  placeholder, and `MARIADB_AUTO_UPGRADE=0` is set because the init-file
  makes the MariaDB image's upgrade step exit 1.
- A dump is applied only to a fresh directory, by the image's own client
  as `rf_drill`, with `--binary-mode` so that it cannot run client
  commands such as `\!`. An error, or a dump header without the closing
  `-- Dump completed` line, fails the restore. The evidence keeps the
  error's number and line, not its text, which quotes the data.
- The drill's client reads one option file, its own. A restored one can
  tell clients to go on after an error.
- A dump goes to a server of the engine that wrote it, if the stack has
  one. When several servers could take it, the drill fails.
- After a dump, `rf_drill` drops itself, the drill checks that it is
  refused, and the server restarts before any dependent starts. The file
  then covers the accounts the dump brought. If `rf_drill` does not
  return, the drill fails.
- Each change is recorded as in ADR-0003: an `auth` transcript step, the
  `db_auth_relaxed` metric and the `db-auth-not-verified` note.

ADR-0003 stays in force: it governs postgres only. It rejected resetting
role passwords because that needs to know each app's role, runs SQL on
the restored database and changes the data under test. Here all accounts
are covered without naming them. The other two reasons still hold, and
are accepted because no usable route outside the data directory was
found and the edit leaves application tables alone.

## Alternatives

- **Keep the image's auth.** A good backup fails L4 whenever the app
  logs in with a redacted password.
- **`--skip-grant-tables`.** Unusable for apps on MySQL, and open to the
  host on MariaDB.
- **Replace the passwords.** Breaks apps whose restored configuration
  holds the real one.
- **Change accounts by name.** Needs the list of users, and one missing
  user silently skips the rest of the file.
- **Append the SQL to the dump.** MySQL refuses it with error 1227.

## Consequences

- Stacks on MariaDB and MySQL can pass L4 from a data directory or a
  dump. A pass does not show that any password saved by the user is
  right: the server accepts two, and L4 does not record which one an app
  used.
- The copy differs from the backup by the extra passwords, the lockout
  and `rf_drill`. It is deleted with the drill, and neither production
  nor the backup is written to.
- As in ADR-0003, isolation protects the restored data: an internal
  network, no published port, and the lockout. On restored directories
  the host was refused on every account with either password, also when
  the file failed after step 1. Without the lockout it got in.
  Containers of the stack can log in with the public placeholder. Root
  on the drill host is not contained.
- A file that fails before or during step 1 leaves the host able to log in
  with production's passwords on a restored directory, and with the
  placeholder on a fresh MariaDB one. MySQL aborts on the error while it
  initialises a fresh directory, so no server starts. In every case
  `rf_drill` is missing: no dependent starts, and the drill fails and
  removes the server after at most three minutes.
- Importing a dump of all databases can lift the lockout until the
  restart: the host then got in with a production password. No dependent
  runs in that interval.
- The order and the drop are both needed. With step 2 first, a second
  run that failed after such a dump let the host in as root with the
  placeholder. Without the drop, `rf_drill` could still log in after a
  failed second run, and MySQL accounts created by the dump's own
  `CREATE USER` statements never got the placeholder.
- Some good backups still fail: accounts limited to production's subnet,
  MariaDB accounts limited by a netmask,
  apps that send the placeholder to an account with an empty password,
  MySQL apps that use an existing secondary password, which the edit
  replaces, and, after a dump of all databases, health tests that call
  MariaDB's `healthcheck.sh`.
- L4 does not rehearse MariaDB's automatic upgrade.
- Docker tests connect from the host on fresh and restored directories
  and after a dump, on all four versions, and make the file fail at each
  point of step 1.
- Not measured: IPv6 gateways, older servers, Percona, and the
  Bitnami and LinuxServer images.
- Revisit if these engines gain an authentication override outside the
  data directory, or if the sandbox network changes shape.

# ADR-0008: Placeholder files for secrets that containers read from a file

- Status: accepted
- Date: 2026-12-31
- Deciders: aimd54

## Context

The official database images, and many apps, read a password from a file
named by a variable: `POSTGRES_PASSWORD_FILE=/run/secrets/db_password`
with a Compose secret. An L4 drill could not run such a stack, whatever
its backups held:

- the collector redacts the value of every variable whose name looks like
  a secret's. Here the value is a path, so the drill gave the server
  `rf-drill-placeholder` as the path of the file;
- the secret is a mount of a single file, and L4 restores folders only.

A stack with the plain `POSTGRES_PASSWORD` can be drilled: the drill sets
the placeholder, the database accepts it
([ADR-0003](0003-trust-auth-for-postgres-inside-the-l4-sandbox.md),
[ADR-0006](0006-second-password-for-mariadb-and-mysql-inside-the-l4-sandbox.md)),
and the closure report lists the variable.

The path is needed to do the same with a file. Recording it loosens the
rule that such a value never reaches the database, and a person can paste
the secret itself into a `*_FILE` variable.

## Decision

**The collector keeps the value of a variable only if all of this holds.**
Any doubt means `[REDACTED]`, as before.

- The name ends in `_FILE`.
- The value is a clean absolute path made of ASCII letters, digits, `.`,
  `_` and `-`. This refuses addresses, `user:password` pairs, spaces and
  most base64 text.
- The value is the destination of a volume or bind mount of the
  container, or lies inside one or inside `/run/secrets`. The engine does
  not list every secret as a mount, hence the last case. A mount of `/`
  does not count.
- Unless it is a mount itself, no part of the path below that folder holds
  an unbroken run of 20 or more letters and digits, as generated keys and
  tokens do. Dots, dashes and underscores end a run, so each piece of a
  token that has them is looked at.

**L4 puts a file at that path when the container is created.**

- If a confirmed mapping covers the file and the snapshot holds it, L4
  uses that content, whether the file is mounted alone or with its folder.
  The content joins the values removed from the evidence, with its lines
  and its JSON, URL and base64 forms.
- A folder's backup holds the file only when the container finds a regular
  file with content there. Docker itself leaves an empty file where a file
  is mounted inside a folder, and a link may lead to a path that no backup
  has. L4 looks through a container with the same image and mounts that
  never starts, so a link leads where it does for the app.
- A file with a mount of its own takes nothing from the folder it is
  mounted over. If another container would then read a different file in
  that folder, the drill fails and says so.
- Otherwise the file holds `rf-drill-placeholder`, the value the plain
  variable would get. It goes into the container or, inside a restored
  folder, into the drill's copy of that folder.
- Containers that mount the same host file get the same content, also one
  that has no variable for it.
- The file is readable by every user, as a Compose secret is.
- A secret file is not data: a drill that finds nothing else to restore
  fails with `snapshot_missing`.

The transcript has a `secret-file` step for each file that says whether it
was restored or is a placeholder. The closure report lists each file that
no backup holds as `secret-required`.

Variables such as `POSTGRES_USER_FILE` get no placeholder: an invented
user or database name would not match the restored data.

## Alternatives

- **Replace `X_FILE` with `X` in the sandbox.** It needs no path, but only
  works where the image supports both forms, and starts the app another
  way than production does.
- **Guess the path from the mounts.** With two secrets mounted, nothing
  tells which one a variable means.
- **Keep every absolute path.** One base64 text in 64 starts with `/`.
- **Always use the placeholder.** The drill would then not test a backup
  that does hold the file, and an app that keeps the same password in a
  restored configuration could disagree with the database.

## Consequences

- Stacks that use Compose secrets can pass L4. A pass does not show that
  the secret saved by the user is right, as for variables.
- The paths of secret files appear wherever observed variables do: the
  API, the observations, the generated Compose file and the runbook. The
  mounts already showed most of them.
- Some secrets pasted after the path of a mount cannot be told from a
  file name and are recorded: a short value (`/run/secrets/hunter2`), a
  passphrase of plain words (`correct-horse-battery-staple`) and a UUID,
  whose pieces are short. This is accepted: it takes a secret written as a
  path below a mount, where the container would find no file.
- A secret of fewer than 4 characters is not removed from the evidence:
  removing it would garble ordinary text.
- Rows recorded before the change keep the redacted value and behave as
  before until the next collection. That collection changes the graph, so
  a printed runbook of such a service is reported as stale once.
- An app that would create a missing key file finds the placeholder
  instead, and may refuse it when it expects a key of a given form.
- When the backup holds the secret file of an app but not that of its
  database, a server without a restored data directory knows the
  placeholder only. MariaDB and MySQL then refuse the app.
- Revisit if L4 can take real secrets from the user for one run.

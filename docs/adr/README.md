# Architecture decision records

A decision that shapes the architecture, is costly to reverse, or
departs from an upstream default is recorded here. Each record follows
[template.md](template.md): Status, Date, Deciders; Context; Decision;
Alternatives; Consequences. A record is fixed once merged and changes
only through a new record superseding it.

Decisions taken before these records existed are in the design
documents under [`docs/design/`](../design/), notably the deviations
from the v0.1 design in
[deviations-v0.1.md](../design/deviations-v0.1.md).

| Record | Title | Status |
|---|---|---|
| [0001](0001-backup-tools-behind-one-read-only-interface.md) | Backup tools behind one read-only interface | accepted |
| [0002](0002-runtime-image-on-distroless-base.md) | The runtime image on distroless `base` | accepted |
| [0003](0003-trust-auth-for-postgres-inside-the-l4-sandbox.md) | Trust auth for postgres inside the L4 sandbox | accepted |
| [0004](0004-one-shot-rehearse-command-on-the-server-code-paths.md) | A one-shot rehearse command on the server's code paths | accepted |
| [0005](0005-agpl-for-refloat-apache-for-probes.md) | AGPL-3.0-only for Refloat, Apache-2.0 for probe specs | accepted |
| [0006](0006-second-password-for-mariadb-and-mysql-inside-the-l4-sandbox.md) | A second password for MariaDB and MySQL inside the L4 sandbox | accepted |
| [0007](0007-read-only-recovery-report-for-kubernetes-longhorn-first.md) | A read-only recovery report for Kubernetes, on Longhorn first | accepted |
| [0008](0008-placeholder-files-for-secrets-that-containers-read-from-a-file.md) | Placeholder files for secrets that containers read from a file | accepted |

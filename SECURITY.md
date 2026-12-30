# Security policy

Refloat's security claims are the product. If you can break one, we
want to know before anyone else does.

## Reporting a vulnerability

Use **GitHub private vulnerability reporting**: go to the repository's
**Security** tab → **Report a vulnerability**. Reports go directly and
privately to the maintainers; you'll get an acknowledgment within a few
days.

Please do not open public issues for suspected vulnerabilities.

## Scope: what counts

Anything that violates the documented invariants, especially:

- writes reaching Docker through the **observation plane** (it must be
  read-only end to end)
- secret material (env values, repository passwords, drill-recovered
  credentials) appearing in the database, evidence transcripts, logs,
  or API responses
- a drill sandbox escaping its rails: touching objects without the
  `rf-drill-` prefix + label, gaining egress, publishing ports, or
  referencing production volumes
- auth bypass on the API or session handling flaws
- a drill database started on Refloat's trust `pg_hba.conf` being
  reachable from outside its drill network, the drill host included

The threat model with verification steps: [docs/security-two-plane.md](docs/security-two-plane.md).

## Supported versions

Pre-1.0: only the latest release receives fixes.

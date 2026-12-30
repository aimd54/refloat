# Contributing

Thanks for considering it. Refloat is young; the highest-value
contributions right now are **probe specs** and **bug reports with
evidence bundles**.

## What is accepted

- Issues, about any part.
- Pull requests that stay inside `probes/`, under Apache-2.0. The
  sign-off is enough.
- Changes to the rest are not accepted for now. It is under the AGPL and
  is offered under commercial licences too, which takes the right to
  license all of it. Open an issue that describes the change instead.

[LICENSING.md](LICENSING.md) says what is under which licence.

## Ground rules

- **DCO**: sign off your commits (`git commit -s`). By signing off you
  certify the [Developer Certificate of Origin](https://developercertificate.org/).
- **Licence headers**: a source file starts with the copyright and SPDX
  lines its neighbours carry: Apache-2.0 in `probes/`, AGPL-3.0-only
  elsewhere. A test checks this. See [LICENSING.md](LICENSING.md).
- **No personal data**: fixtures, tests, and docs use generic demo
  names only (`demo-*`, `app`, `lab-host`). Review will reject
  real hostnames, IPs, or paths.
- **Safety invariants are non-negotiable**: anything touching the
  drill runner keeps the `rf-drill-` prefix + label filtering,
  internal-only networks, digest-pinned images, and budget
  enforcement, with tests proving it.

## Probe specs

The most welcome contribution. Guide: [docs/probes.md](docs/probes.md).
Verify your spec against the upstream image and note the version in
the PR. Specs are under [Apache-2.0](probes/LICENSE), not the AGPL, and
need only the DCO sign-off.

## Development

```bash
mise install      # Go, Node, golangci-lint and gitleaks, pinned in mise.toml
make tools        # pinned restic, borg, kopia → .tools/ (no system install)
make test         # includes Docker integration tests if a daemon is reachable
                  # (about 35 minutes)
make web          # rebuild the embedded UI after touching web/src
```

- `web/dist` is committed; CI fails if it's stale relative to `web/src`.
- After adding or removing a Go module, or bumping restic, borg or
  kopia, run `make notices` to refresh the licence texts in
  `third_party/`; a test fails when they are stale. `make web` refreshes
  those of the web interface.
- Run `gofmt`, `go vet`, and `golangci-lint run` before pushing: CI
  enforces all three plus `-race`.
- The publication gate, `ci/public-gate`, checks sign-offs, dates and
  secrets in every commit, and compares them with a private list of words.
  Maintainers run `make hooks` once in a clone to have it checked before
  each push. A pull request from a fork cannot read the list, so its
  *Publication gate* check always fails: a maintainer pushes the commits
  to a branch here, where it runs in full.
- Integration tests create only `rf-drill-*`/`rf-test-*` prefixed
  Docker objects and must clean up after themselves; suites assert
  zero leftovers.

## Decisions

A change that shapes the architecture, is costly to reverse, or departs
from an upstream default comes with a record in [docs/adr/](docs/adr/)
and a line in its index. A merged record is not edited: a new record
supersedes it.

## Commits

Conventional Commits, scoped by area where one applies
(`feat(web): ...`, `fix(drill): ...`, `docs(adr): ...`), present tense.
Linear history: rebase, never merge. One logical change per PR.

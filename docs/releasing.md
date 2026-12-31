# Releasing

What to check before a version is tagged. The checks run from a clean
checkout of `main`.

## Content

- [ ] No personal data, real hostnames or private addresses:
      `git grep -nE '\b(10\.[0-9]+|192\.168|172\.(1[6-9]|2[0-9]|3[01]))\.[0-9]+\.[0-9]+\b' -- docs README.md examples web/src deploy`
      prints nothing. Examples use the RFC 5737 range `192.0.2.0/24`.
- [ ] No private notes are tracked: `git ls-files '*.private.*'` prints
      nothing.
- [ ] The *CI gate*, *Publication gate* and *Analyze* checks passed on the
      commit to tag. `.gitleaks.toml` allows the invented passwords of the
      trial apps.
- [ ] Every source file names its licence, and the third-party texts are
      complete: `go test -run 'TestSourceFiles|TestLicenseTexts' .`

## Build and tests

- [ ] `go vet ./...`, `golangci-lint run` and
      `go test -race -timeout 90m ./...` pass,
      with Docker reachable and the backup tools in place (`make tools`).
- [ ] `make web` leaves `web/dist` unchanged.
- [ ] `govulncheck ./...` and `npm audit` report nothing that applies.
- [ ] restic, borg and kopia have the same version in `tools/get-*.sh` and
      in the Dockerfile.
- [ ] The socket proxy has the same tag and digest everywhere:
      `git grep -ohE 'linuxserver/socket-proxy:[^ ]+@[^ ]+' -- deploy docs web/src | sort -u`
      prints one line. Dependabot updates `deploy/compose.yaml` only.

## Release

- [ ] The version in the README and in [demo mode](demo-mode.md) is the
      one being tagged.
- [ ] After the tag, the release workflow has pushed the image, and its
      signature verifies:
      `cosign verify ghcr.io/aimd54/refloat:<version> --certificate-identity-regexp '^https://github\.com/aimd54/refloat/\.github/workflows/release\.yml@refs/tags/v' --certificate-oidc-issuer https://token.actions.githubusercontent.com`
- [ ] The quickstart works on a machine without a GitHub login.
- [ ] The release page is published from the tag, with notes that say what
      changed and what to do before an upgrade.

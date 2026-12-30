# ADR-0002: The runtime image on distroless `base`

- Status: accepted
- Date: 2026-11-17
- Deciders: aimd54

## Context

The container image is how most users run Refloat, and
[ADR-0001](0001-backup-tools-behind-one-read-only-interface.md) makes
it drive restic, borg and kopia as processes, so the image has to carry
all three for every kind of repository to work without configuration.

Through v0.1 the runtime base was distroless `static`: no shell, no
package manager, no C library. That held because Refloat is built with
`CGO_ENABLED=0` and restic and kopia ship as static Go binaries.

borg does not. Its project publishes self-contained Linux builds made by
its release workflow, which bundle borg's Python runtime with it. For
1.4.5 they are `borg-linux-glibc235-{x86_64,arm64}-gh.tgz`, and their
shared libraries require symbol versions up to `GLIBC_2.35`. The
single-directory variant starts directly; the single-file variant
unpacks itself into `/tmp` on every start. borg's launcher also loads
zlib from the system library path before looking inside its own bundle,
and distroless has no zlib, so without one on the system path borg
fails at start with `libz.so.1: cannot open shared object file`.

distroless `base-debian12` adds glibc and OpenSSL to `static`, and
nothing more: still no shell and no package manager. On 2026-11-17 it
carries `libc6` 2.36-9+deb12u14.

## Decision

The runtime image is built on `gcr.io/distroless/base-debian12:nonroot`,
pinned by digest, and carries:

- Refloat, still a static binary;
- restic 0.19.1 and kopia 0.23.1, the projects' release binaries;
- borg 1.4.5, the single-directory glibc 2.35 build, under
  `/usr/local/lib/borg`, with the bundle's own `libz.so.1` copied onto
  the system library path for the target architecture.

Every download is pinned by version and SHA-256, in the Dockerfile and
in the matching `tools/get-*.sh` script, which are bumped together. The
image sets `REFLOAT_RESTIC_BIN`, `REFLOAT_BORG_BIN` and
`REFLOAT_KOPIA_BIN`.

## Alternatives

- **Stay on `static` and leave borg out.** The smallest image, but borg
  users would have to run Refloat as a plain binary on a host with borg
  installed: borg's build cannot run without a C library.
- **An Alpine or Debian slim base with borg from packages.** A shell and
  a package manager in the image, and borg's version tied to the
  distribution's.
- **A second image with borg.** Two images to build, sign, document and
  keep in step, for one tool.
- **borg's single-file build.** One file instead of a directory, but it
  unpacks into `/tmp` on every start, which is slower and needs a
  writable `/tmp`.

## Consequences

Measured on 2026-11-17 for `linux/amd64`, with the Dockerfile's own
build (`CGO_ENABLED=0 go build -trimpath -ldflags "-s -w"`, BuildKit on
Docker Engine 29.9.3), before and after this change alone.
Sizes are unpacked layer sizes:

| Layer | `static`, restic only | `base`, three tools |
|---|---:|---:|
| Base image | 2.08 MB | 20.84 MB |
| refloat | 19.64 MB | 19.93 MB |
| restic | 30.94 MB | 30.94 MB |
| kopia | | 52.48 MB |
| borg, with `libz.so.1` | | 67.09 MB |
| **Total** | **52.67 MB** | **191.29 MB** |

The image grows by 138.62 MB: borg 48.4% of it, kopia 37.9%, glibc and
OpenSSL 13.5%, and the larger refloat binary 0.2%. Compressed with gzip,
`docker save` gives 19.6 MB before and 75.3 MB after.

- Every kind of repository works in the image with no configuration.
- The image still has no shell and no package manager, and still runs
  as the non-root user.
- glibc and OpenSSL are now in the image, so their security updates
  reach it only when the pinned base digest is bumped.
- A borg version bump means a new build name and two new checksums, in
  the Dockerfile and in `tools/get-borg.sh`. If borg's builds move to a
  newer glibc than the base carries, the base moves with them.
- The arm64 image follows the same steps with borg's arm64 build and the
  `aarch64-linux-gnu` library path.
- Revisit if borg publishes a static build, or if the image's size
  becomes the reason people do not run it.

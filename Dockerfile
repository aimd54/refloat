# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only

# Multi-arch build: the web UI is pre-built and committed (web/dist),
# so the image build needs only Go plus the pinned restic, borg and
# kopia releases.
# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src

# Pinned restic for the target architecture (same version + checksums
# as tools/get-restic.sh: bump them together).
ARG RESTIC_VERSION=0.19.1
RUN apk add --no-cache curl \
 && case "$TARGETARCH" in \
      amd64) SUM=f415415624dcc452f2a02b8c33641791a8c6d6d3b65bbb3543fcf9a25151585c ;; \
      arm64) SUM=a5f64aaab53d51e311fa3829124c5b703f2d14cf187d8640b6be3b2b49376465 ;; \
      *) echo "unsupported arch $TARGETARCH" >&2; exit 1 ;; \
    esac \
 && curl -sSL -o /tmp/restic.bz2 "https://github.com/restic/restic/releases/download/v${RESTIC_VERSION}/restic_${RESTIC_VERSION}_linux_${TARGETARCH}.bz2" \
 && echo "$SUM  /tmp/restic.bz2" | sha256sum -c - \
 && bunzip2 /tmp/restic.bz2 \
 && chmod +x /tmp/restic

# Pinned kopia (same version + checksums as tools/get-kopia.sh; they
# match the release's checksums.txt).
ARG KOPIA_VERSION=0.23.1
RUN case "$TARGETARCH" in \
      amd64) KARCH=x64; SUM=416d0f84a3dbb321a8b2d8f0997b1a0a6e915babe79ee76fa6e4d2bd1e1c5178 ;; \
      arm64) KARCH=arm64; SUM=a4ffbc019e0b0f932e2632054e73ec521dc1e80172a00095369c53ecf4e5a6cb ;; \
      *) echo "unsupported arch $TARGETARCH" >&2; exit 1 ;; \
    esac \
 && NAME="kopia-${KOPIA_VERSION}-linux-${KARCH}" \
 && curl -sSL -o /tmp/kopia.tar.gz "https://github.com/kopia/kopia/releases/download/v${KOPIA_VERSION}/${NAME}.tar.gz" \
 && echo "$SUM  /tmp/kopia.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/kopia.tar.gz -C /tmp "${NAME}/kopia" \
 && mv "/tmp/${NAME}/kopia" /tmp/kopia \
 && chmod +x /tmp/kopia

# Pinned borg (same version + checksums as tools/get-borg.sh): borg's
# self-contained single-directory build, made by its release workflow
# against glibc 2.35, which is why the runtime base below carries glibc.
# Its launcher loads zlib from the system path before it looks inside
# its own bundle, and distroless has no zlib, so the bundle's copy is
# placed on the system path.
ARG BORG_VERSION=1.4.5
RUN case "$TARGETARCH" in \
      amd64) BARCH=x86_64; TRIPLET=x86_64-linux-gnu; SUM=6f8de476db2d6123e887c5ebf8b29e2f5d3f4d67d7ef64acbe5c700d9aef13de ;; \
      arm64) BARCH=arm64; TRIPLET=aarch64-linux-gnu; SUM=579d977d4eafd5761aee51e4a5bd3c52a5533a4391393d465324f675d14d3bd9 ;; \
      *) echo "unsupported arch $TARGETARCH" >&2; exit 1 ;; \
    esac \
 && curl -sSL -o /tmp/borg.tgz "https://github.com/borgbackup/borg/releases/download/${BORG_VERSION}/borg-linux-glibc235-${BARCH}-gh.tgz" \
 && echo "$SUM  /tmp/borg.tgz" | sha256sum -c - \
 && tar -xzf /tmp/borg.tgz -C /tmp \
 && mkdir -p "/tmp/borg-libs/usr/lib/${TRIPLET}" \
 && cp /tmp/borg-dir/_internal/libz.so.1 "/tmp/borg-libs/usr/lib/${TRIPLET}/"

COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG COMMIT=unknown
ARG VERSION=0.1.2-dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath \
      -ldflags "-s -w -X github.com/aimd54/refloat/internal/version.Commit=${COMMIT} -X github.com/aimd54/refloat/internal/version.Version=${VERSION}" \
      -o /out/refloat ./cmd/refloat \
 && mkdir -p /out/empty

# base (not static): borg's build needs glibc. refloat itself stays a
# static binary.
FROM gcr.io/distroless/base-debian12:nonroot@sha256:7f0c72cd138b442ae0deeb69c08b1acf5525439ba251a49ad93c320a061567e5
COPY --from=build /out/refloat /usr/local/bin/refloat
COPY --from=build /tmp/restic /usr/local/bin/restic
COPY --from=build /tmp/kopia /usr/local/bin/kopia
COPY --from=build /tmp/borg-dir /usr/local/lib/borg
COPY --from=build /tmp/borg-libs/ /
# Licence texts of everything above; the base image keeps its own under
# /usr/share/doc. The binary serves the same texts at /licenses.txt.
COPY LICENSE LICENSING.md third_party/ web/dist/licenses/ /usr/share/licenses/refloat/
COPY probes/LICENSE /usr/share/licenses/refloat/probes/LICENSE
# Ship /data owned by nonroot so a fresh named volume inherits
# writable ownership (distroless has no shell to chown at runtime).
COPY --from=build --chown=65532:65532 /out/empty /data

ENV REFLOAT_DATA_DIR=/data \
    REFLOAT_LISTEN=:8080 \
    REFLOAT_RESTIC_BIN=/usr/local/bin/restic \
    REFLOAT_BORG_BIN=/usr/local/lib/borg/borg.exe \
    REFLOAT_KOPIA_BIN=/usr/local/bin/kopia \
    RESTIC_CACHE_DIR=/data/restic-cache

VOLUME /data
EXPOSE 8080
USER nonroot
ENTRYPOINT ["/usr/local/bin/refloat"]

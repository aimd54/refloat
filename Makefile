# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only

BINARY         := refloat
MODULE         := github.com/aimd54/refloat
COMMIT         := $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
LDFLAGS        := -s -w -X $(MODULE)/internal/version.Commit=$(COMMIT)
RESTIC_VERSION := 0.19.1
BORG_VERSION   := 1.4.5
KOPIA_VERSION  := 0.23.1

.PHONY: build run test vet lint tidy clean tools web web-check notices hooks test-public-gate

# Run the publication gate before every push to the public repository.
hooks:
	git config core.hooksPath ci/hooks

# Check what the publication gate accepts and refuses; needs gitleaks.
test-public-gate:
	ci/test-public-gate.sh

tools:
	sh tools/get-restic.sh $(RESTIC_VERSION)
	sh tools/get-borg.sh $(BORG_VERSION)
	sh tools/get-kopia.sh $(KOPIA_VERSION)

# Rebuild the embedded UI (web/dist is committed; run this after UI changes).
web:
	cd web && npm ci && npm run build

# Regenerate the licence texts of the Go modules and the backup tools.
# Run after changing go.mod or a tool version; needs Docker and network
# access. The web interface's texts are written by `make web`.
notices: tools
	go run ./tools/notices go > third_party/go-modules.txt
	go run ./tools/notices tools restic@v$(RESTIC_VERSION) kopia@v$(KOPIA_VERSION) > third_party/restic-kopia.txt
	sh tools/notices/borg.sh $(BORG_VERSION) > third_party/borg.txt

web-check:
	cd web && npm ci && npm run typecheck && npm run test

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/$(BINARY) ./cmd/refloat

run: build
	./bin/$(BINARY)

test:
	go test -timeout 90m ./...

vet:
	go vet ./...

lint: vet
	@if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run ./...; else echo "golangci-lint not installed; ran go vet only"; fi

tidy:
	go mod tidy

clean:
	rm -rf bin

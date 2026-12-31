# v0.1 implementation decisions and deviations

Decisions made while implementing [the design document](design-v0.1.md) where it was ambiguous, contradictory, or deliberately amended. Numbering is stable so code and commits can reference it.

**D1: Redaction wins over raw evidence.** [Collectors](design-v0.1.md#collectors) says collectors retain raw API payloads as evidence; [Security model and threat considerations](design-v0.1.md#security-model-and-threat-considerations) says environment values are filtered *before* persistence. These conflict, and the security model wins. Stored payloads are post-redaction: env var names survive, values matching the redaction list are stripped, and the hostnames needed for dependency inference are extracted into typed fields before redaction runs. A single code chokepoint enforces this, and tests assert that nothing matching the redaction patterns is ever persisted.

**D2: Emergency card facts.** The card cannot be fully generated from observation. Generated: where data physically lives (volumes, bind paths, backup repositories). User-supplied via settings: password-manager location, direct NAS access steps, whom to call. The card renders visible placeholders for missing facts instead of silently omitting sections.

**D3: Graph view deferred to v0.2.** "Graph with provenance" in the v0.1 roadmap is the *data model*, which ships fully: graph API, impact endpoint, JSON export, Mermaid diagram embedded in the runbook. The interactive cytoscape view lands alongside the timeline work in v0.2.

**D4: runner-local only in v0.1.** `runner-remote` arrives with L4 in v0.2 and `runner-k8s` in v0.3, matching the roadmap.

**D5: L2 mechanics.** Sample restores use `restic restore --verify` on N random files plus the newest files; measured throughput extrapolates the full-restore estimate.

**D6: L3 is PostgreSQL-dumps-only.** The [open question](design-v0.1.md#open-questions) on MySQL/MariaDB support resolved as leaned: PostgreSQL first. Note: Vaultwarden defaults to SQLite, so its probe spec carries no L3 SQL checks.

**D7: Docker Engine API via the official Go SDK**, confined behind two internal interfaces: a read-only one for the observation plane (no write method exists to be called) and a guarded runner one for the drill plane (name-prefix and label enforcement on every call).

**D8: SQLite via `modernc.org/sqlite`** (pure Go). Keeps the binary CGO-free and fully static, which keeps multi-arch distroless images trivial.

**D9: Single local admin account in v0.1.** The schema supports multiple users; OIDC stays at v0.4.

**D10: Roadmap discipline.** Deliberately *not* in v0.1 even though tempting: Prometheus metrics, timeline UI, borg/kopia, git auto-commit of exports, L4, PDF export.

**D11: withdrawn.**

**D12: UI framework: Vue 3 instead of React.** Equal capability; single-file components are easier to read and modify for non-frontend maintainers, and the selfhosted neighborhood is Vue-friendly (Uptime Kuma, Vaultwarden's web vault). The design doc's "boring, hireable" rationale holds equally for Vue. Stack: Vue 3 + TypeScript + Vite + Tailwind CSS 4, vue-router, TanStack Vue Query.

**D13: withdrawn.**

**D14: AGPL-3.0-only instead of Apache-2.0.** The design chose Apache-2.0 because the CNCF Sandbox requires it. The Sandbox plan is dropped in favour of commercial licences, so Refloat moves to AGPL-3.0-only, and the probe specs in `probes/` stay under Apache-2.0. Only `probes/` takes outside contributions for now. The record is [ADR-0005](../adr/0005-agpl-for-refloat-apache-for-probes.md).

**D15: Kubernetes starts as a read-only report.** The design describes a `kubernetes` collector with first-class CloudNativePG support, and drills as Jobs through `runner-k8s`. `refloat kube-report` instead reads one namespace with `get` and `list` rights, takes Longhorn as the first backup source, and restores nothing. Drills in a cluster need a separate decision. The record is [ADR-0007](../adr/0007-read-only-recovery-report-for-kubernetes-longhorn-first.md). The command is experimental, and the collector and `runner-k8s` are not built.

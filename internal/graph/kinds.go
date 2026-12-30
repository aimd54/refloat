// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package graph is the entity-graph engine: typed kinds, provenance-aware
// upserts, content hashing, and impact analysis over the store.
package graph

// Node kinds (design doc, "Entity graph and inference").
const (
	KindHost           = "Host"
	KindContainer      = "Container"
	KindComposeProject = "ComposeProject"
	KindVolume         = "Volume"
	KindBindMount      = "BindMount"
	KindNetwork        = "Network"
	KindEndpoint       = "Endpoint"
	KindDisk           = "Disk"
	KindBackupRepo     = "BackupRepo"
	KindBackupSnapshot = "BackupSnapshot"
	KindService        = "Service"
)

// Edge kinds (design doc, "Entity graph and inference").
const (
	EdgeRunsOn     = "RUNS_ON"
	EdgeMounts     = "MOUNTS"
	EdgeMemberOf   = "MEMBER_OF"
	EdgeAttachedTo = "ATTACHED_TO"
	EdgeDependsOn  = "DEPENDS_ON"
	EdgeExposes    = "EXPOSES"
	EdgeStoredOn   = "STORED_ON"
	EdgeBackedUpBy = "BACKED_UP_BY"
	EdgePoweredBy  = "POWERED_BY"
)

// Provenance classes (design doc, "Entity graph and inference"): the UI
// renders them distinctly and the runbook only trusts observed, asserted,
// and inferred above a threshold.
const (
	ProvObserved = "observed"
	ProvInferred = "inferred"
	ProvAsserted = "asserted"
)

// dependencyEdges are the edge kinds that carry "src needs dst" semantics,
// used by impact analysis (reverse reachability).
var dependencyEdges = map[string]bool{
	EdgeRunsOn:    true,
	EdgeMounts:    true,
	EdgeStoredOn:  true,
	EdgeDependsOn: true,
	EdgePoweredBy: true,
}

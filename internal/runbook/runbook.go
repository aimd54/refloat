// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package runbook generates the recovery runbook (design doc, "Runbook
// generator"): a self-contained Markdown document ordered for a
// stressed human, where every restore procedure carries the
// verification stamp of its last successful automated execution. The
// tool assumes it will itself be a casualty of the disaster it
// documents: the export must survive on a shelf.
package runbook

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/composegen"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

type Generator struct {
	st      *store.Store
	g       *graph.Service
	mapper  *mapping.Mapper
	scorer  *score.Computer
	dataDir string
}

func New(st *store.Store, g *graph.Service, mapper *mapping.Mapper, scorer *score.Computer, dataDir string) *Generator {
	return &Generator{st: st, g: g, mapper: mapper, scorer: scorer, dataDir: dataDir}
}

// Doc is the fully assembled runbook, ready for the template.
type Doc struct {
	LabName     string
	GeneratedAt string
	GraphHash   string
	LabScore    int

	Verified         int
	TotalServices    int
	VerifyWindowDays int

	Emergency Emergency
	Hosts     []HostRow
	Networks  []NetworkRow
	Endpoints []EndpointRow
	BootOrder []BootLayer
	Mermaid   string
	Services  []ServiceChapter
	TotalLoss []TotalLossRow

	ChangesSince  string      // date of the previous export, if any
	RecentChanges []ChangeRow // graph drift since that export
}

// ChangeRow is one drift event rendered in the "changes since last
// export" section: the concrete counterpart to the graph-hash staleness
// flag.
type ChangeRow struct {
	When   string
	Type   string
	Kind   string
	Label  string
	Detail string
}

type Emergency struct {
	SystemOverview  string `json:"system_overview,omitempty"`
	DirectAccess    string `json:"direct_access_steps,omitempty"`
	PasswordManager string `json:"password_manager_location,omitempty"`
	Contacts        string `json:"contacts,omitempty"`
	ExtraNotes      string `json:"extra_notes,omitempty"`
	DataLocations   []string
	BackupLocations []string
}

type HostRow struct {
	Name, OS, Arch, Runtime, Version string
	CPUs                             int
	Mem                              string
}

type NetworkRow struct {
	Name, Driver, Subnets string
	Internal              bool
}

type EndpointRow struct{ Address, Service, ContainerPort string }

type BootLayer struct {
	N        int
	Services []string
}

type Stamp struct {
	Level     int
	LevelName string
	When      string
	RTO       string
	RunID     string
}

type ServiceChapter struct {
	Name        string
	DisplayName string
	Tier        string
	Score       score.Result
	Containers  []ContainerRow
	Mounts      []string
	DependsOn   []string

	BackupMapped   bool
	BackupRepoURI  string
	BackupPaths    []string
	NewestSnapshot string
	RPOText        string
	RPOBreach      bool

	Stamps          []Stamp
	FullRestoreEst  string
	L4Evidence      string // what the last passed L4 drill checked
	ComposeYAML     string
	EnvTemplate     string
	RestoreDataStep string
	Notes           []string
}

type ContainerRow struct{ Service, Image string }

type TotalLossRow struct {
	N          int
	Service    string
	Estimate   string
	Cumulative string
	Measured   bool
}

var levelNames = map[int]string{
	0: "Config resurrection",
	1: "Repo integrity",
	2: "Sample restore",
	3: "Data-store restore",
	4: "Full resurrection",
}

const verifyWindowDays = 30

// Generate assembles the document from live state.
func (gen *Generator) Generate(now time.Time) (*Doc, error) {
	doc := &Doc{
		GeneratedAt:      now.UTC().Format("2006-01-02 15:04 UTC"),
		VerifyWindowDays: verifyWindowDays,
	}

	var labName struct {
		Name string `json:"name,omitempty"`
	}
	if _, err := gen.st.GetSetting("runbook.lab", &labName); err != nil {
		return nil, err
	}
	doc.LabName = labName.Name
	if doc.LabName == "" {
		doc.LabName = "Homelab"
	}

	hash, _, _, err := gen.g.ComputeHash()
	if err != nil {
		return nil, err
	}
	doc.GraphHash = hash

	services, err := gen.st.ListServices()
	if err != nil {
		return nil, err
	}
	doc.TotalServices = len(services)

	rpos, err := gen.mapper.RPOForServices(now)
	if err != nil {
		return nil, err
	}

	repoURIs := map[string]string{}
	repos, err := gen.st.ListBackupRepos()
	if err != nil {
		return nil, err
	}
	for _, r := range repos {
		repoURIs[r.ID] = secret.MaskAddress(r.URI)
		doc.Emergency.BackupLocations = append(doc.Emergency.BackupLocations, repoURIs[r.ID])
	}
	sort.Strings(doc.Emergency.BackupLocations)

	if err := gen.loadEmergencyFacts(doc); err != nil {
		return nil, err
	}
	if err := gen.loadInfrastructure(doc); err != nil {
		return nil, err
	}

	deps, err := gen.serviceDependencies(services)
	if err != nil {
		return nil, err
	}
	doc.BootOrder = bootLayers(services, deps)
	doc.Mermaid = mermaidDiagram(deps)

	scores := map[string]score.Result{}
	for _, svc := range services {
		chapter, err := gen.serviceChapter(svc, rpos[svc.ID], repoURIs, deps[svc.Name], now)
		if err != nil {
			return nil, err
		}
		scores[svc.ID] = chapter.Score
		doc.Services = append(doc.Services, *chapter)
		if verifiedRecently(chapter.Stamps, now) {
			doc.Verified++
		}
		for _, m := range chapter.Mounts {
			doc.Emergency.DataLocations = append(doc.Emergency.DataLocations, svc.Name+": "+m)
		}
	}
	sort.Slice(doc.Services, func(i, j int) bool { return doc.Services[i].Name < doc.Services[j].Name })
	sort.Strings(doc.Emergency.DataLocations)
	doc.LabScore = gen.scorer.LabScore(scores, services)

	doc.TotalLoss = totalLoss(doc.BootOrder, doc.Services)

	if err := gen.loadRecentChanges(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// loadRecentChanges lists the graph drift recorded since the most recent
// prior export, so a freshly printed runbook says exactly what moved since
// the last one. Called before this export's own row is written, so the
// newest export in the list is genuinely the previous one.
func (gen *Generator) loadRecentChanges(doc *Doc) error {
	exports, err := gen.st.ListRunbookExports()
	if err != nil {
		return err
	}
	if len(exports) == 0 {
		return nil // first export: nothing to diff against
	}
	since := exports[0].CreatedAt
	doc.ChangesSince = since[:10]
	changes, err := gen.st.ListGraphChanges(store.ChangeFilter{Since: since, Limit: 100})
	if err != nil {
		return err
	}
	for _, c := range changes {
		doc.RecentChanges = append(doc.RecentChanges, changeRow(c))
	}
	return nil
}

func changeRow(c store.GraphChange) ChangeRow {
	row := ChangeRow{When: c.CreatedAt[:10], Type: c.ChangeType, Kind: c.Kind, Label: c.MaskedLabel()}
	if len(c.Detail) > 0 {
		var d struct {
			Fields []string `json:"fields"`
		}
		if err := json.Unmarshal(c.Detail, &d); err == nil && len(d.Fields) > 0 {
			row.Detail = strings.Join(d.Fields, ", ")
		}
	}
	return row
}

func (gen *Generator) loadEmergencyFacts(doc *Doc) error {
	var facts Emergency
	if _, err := gen.st.GetSetting("emergency.facts", &facts); err != nil {
		return err
	}
	facts.DataLocations = doc.Emergency.DataLocations
	facts.BackupLocations = doc.Emergency.BackupLocations
	doc.Emergency = facts
	return nil
}

func (gen *Generator) loadInfrastructure(doc *Doc) error {
	hosts, err := gen.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindHost}})
	if err != nil {
		return err
	}
	for _, h := range hosts {
		var attrs struct {
			Name          string `json:"name"`
			ServerVersion string `json:"server_version"`
			OS            string `json:"os"`
			Arch          string `json:"arch"`
			NCPU          int    `json:"ncpu"`
			MemBytes      int64  `json:"mem_bytes"`
			Runtime       string `json:"runtime"`
		}
		_ = json.Unmarshal(h.Attrs, &attrs)
		doc.Hosts = append(doc.Hosts, HostRow{
			Name: attrs.Name, OS: attrs.OS, Arch: attrs.Arch,
			Runtime: attrs.Runtime, Version: attrs.ServerVersion,
			CPUs: attrs.NCPU, Mem: humanBytes(attrs.MemBytes),
		})
	}

	nets, err := gen.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindNetwork}})
	if err != nil {
		return err
	}
	for _, n := range nets {
		var attrs struct {
			Driver   string   `json:"driver"`
			Internal bool     `json:"internal"`
			Subnets  []string `json:"subnets"`
		}
		_ = json.Unmarshal(n.Attrs, &attrs)
		name := n.NaturalKey
		if idx := strings.LastIndex(name, "/network/"); idx >= 0 {
			name = name[idx+len("/network/"):]
		}
		doc.Networks = append(doc.Networks, NetworkRow{
			Name: name, Driver: attrs.Driver, Internal: attrs.Internal,
			Subnets: strings.Join(attrs.Subnets, ", "),
		})
	}
	sort.Slice(doc.Networks, func(i, j int) bool { return doc.Networks[i].Name < doc.Networks[j].Name })

	// Endpoints with owning service, via EXPOSES edges.
	endpoints, err := gen.g.Nodes(store.EntityFilter{Kinds: []string{graph.KindEndpoint}})
	if err != nil {
		return err
	}
	entToServices := map[string]string{}
	if len(endpoints) > 0 {
		edges, err := gen.g.Edges(store.EdgeFilter{})
		if err != nil {
			return err
		}
		var containerIDs []string
		exposedBy := map[string][]string{} // endpoint id → container ids
		for _, e := range edges {
			if e.Kind == graph.EdgeExposes {
				exposedBy[e.Dst] = append(exposedBy[e.Dst], e.Src)
				containerIDs = append(containerIDs, e.Src)
			}
		}
		svcOf, err := gen.st.ServicesForEntities(containerIDs)
		if err != nil {
			return err
		}
		for epID, ctIDs := range exposedBy {
			var names []string
			for _, ctID := range ctIDs {
				if svcs := svcOf[ctID]; len(svcs) > 0 {
					names = append(names, svcs[0].Name)
				}
			}
			slices.Sort(names)
			entToServices[epID] = strings.Join(slices.Compact(names), ", ")
		}
	}
	for _, ep := range endpoints {
		var attrs struct {
			HostIP        string `json:"host_ip"`
			HostPort      int    `json:"host_port"`
			Proto         string `json:"proto"`
			ContainerPort int    `json:"container_port"`
		}
		_ = json.Unmarshal(ep.Attrs, &attrs)
		addr := attrs.HostIP
		if addr == "" || addr == "0.0.0.0" || addr == "::" {
			addr = "*"
		}
		doc.Endpoints = append(doc.Endpoints, EndpointRow{
			Address:       fmt.Sprintf("%s:%d/%s", addr, attrs.HostPort, attrs.Proto),
			Service:       entToServices[ep.ID],
			ContainerPort: fmt.Sprintf("%d", attrs.ContainerPort),
		})
	}
	sort.Slice(doc.Endpoints, func(i, j int) bool { return doc.Endpoints[i].Address < doc.Endpoints[j].Address })
	return nil
}

// serviceDependencies lifts container-level DEPENDS_ON edges to the
// service level: name → set of service names it depends on.
func (gen *Generator) serviceDependencies(services []store.Service) (map[string]map[string]bool, error) {
	edges, err := gen.g.Edges(store.EdgeFilter{})
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range edges {
		if e.Kind == graph.EdgeDependsOn {
			ids = append(ids, e.Src, e.Dst)
		}
	}
	svcOf, err := gen.st.ServicesForEntities(ids)
	if err != nil {
		return nil, err
	}
	deps := map[string]map[string]bool{}
	for _, svc := range services {
		deps[svc.Name] = map[string]bool{}
	}
	for _, e := range edges {
		if e.Kind != graph.EdgeDependsOn {
			continue
		}
		srcSvcs, dstSvcs := svcOf[e.Src], svcOf[e.Dst]
		for _, s := range srcSvcs {
			for _, d := range dstSvcs {
				if s.Name != d.Name {
					deps[s.Name][d.Name] = true
				}
			}
		}
	}
	return deps, nil
}

// bootLayers is a Kahn topological sort into layers: everything in
// layer N depends only on layers < N. Cycles land in a final layer.
func bootLayers(services []store.Service, deps map[string]map[string]bool) []BootLayer {
	remaining := map[string]map[string]bool{}
	for _, svc := range services {
		set := map[string]bool{}
		for d := range deps[svc.Name] {
			set[d] = true
		}
		remaining[svc.Name] = set
	}
	var layers []BootLayer
	for n := 1; len(remaining) > 0; n++ {
		var ready []string
		for name, ds := range remaining {
			if len(ds) == 0 {
				ready = append(ready, name)
			}
		}
		if len(ready) == 0 { // cycle: emit the rest, note stays in template
			for name := range remaining {
				ready = append(ready, name)
			}
			sort.Strings(ready)
			layers = append(layers, BootLayer{N: n, Services: ready})
			break
		}
		sort.Strings(ready)
		layers = append(layers, BootLayer{N: n, Services: ready})
		for _, name := range ready {
			delete(remaining, name)
		}
		for _, ds := range remaining {
			for _, name := range ready {
				delete(ds, name)
			}
		}
	}
	return layers
}

func mermaidDiagram(deps map[string]map[string]bool) string {
	var lines []string
	sanitize := func(s string) string {
		return strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
				return r
			}
			return '_'
		}, s)
	}
	names := make([]string, 0, len(deps))
	for name := range deps {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		targets := make([]string, 0, len(deps[name]))
		for d := range deps[name] {
			targets = append(targets, d)
		}
		sort.Strings(targets)
		for _, d := range targets {
			lines = append(lines, fmt.Sprintf("  %s[%q] --> %s[%q]", sanitize(name), name, sanitize(d), d))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "graph LR\n" + strings.Join(lines, "\n")
}

func verifiedRecently(stamps []Stamp, now time.Time) bool {
	for _, s := range stamps {
		if s.Level >= 1 {
			if t, err := time.Parse("2006-01-02", s.When[:10]); err == nil {
				if now.Sub(t) < verifyWindowDays*24*time.Hour {
					return true
				}
			}
		}
	}
	return false
}

func totalLoss(layers []BootLayer, chapters []ServiceChapter) []TotalLossRow {
	byName := map[string]ServiceChapter{}
	for _, c := range chapters {
		byName[c.Name] = c
	}
	var rows []TotalLossRow
	var cumulative time.Duration
	for _, layer := range layers {
		for _, name := range layer.Services {
			c := byName[name]
			row := TotalLossRow{N: len(rows) + 1, Service: name, Estimate: "not measured"}
			if c.FullRestoreEst != "" {
				row.Estimate = c.FullRestoreEst
				if d, err := time.ParseDuration(c.FullRestoreEst); err == nil {
					cumulative += d
					row.Measured = true
				}
			}
			row.Cumulative = cumulative.Round(time.Second).String()
			rows = append(rows, row)
		}
	}
	return rows
}

func humanBytes(n int64) string {
	switch {
	case n > 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n > 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n > 0:
		return fmt.Sprintf("%d B", n)
	default:
		return ""
	}
}

func humanDuration(seconds int64) string {
	return (time.Duration(seconds) * time.Second).Round(time.Second).String()
}

func (gen *Generator) serviceChapter(svc store.Service, rpo mapping.RPO, repoURIs map[string]string, deps map[string]bool, now time.Time) (*ServiceChapter, error) {
	ch := &ServiceChapter{Name: svc.Name, DisplayName: svc.DisplayName, Tier: svc.Tier}

	res, err := gen.scorer.ForService(svc, rpo, now)
	if err != nil {
		return nil, err
	}
	ch.Score = res

	members, err := gen.st.ServiceMembers(svc.ID)
	if err != nil {
		return nil, err
	}
	for _, m := range members {
		if m.Kind != "Container" || m.DeletedAt != nil {
			continue
		}
		var attrs struct {
			Name           string `json:"name"`
			Image          string `json:"image"`
			RepoDigest     string `json:"repo_digest"`
			ComposeService string `json:"compose_service"`
			Mounts         []struct {
				Type        string `json:"type"`
				Name        string `json:"name"`
				Source      string `json:"source"`
				Destination string `json:"destination"`
				RW          bool   `json:"rw"`
			} `json:"mounts"`
		}
		if err := json.Unmarshal(m.Attrs, &attrs); err != nil {
			continue
		}
		name := attrs.ComposeService
		if name == "" {
			name = attrs.Name
		}
		image := attrs.RepoDigest
		if image == "" {
			image = attrs.Image
		}
		ch.Containers = append(ch.Containers, ContainerRow{Service: name, Image: image})
		for _, mt := range attrs.Mounts {
			if !mt.RW {
				continue
			}
			switch mt.Type {
			case "volume":
				ch.Mounts = append(ch.Mounts, fmt.Sprintf("volume %s → %s", mt.Name, mt.Destination))
			case "bind":
				ch.Mounts = append(ch.Mounts, fmt.Sprintf("%s → %s", mt.Source, mt.Destination))
			}
		}
	}
	sort.Slice(ch.Containers, func(i, j int) bool { return ch.Containers[i].Service < ch.Containers[j].Service })
	sort.Strings(ch.Mounts)
	ch.Mounts = dedupeSorted(ch.Mounts)

	for d := range deps {
		ch.DependsOn = append(ch.DependsOn, d)
	}
	sort.Strings(ch.DependsOn)

	// Backup facts.
	ch.BackupMapped = rpo.Mapped
	if rpo.Mapped {
		mappings, err := gen.st.ListMappings(store.MappingFilter{ServiceID: svc.ID, Statuses: []string{"confirmed"}})
		if err != nil {
			return nil, err
		}
		for _, mp := range mappings {
			if subj, err := mapping.ParseSubject(mp.Subject); err == nil {
				ch.BackupPaths = append(ch.BackupPaths, subj.Path)
				if ch.BackupRepoURI == "" {
					ch.BackupRepoURI = repoURIs[subj.RepoID]
				}
			}
		}
		sort.Strings(ch.BackupPaths)
		ch.NewestSnapshot = rpo.NewestSnapshot
		if rpo.MeasuredSeconds != nil {
			state := "within policy"
			if rpo.Breach {
				state = "POLICY BREACH"
				ch.RPOBreach = true
			}
			ch.RPOText = fmt.Sprintf("newest backup %s old (policy %s): %s",
				humanDuration(*rpo.MeasuredSeconds), humanDuration(rpo.PolicySeconds), state)
		} else {
			ch.RPOText = "mapped, but no covering snapshot found: treat as a breach"
			ch.RPOBreach = true
		}
	} else {
		ch.RPOText = "unknown, no confirmed backup mapping (resolve in Triage)"
	}

	// Verification stamps: the product (design doc, "Runbook generator").
	passes, err := gen.st.LatestPassedRuns(svc.ID)
	if err != nil {
		return nil, err
	}
	levels := make([]int, 0, len(passes))
	for level := range passes {
		levels = append(levels, level)
	}
	sort.Ints(levels)
	for _, level := range levels {
		run := passes[level]
		when := run.StartedAt
		if run.FinishedAt != nil {
			when = *run.FinishedAt
		}
		stamp := Stamp{Level: level, LevelName: levelNames[level], When: when[:10], RunID: shortID(run.ID)}
		if run.RTOms != nil {
			stamp.RTO = (time.Duration(*run.RTOms) * time.Millisecond).Round(time.Second).String()
		}
		ch.Stamps = append(ch.Stamps, stamp)

		if level == 4 && len(run.Metrics) > 0 {
			var metrics struct {
				EvidenceNote string `json:"evidence_note"`
			}
			if err := json.Unmarshal(run.Metrics, &metrics); err == nil {
				ch.L4Evidence = metrics.EvidenceNote
			}
		}
		if level == 2 && len(run.Metrics) > 0 {
			var metrics struct {
				FullRestoreEstimateS int64 `json:"full_restore_estimate_s"`
			}
			if err := json.Unmarshal(run.Metrics, &metrics); err == nil && metrics.FullRestoreEstimateS > 0 {
				ch.FullRestoreEst = humanDuration(metrics.FullRestoreEstimateS)
			}
		}
	}

	// The concrete, executable restore procedure.
	if compose, err := composegen.Generate(gen.st, svc.ID); err == nil {
		ch.ComposeYAML = string(compose.ComposeYAML)
		ch.EnvTemplate = string(compose.EnvTemplate)
		ch.Notes = compose.Notes
	} else {
		ch.Notes = append(ch.Notes, "runtime definition not reconstructable: "+err.Error())
	}
	if ch.BackupMapped && ch.BackupRepoURI != "" {
		var b strings.Builder
		fmt.Fprintf(&b, "export RESTIC_REPOSITORY='%s'\n", ch.BackupRepoURI)
		fmt.Fprintf(&b, "export RESTIC_PASSWORD=…   # from the password manager\n")
		fmt.Fprintf(&b, "restic snapshots --latest 1")
		for _, p := range ch.BackupPaths {
			fmt.Fprintf(&b, " --path '%s'", p)
		}
		fmt.Fprintf(&b, "\nrestic restore latest --target /restore/%s", svc.Name)
		ch.RestoreDataStep = b.String()
	}
	return ch, nil
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func dedupeSorted(in []string) []string {
	var out []string
	for i, v := range in {
		if i == 0 || v != in[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/closure"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// DefaultUtilityImage is the pinned helper for L4 (multi-arch index
// digest, resolved 2026-07-22; override via settings drill.l4). It hosts
// the drill volumes during restore and runs wget/nc probes inside the
// sandbox network: the daemon itself extracts the restore tars, so the
// image needs no tooling beyond busybox.
const DefaultUtilityImage = "docker.io/library/alpine:3.22@sha256:14358309a308569c32bdc37e2e0e9694be33a9d99e68afb0f5ff33cc1f695dce"

// l4Placeholder substitutes redacted secrets so images can initialize.
// It is not sensitive (it protects nothing real), and a constant keeps
// drill runs reproducible.
const l4Placeholder = "rf-drill-placeholder"

// drillHBAPath is where L4 installs its pg_hba.conf inside each postgres
// server container: outside PGDATA, so a restored data dir stays as it
// was backed up.
const drillHBAPath = "/rf-drill/pg_hba.conf"

// drillHBAConf trusts the local socket and the drill network's own
// subnet, so the resurrected apps can log in with placeholder
// credentials even where restored roles keep their production password
// hashes. The drill host reaches an internal network through the
// network's gateway addresses: those are rejected first, and every other
// source matches no line, so the host never gets in. The price: L4 does
// not verify database credentials, and says so.
func drillHBAConf(gateways []netip.Addr) string {
	var b strings.Builder
	b.WriteString("# Installed by Refloat for an L4 drill (internal network, no egress).\n")
	b.WriteString("# Database credentials are NOT verified inside the drill sandbox.\n")
	b.WriteString("local all all trust\n")
	for _, gw := range gateways {
		fmt.Fprintf(&b, "host  all all %s reject\n", netip.PrefixFrom(gw, gw.BitLen()))
	}
	b.WriteString("host  all all samenet trust\n")
	return b.String()
}

// runL4 is the full resurrection (design doc, "Drill engine"; the v0.2
// crown jewel): rebuild the service's runtime definition from
// observations, restore every mapped mount's data from the newest
// snapshots into fresh rf-drill- volumes, boot the whole stack on an
// egress-denied network, restore a database dump into the stack's own
// database if one is mapped, and prove the result answers its probes.
// Wall time is the measured end-to-end RTO.
func (e *Engine) runL4(ctx context.Context, rc *runContext) error {
	members, err := e.st.ServiceMembers(rc.service.ID)
	if err != nil {
		return failf(FailInternal, "resolve members: %v", err)
	}
	deps, err := e.memberDependencies(members)
	if err != nil {
		return failf(FailInternal, "resolve dependencies: %v", err)
	}
	subjects, err := e.confirmedSubjects(rc.service.ID)
	if err != nil {
		return failf(FailInternal, "resolve mappings: %v", err)
	}
	if len(subjects) == 0 {
		return failf(FailSnapshotMissing, "service %s has no confirmed backup mapping", rc.service.Name)
	}

	spec := e.matchSpecForService(rc.service.ID)
	base := sandboxBase(4, rc.drill.ID)

	plan, err := buildL4Plan(base, members, deps, subjects, specOrder(spec))
	if err != nil {
		return err
	}
	// The closure report is written however the drill ends: a failed
	// drill still knows which secrets and mounts a real restore needs.
	var dump *dumpCandidate
	defer func() { recordClosure(rc, plan, dump) }()
	rc.evidence.Step("plan", "resurrection plan from observed state", plan.describe(), nil)
	for _, note := range plan.Notes {
		rc.evidence.Step("plan", note, "", nil)
	}

	// Database dump discovery is optional at L4: a stack whose state
	// lives entirely in restored volumes has nothing to stream.
	var dumpRepo *backup.Repo
	dump, dumpRepo, err = e.findNewestDump(ctx, subjects, rc, plan.runsEngine)
	if err != nil {
		if Classify(err) != FailSnapshotMissing {
			return err
		}
		dump = nil
	}
	// A secret file alone brings no data back.
	hasVolume := slices.ContainsFunc(plan.Volumes, func(v *l4Volume) bool { return !v.secretFile })
	if !hasVolume && dump == nil {
		return failf(FailSnapshotMissing,
			"no confirmed mapping covers any mount of service %s and no database dump was found, nothing to resurrect data from",
			rc.service.Name)
	}

	// Resolve snapshots and drop single-file restore paths before any
	// docker object exists (a volume cannot stand in for a file mount).
	if err := e.resolveRestores(ctx, plan, rc); err != nil {
		return err
	}

	docker, err := e.drillDockerFor(rc.drill.Runner)
	if err != nil {
		return failf(FailStart, "drill docker runner: %v", err)
	}
	defer docker.Close()
	docker.scrub = rc.evidence.scrubCut

	utilityImage := DefaultUtilityImage
	var l4cfg struct {
		UtilityImage string `json:"utility_image,omitempty"`
	}
	if _, err := e.st.GetSetting("drill.l4", &l4cfg); err == nil && l4cfg.UtilityImage != "" {
		utilityImage = l4cfg.UtilityImage
	}
	if err := e.ensureL4Images(ctx, docker, plan, utilityImage, rc); err != nil {
		return err
	}
	// The collector records entrypoint and command only where they
	// override the image's; whether a database server's auth can be
	// relaxed depends on what the image really runs.
	for i, ct := range plan.Containers {
		if plan.Containers[i], err = ct.withImageDefaults(ctx, docker); err != nil {
			return failf(FailStart, "inspect image of %s: %v", ct.Name, err)
		}
		if plan.Containers[i], err = plan.Containers[i].withPGData(ctx, docker); err != nil {
			return failf(FailStart, "inspect image of %s: %v", ct.Name, err)
		}
	}

	if err := findHTTPPorts(ctx, docker, plan, spec, rc); err != nil {
		return err
	}

	if err := clearSandbox(ctx, docker, base, rc); err != nil {
		return err
	}
	netName := base + "-net"
	if _, err := docker.CreateNetwork(ctx, netName); err != nil {
		return failf(FailStart, "create sandbox network: %v", err)
	}
	defer cleanup(func(c context.Context) error { return docker.RemoveNetwork(c, netName) })

	// The utility container mounts every drill volume rw: restores land
	// through it, and probes run from it later.
	var utilMounts []VolumeMount
	for _, vol := range plan.Volumes {
		if vol.dropped {
			continue
		}
		if err := docker.CreateVolume(ctx, vol.Name); err != nil {
			return failf(FailStart, "create drill volume: %v", err)
		}
		name := vol.Name
		defer cleanup(func(c context.Context) error { return docker.RemoveVolume(c, name) })
		utilMounts = append(utilMounts, VolumeMount{Volume: vol.Name, Dest: vol.UtilPath()})
	}
	utilID, err := docker.CreateContainer(ctx, ContainerSpec{
		Name:       base + "-util",
		Image:      utilityImage,
		Entrypoint: []string{"sh", "-c", "sleep 2147483647"},
		Network:    netName,
		Mounts:     utilMounts,
		MemoryMB:   256,
		NanoCPUs:   1e9,
	})
	if err != nil {
		return failf(FailStart, "create utility container: %v", err)
	}
	defer cleanup(func(c context.Context) error { return docker.RemoveContainer(c, utilID) })
	if err := docker.StartContainer(ctx, utilID); err != nil {
		return failf(FailStart, "start utility container: %v", err)
	}
	rc.evidence.Step("sandbox", "drill sandbox ready",
		fmt.Sprintf("internal network %s (no egress, no published ports), %d volumes, utility container attached",
			netName, len(utilMounts)), nil)

	if err := e.restoreVolumes(ctx, docker, utilID, plan, rc); err != nil {
		return err
	}
	if err := plan.placeSecretFiles(ctx, docker, base, netName, rc); err != nil {
		return err
	}

	// Boot the stack in dependency order; log tails are captured for
	// every started container whether the drill passes or fails.
	started := map[string]string{} // stack name → container id
	var created []string
	// Deferred calls run last to first: the logs are read before the
	// containers go.
	defer func() {
		for _, id := range slices.Backward(created) {
			cleanup(func(c context.Context) error { return docker.RemoveContainer(c, id) })
		}
	}()
	defer e.captureLogs(docker, plan, started, rc)

	gateways, err := docker.NetworkGateways(ctx, netName)
	if err != nil {
		return failf(FailInternal, "inspect drill network: %v", err)
	}
	hbaArchive, err := drillHBAArchive(gateways)
	if err != nil {
		return failf(FailInternal, "build drill pg_hba.conf: %v", err)
	}
	var relaxed []string

	if err := findLostData(ctx, docker, utilID, base, netName, plan, rc); err != nil {
		return err
	}
	dumpServer, err := plan.dumpServer(dump)
	if err != nil {
		rc.evidence.Step("dump", "no server chosen", dump.path, err)
		return err
	}
	if err := checkLostData(plan, dumpServer, rc); err != nil {
		return err
	}

	bootStart := time.Now()
	dumpApplied := false
	for _, ct := range plan.Containers {
		if ct.User != "" && plan.initialisesDataDir(ct) {
			rc.evidence.Step("user", fmt.Sprintf("%s: observed user %s not applied: its data directory is not restored, so the image's default user initialises a fresh one", ct.Name, ct.User), "", nil)
			ct.User = ""
		}
		ctID, err := docker.CreateContainer(ctx, ct.spec(base, netName, plan))
		if err != nil {
			return failf(FailStart, "create container %s: %v", ct.Name, err)
		}
		created = append(created, ctID)
		if err := plan.copySecretFiles(ctx, docker, ctID, ct.Name); err != nil {
			return failf(FailStart, "copy the secret files into %s: %v", ct.Name, err)
		}
		// Restored roles keep their production password hashes, which no
		// placeholder matches: the server starts on a drill pg_hba.conf
		// that trusts the sandbox, copied in before it first runs.
		if ct.relaxesDBAuth() {
			if err := docker.CopyTarTo(ctx, ctID, "/", bytes.NewReader(hbaArchive)); err != nil {
				return failf(FailStart, "install drill pg_hba.conf into %s: %v", ct.Name, err)
			}
			relaxed = append(relaxed, ct.Name)
			rc.metrics["db_auth_relaxed"] = relaxed
			rc.evidence.Step("auth",
				fmt.Sprintf("%s: database auth relaxed to trust inside the sandbox; L4 does not verify database credentials", ct.Name),
				"postgres -c hba_file="+drillHBAPath, nil)
		}
		// MariaDB and MySQL keep their accounts in the data directory: an
		// init-file changes them in the drill's copy as the server starts.
		if ct.relaxesMySQLAuth() {
			initArchive, err := drillInitArchive(ct.mysqlFlavor(), gateways)
			if err != nil {
				return failf(FailInternal, "build the init-file for %s: %v", ct.Name, err)
			}
			if err := docker.CopyTarTo(ctx, ctID, "/", bytes.NewReader(initArchive)); err != nil {
				return failf(FailStart, "install the init-file into %s: %v", ct.Name, err)
			}
			relaxed = append(relaxed, ct.Name)
			rc.metrics["db_auth_relaxed"] = relaxed
			rc.evidence.Step("auth",
				fmt.Sprintf("%s: database accounts accept the drill placeholder as a second password inside the sandbox; L4 does not verify database credentials", ct.Name),
				strings.Join(ct.mysqlServerCmd(), " "), nil)
		}
		if err := docker.StartContainer(ctx, ctID); err != nil {
			return failf(FailStart, "start %s: %v", ct.Name, err)
		}
		started[ct.Name] = ctID

		readyStart := time.Now()
		if err := e.waitL4Ready(ctx, docker, utilID, ct, ctID, spec); err != nil {
			if ctx.Err() != nil {
				return failf(FailBudget, "budget exceeded while waiting for %s", ct.Name)
			}
			log := docker.LogsTail(ctx, ctID, "10")
			if missing := cmp.Or(ct.missingDatabaseName(log), plan.missingFile(ct, log)); missing != "" {
				return failf(FailStart, "%s did not start: %s", ct.Name, missing)
			}
			return e.checkLoginRoles(ctx, docker, plan, started, rc, failf(FailStart, "%s did not become ready: %v", ct.Name, err))
		}
		rc.evidence.Step("boot:"+ct.Name, "started and ready",
			fmt.Sprintf("ready after %s", time.Since(readyStart).Round(time.Millisecond)), nil)

		// A mapped dump streams into the stack's own database as soon as
		// that database accepts connections: before dependents boot, so
		// apps find their data (not an empty schema) on first start.
		if dumpServer != nil && !dumpApplied && ct.Name == dumpServer.Name {
			switch {
			case plan.restoredServerData(ct):
				rc.evidence.Step("dump", "database data dir restored from snapshot; skipping dump restore", "", nil)
			case ct.isPostgres():
				if err := e.applyDump(ctx, docker, ctID, ct, dump, dumpRepo, rc); err != nil {
					return err
				}
			default:
				if err := e.applyMySQLDump(ctx, docker, ctID, plan, ct, dump, dumpRepo, rc); err != nil {
					return err
				}
				// The restart after the dump resets the readiness signal
				// that the stack's dependents wait for.
				if err := e.waitL4Ready(ctx, docker, utilID, ct, ctID, spec); err != nil {
					if ctx.Err() != nil {
						return failf(FailBudget, "budget exceeded while waiting for %s", ct.Name)
					}
					return failf(FailStart, "%s did not become ready after the dump: %v", ct.Name, err)
				}
			}
			dumpApplied = true
		}

		// A data dir copied from a running database can boot and pass
		// probes while holding torn pages: check it before apps write.
		// Only a server on the drill pg_hba.conf is sure to let us in.
		if ct.relaxesDBAuth() && plan.restoredDataDir(ct) {
			if err := e.checkPostgresConsistency(ctx, docker, ctID, ct, rc); err != nil {
				return err
			}
		}
	}
	rc.metrics["containers_started"] = len(started)
	rc.metrics["boot_ms"] = time.Since(bootStart).Milliseconds()
	if dump != nil && !dumpApplied {
		note, err := unappliedDump(plan, dump)
		rc.evidence.Step("dump", note, dump.path, err)
		if err != nil {
			return err
		}
	}

	err = e.runL4Checks(ctx, docker, utilID, plan, started, spec, rc)
	if err := e.checkLoginRoles(ctx, docker, plan, started, rc, err); err != nil {
		return err
	}

	return e.watchStack(ctx, docker, plan, started)
}

// cleanup runs a teardown step with its own deadline, detached from the
// (possibly already expired) drill context.
func cleanup(fn func(context.Context) error) {
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = fn(c)
}

// --- planning (pure; unit-tested without a daemon) -----------------------

type l4Mount struct {
	Source string // host path: bind source or volume mountpoint
	VolKey string // observed volume name for volume mounts
	Dest   string
	RO     bool
}

type l4Container struct {
	Name        string // stack service name (compose_service, else container name)
	Alias       string // original container name, kept resolvable in the sandbox
	Image       string
	RepoDigest  string
	Env         []string
	Entrypoint  []string
	Cmd         []string
	User        string // observed override; empty = image default
	HealthTest  []string
	Mounts      []l4Mount
	Ports       []int // exposed TCP ports, ascending
	Published   []int // the ports among them bound on the host
	DependsOn   []string
	Worker      bool     // runs another command from the image of the container that publishes the port
	MayFinish   bool     // may be a one-shot container (see mayFinish)
	PGData      string   // where the official postgres entrypoint keeps the data; empty when unknown
	MySQLData   string   // where a MariaDB or MySQL server keeps the data; empty when unknown
	Placeholder []string // env names (plus "(entrypoint)", "(cmd)", "(healthcheck)") whose redacted values got drill placeholders
}

type l4Volume struct {
	Name     string // rf-drill- volume name
	Index    int
	Subject  mapping.Subject
	DumpPath string // path inside the snapshot to stream
	SubDir   string // extraction subdir inside the volume ("" = root)

	snapshotID   string
	snapshotTime time.Time // when that snapshot was taken (closure report)
	dropped      bool      // single-file source; cannot become a volume
	secretFile   bool      // the source is one secret file, copied instead of mounted
	content      []byte    // that file's content, nil when the snapshot lacks it
}

func (v *l4Volume) UtilPath() string { return fmt.Sprintf("/restore/v%d", v.Index) }

type l4Plan struct {
	Containers []l4Container
	Volumes    []*l4Volume
	mounts     map[string]map[string]string // stack name → dest → volume name
	Notes      []string
	unmapped   []closure.Mount    // mounts no confirmed mapping covers (closure report)
	lostData   map[string]lostDir // by the name of the server

	secretFiles []*l4SecretFile
}

func (p *l4Plan) describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d containers, %d volumes to restore", len(p.Containers), len(p.Volumes))
	for _, ct := range p.Containers {
		fmt.Fprintf(&b, "\n  %s (%s)", ct.Name, ct.imageRef())
	}
	for _, v := range p.Volumes {
		fmt.Fprintf(&b, "\n  %s ⇐ snapshot path %s", v.Name, v.DumpPath)
	}
	return b.String()
}

func (p *l4Plan) volume(name string) *l4Volume {
	for _, v := range p.Volumes {
		if v.Name == name {
			return v
		}
	}
	return nil
}

// restoredDataDir reports whether the data directory of a postgres
// container came back from a snapshot. Without a known directory, any
// restored mount in the usual place counts.
func (p *l4Plan) restoredDataDir(ct l4Container) bool {
	if _, lost := p.lostData[ct.Name]; lost {
		return false
	}
	if dir := ct.pgDataDir(); dir != "" {
		return p.restoredAt(ct, dir)
	}
	for dest, volName := range p.mounts[ct.Name] {
		if strings.HasPrefix(dest, "/var/lib/postgresql") {
			if v := p.volume(volName); v != nil && !v.dropped {
				return true
			}
		}
	}
	return false
}

// restoredOtherDataDir reports whether the data directory of a non-postgres
// database came back from a snapshot. The mount closest to the directory
// decides: a restored parent does not count below an unmapped volume.
func (p *l4Plan) restoredOtherDataDir(ct l4Container) bool {
	if _, lost := p.lostData[ct.Name]; lost {
		return false
	}
	base := imageBase(ct.Image)
	for engine, dirs := range otherDBDataDirs {
		if !strings.Contains(base, engine) {
			continue
		}
		if dir := ct.mysqlDataDir(); ct.mysqlFlavor() != "" && dir != "" {
			dirs = []string{dir}
		}
		for _, dir := range dirs {
			if p.restoredAt(ct, dir) {
				return true
			}
		}
	}
	return false
}

// restoredAt reports whether a restored volume holds the directory.
func (p *l4Plan) restoredAt(ct l4Container, dir string) bool {
	v := p.volume(p.mounts[ct.Name][ct.mountOf(dir)])
	return v != nil && !v.dropped
}

// restoredServerData reports whether the data directory of a database
// server came back from a snapshot.
func (p *l4Plan) restoredServerData(ct l4Container) bool {
	if ct.isPostgres() {
		return p.restoredDataDir(ct)
	}
	return p.restoredOtherDataDir(ct)
}

// dumpServer returns the container L4 loads the dump into, nil without one.
// A dump of unknown origin goes to postgres when the stack runs one. A
// MariaDB or MySQL dump goes to a server of its own engine if there is one,
// and among several to the one whose data was not restored.
func (p *l4Plan) dumpServer(dump *dumpCandidate) (*l4Container, error) {
	if dump == nil {
		return nil, nil
	}
	var servers, sameEngine, fresh []*l4Container
	for i := range p.Containers {
		ct := &p.Containers[i]
		if ct.isPostgres() && (dump.engine == "" || dump.engine == "postgres") {
			return ct, nil
		}
		if dump.engine != "postgres" && ct.relaxesMySQLAuth() {
			servers = append(servers, ct)
			if ct.mysqlFlavor() == dump.engine {
				sameEngine = append(sameEngine, ct)
			}
		}
	}
	if len(sameEngine) > 0 {
		servers = sameEngine
	}
	for _, ct := range servers {
		if !p.restoredServerData(*ct) {
			fresh = append(fresh, ct)
		}
	}
	switch {
	case len(servers) == 0:
		return nil, nil
	case len(fresh) == 0:
		return servers[0], nil
	case len(fresh) > 1:
		return nil, failf(FailRestore, "database dump %s was not restored: %s and %s could both take it", dump.path, fresh[0].Name, fresh[1].Name)
	}
	return fresh[0], nil
}

// runsEngine reports whether the stack has a server that dumps of the engine
// are made for. MariaDB and MySQL count as one.
func (p *l4Plan) runsEngine(engine string) bool {
	return slices.ContainsFunc(p.Containers, func(ct l4Container) bool {
		if engine == "postgres" {
			return ct.isPostgres()
		}
		return ct.mysqlFlavor() != ""
	})
}

// unappliedDump judges a dump that no container received. It
// returns the evidence note, and a failure when the data the dump stands for
// is missing: a database server without its data directory, or no volume at all.
func unappliedDump(plan *l4Plan, dump *dumpCandidate) (string, error) {
	var engines []string
	hasServer := false
	for _, ct := range plan.Containers {
		if !ct.isDatabase() {
			continue
		}
		hasServer = hasServer || ct.isPostgres() || ct.isDurableOtherDB()
		if plan.restoredServerData(ct) {
			return fmt.Sprintf("dump not needed: the data directory of %s was restored from a snapshot", ct.Name), nil
		}
		engines = append(engines, fmt.Sprintf("%s (%s)", ct.Name, imageBase(ct.Image)))
	}
	missing := "database data directory"
	if !hasServer {
		if slices.ContainsFunc(plan.Volumes, func(v *l4Volume) bool { return !v.dropped }) {
			return "dump not applied: the stack runs no database server to apply it to", nil
		}
		missing = "volume"
	}
	server := "database server L4 can load it into"
	switch dump.engine {
	case "postgres":
		server = "postgres container to apply it to"
	case "mariadb", "mysql":
		server = "MariaDB or MySQL server, started the official image's way, to apply it to"
	}
	reason := "the stack has no " + server
	if len(engines) > 0 {
		reason += ", it runs " + strings.Join(engines, ", ")
	}
	return "a database dump is mapped but " + reason + "; dump not applied",
		failf(FailRestore, "database dump %s was not restored: %s, and no %s was restored from a snapshot",
			dump.path, reason, missing)
}

// initialisesDataDir reports whether the container is a database server
// that creates its data directory in the drill. The fresh directory belongs to
// the image, so another uid could not take it over. ct carries the
// resolved entrypoint and command.
func (p *l4Plan) initialisesDataDir(ct l4Container) bool {
	return (ct.relaxesDBAuth() || ct.relaxesMySQLAuth()) && !p.restoredServerData(ct)
}

type l4ContainerAttrs struct {
	Name            string   `json:"name"`
	Image           string   `json:"image"`
	RepoDigest      string   `json:"repo_digest"`
	State           string   `json:"state"`
	RestartPolicy   string   `json:"restart_policy"`
	Env             []string `json:"env"`
	ImageEnv        []string `json:"image_env"`
	ComposeService  string   `json:"compose_service"`
	Entrypoint      []string `json:"entrypoint"`
	Cmd             []string `json:"cmd"`
	User            string   `json:"user"`
	HasHealthcheck  bool     `json:"has_healthcheck"`
	HealthcheckTest string   `json:"healthcheck_test"`
	Mounts          []struct {
		Type        string `json:"type"`
		Name        string `json:"name"`
		Source      string `json:"source"`
		Destination string `json:"destination"`
		RW          bool   `json:"rw"`
	} `json:"mounts"`
	Ports []struct {
		Proto         string `json:"proto"`
		ContainerPort int    `json:"container_port"`
		HostPort      int    `json:"host_port"`
		Random        bool   `json:"random"`
	} `json:"ports"`
}

// buildL4Plan turns observed members + confirmed mappings into a
// concrete resurrection: which containers boot in which order, which
// mounts get a fresh drill volume restored from which snapshot path.
func buildL4Plan(base string, members []store.Entity, deps map[string][]string, subjects []mapping.Subject, orderHint []string) (*l4Plan, error) {
	plan := &l4Plan{mounts: map[string]map[string]string{}}
	idToName := map[string]string{}
	nameToID := map[string]string{}
	var containers []l4Container

	for _, m := range members {
		if m.Kind != "Container" || m.DeletedAt != nil {
			continue
		}
		var attrs l4ContainerAttrs
		if err := json.Unmarshal(m.Attrs, &attrs); err != nil {
			plan.Notes = append(plan.Notes, fmt.Sprintf("container %s: attrs unreadable, skipped", m.NaturalKey))
			continue
		}
		name := attrs.ComposeService
		if name == "" {
			name = attrs.Name
		}
		if name == "" {
			continue
		}
		idToName[m.ID] = name
		if _, dup := nameToID[name]; !dup {
			nameToID[name] = m.ID
		}

		ct := l4Container{
			Name:       name,
			Alias:      attrs.Name,
			Image:      attrs.Image,
			RepoDigest: attrs.RepoDigest,
			User:       attrs.User,
		}
		ct.Env, ct.Placeholder = resolveEnv(withoutImageEnv(attrs.Env, attrs.ImageEnv))
		var redacted bool
		if ct.Entrypoint, redacted = resolveArgs(attrs.Entrypoint); redacted {
			ct.Placeholder = append(ct.Placeholder, "(entrypoint)")
		}
		if ct.Cmd, redacted = resolveArgs(attrs.Cmd); redacted {
			ct.Placeholder = append(ct.Placeholder, "(cmd)")
		}
		if attrs.HasHealthcheck && strings.HasPrefix(attrs.HealthcheckTest, "CMD-SHELL ") {
			test, redacted := resolveArgs([]string{strings.TrimPrefix(attrs.HealthcheckTest, "CMD-SHELL ")})
			ct.HealthTest = []string{"CMD-SHELL", test[0]}
			if redacted {
				ct.Placeholder = append(ct.Placeholder, "(healthcheck)")
			}
		}
		if len(ct.Placeholder) > 0 {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"%s: redacted secrets in %s replaced with drill placeholders; a real restore needs these from your password manager",
				name, strings.Join(ct.Placeholder, ", ")))
		}
		portSet := map[int]bool{}
		for _, p := range attrs.Ports {
			if p.Proto != "" && p.Proto != "tcp" {
				continue
			}
			if p.ContainerPort > 0 && !portSet[p.ContainerPort] {
				portSet[p.ContainerPort] = true
				ct.Ports = append(ct.Ports, p.ContainerPort)
			}
			if p.HostPort > 0 || p.Random {
				ct.Published = append(ct.Published, p.ContainerPort)
			}
		}
		sort.Ints(ct.Ports)
		ct.MayFinish = mayFinish(attrs.State, attrs.RestartPolicy, ct.Published)
		for _, mnt := range attrs.Mounts {
			if (mnt.Type != "volume" && mnt.Type != "bind") || mnt.Destination == "" {
				continue
			}
			ct.Mounts = append(ct.Mounts, l4Mount{
				Source: mnt.Source, VolKey: mnt.Name, Dest: mnt.Destination, RO: !mnt.RW,
			})
		}
		containers = append(containers, ct)
	}
	if len(containers) == 0 {
		return nil, failf(FailInternal, "service has no live containers to resurrect")
	}

	for i := range containers {
		if server := workerOf(containers[i], containers); server != "" {
			plan.Notes = append(plan.Notes, fmt.Sprintf(
				"%s: runs another command from the image of %s, which publishes the port; checked as a process, not on a port",
				containers[i].Name, server))
			containers[i].Ports, containers[i].Worker = nil, true
		}
	}
	for i := range containers {
		for _, depID := range deps[nameToID[containers[i].Name]] {
			if dep, ok := idToName[depID]; ok && dep != containers[i].Name {
				containers[i].DependsOn = append(containers[i].DependsOn, dep)
			}
		}
		sort.Strings(containers[i].DependsOn)
	}

	// One drill volume per distinct data source, shared across the
	// containers that shared it in production.
	plan.secretFiles = findSecretFiles(containers)
	volByKey := map[string]*l4Volume{}
	for i := range containers {
		ct := &containers[i]
		for _, mnt := range ct.Mounts {
			isSecret := plan.secretFile(ct.Name, mnt.Dest) != nil
			subj, dumpPath, subDir, ok := coveringSubject(mnt.Source, subjects)
			if !ok && isSecret {
				continue // reported with the secret files
			}
			if !ok {
				plan.Notes = append(plan.Notes, fmt.Sprintf(
					"%s: mount %s (%s) has no confirmed backup mapping, starting from image defaults",
					ct.Name, mnt.Dest, mnt.Source))
				plan.unmapped = append(plan.unmapped, closure.Mount{Container: ct.Name, Dest: mnt.Dest, Source: mnt.Source})
				continue
			}
			key := mnt.VolKey
			if key == "" {
				key = mnt.Source
			}
			vol, ok := volByKey[key]
			if !ok {
				vol = &l4Volume{
					Name:  fmt.Sprintf("%s-v%d", base, len(plan.Volumes)),
					Index: len(plan.Volumes), Subject: subj, DumpPath: dumpPath, SubDir: subDir,
					secretFile: isSecret,
				}
				volByKey[key] = vol
				plan.Volumes = append(plan.Volumes, vol)
			}
			if plan.mounts[ct.Name] == nil {
				plan.mounts[ct.Name] = map[string]string{}
			}
			plan.mounts[ct.Name][mnt.Dest] = vol.Name
		}
	}

	plan.markMissingSecretFiles()
	plan.Containers = bootOrder(containers, orderHint)
	return plan, nil
}

// mayFinish reports whether a container may be a one-shot one, which exits
// when its work is done. A container that is always restarted or publishes a
// port is a server, also when its stack was stopped as Refloat observed it.
func mayFinish(state, restartPolicy string, published []int) bool {
	return state != "running" && restartPolicy != "always" && restartPolicy != "unless-stopped" && len(published) == 0
}

// workerOf names the container that ct is a background worker of, or
// "": one of the same image that publishes a port ct only inherits, while
// ct overrides the command and publishes nothing.
func workerOf(ct l4Container, all []l4Container) string {
	if len(ct.Ports) == 0 || len(ct.Published) > 0 || len(ct.Entrypoint)+len(ct.Cmd) == 0 {
		return ""
	}
	for _, other := range all {
		if other.Name == ct.Name || other.imageRef() != ct.imageRef() ||
			(slices.Equal(other.Entrypoint, ct.Entrypoint) && slices.Equal(other.Cmd, ct.Cmd)) {
			continue
		}
		if !slices.ContainsFunc(ct.Ports, func(p int) bool { return !slices.Contains(other.Published, p) }) {
			return other.Name
		}
	}
	return ""
}

// coveringSubject finds a confirmed mapping that covers a mount source.
// The deeper of the two paths becomes the snapshot dump path; when the
// backup covers only a subtree of the mount, the data lands in the
// matching subdirectory of the drill volume.
func coveringSubject(source string, subjects []mapping.Subject) (mapping.Subject, string, string, bool) {
	if source == "" {
		return mapping.Subject{}, "", "", false
	}
	for _, subj := range subjects {
		switch {
		case source == subj.Path:
			return subj, source, "", true
		case strings.HasPrefix(source, subj.Path+"/"):
			return subj, source, "", true
		case strings.HasPrefix(subj.Path, source+"/"):
			return subj, subj.Path, strings.TrimPrefix(subj.Path, source+"/"), true
		}
	}
	return mapping.Subject{}, "", "", false
}

// resolveEnv rebuilds a container's environment from observations.
// The collector's redaction marker becomes the drill placeholder, and
// only the marker, so a DSN keeps its user, host and database
// (postgres://app:[REDACTED]@db/app becomes
// postgres://app:rf-drill-placeholder@db/app). The real secrets were
// never stored, which is the point; the evidence records which
// variables need the password manager at real restore time. PATH and
// HOME stay with the image.
func resolveEnv(raw []string) (env []string, placeholders []string) {
	for _, kv := range raw {
		k, v, _ := strings.Cut(kv, "=")
		if k == "PATH" || k == "HOME" {
			continue
		}
		if strings.Contains(v, secret.Redacted) {
			env = append(env, k+"="+strings.ReplaceAll(v, secret.Redacted, l4Placeholder))
			placeholders = append(placeholders, k)
		} else {
			env = append(env, kv)
		}
	}
	sort.Strings(env)
	sort.Strings(placeholders)
	return env, placeholders
}

// withoutImageEnv drops the variables whose value comes from the image:
// the drill runs the same image, which sets them again.
func withoutImageEnv(raw, imageEnv []string) []string {
	return slices.DeleteFunc(slices.Clone(raw), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return slices.Contains(imageEnv, name)
	})
}

// resolveArgs applies the same marker substitution to an observed
// entrypoint, command or healthcheck, and reports whether any token
// carried a redacted secret.
func resolveArgs(argv []string) ([]string, bool) {
	if len(argv) == 0 {
		return argv, false
	}
	out := make([]string, len(argv))
	redacted := false
	for i, tok := range argv {
		if strings.Contains(tok, secret.Redacted) {
			redacted = true
		}
		out[i] = strings.ReplaceAll(tok, secret.Redacted, l4Placeholder)
	}
	return out, redacted
}

// bootOrder is a deterministic topological sort over depends_on, with
// probe-spec restore order breaking ties (databases before apps).
func bootOrder(containers []l4Container, orderHint []string) []l4Container {
	rank := func(ct l4Container) int {
		for i, tok := range orderHint {
			if strings.Contains(ct.Name, tok) || strings.Contains(imageBase(ct.Image), tok) {
				return i
			}
		}
		return len(orderHint)
	}
	byName := map[string]int{}
	for i, ct := range containers {
		byName[ct.Name] = i
	}
	indegree := map[string]int{}
	dependents := map[string][]string{}
	for _, ct := range containers {
		for _, dep := range ct.DependsOn {
			if _, ok := byName[dep]; ok {
				indegree[ct.Name]++
				dependents[dep] = append(dependents[dep], ct.Name)
			}
		}
	}

	var order []l4Container
	done := map[string]bool{}
	for len(order) < len(containers) {
		var next string
		bestRank := int(^uint(0) >> 1)
		for _, ct := range containers {
			if done[ct.Name] || indegree[ct.Name] > 0 {
				continue
			}
			r := rank(ct)
			if next == "" || r < bestRank || (r == bestRank && ct.Name < next) {
				next, bestRank = ct.Name, r
			}
		}
		if next == "" { // dependency cycle: append the rest, stable
			var rest []string
			for _, ct := range containers {
				if !done[ct.Name] {
					rest = append(rest, ct.Name)
				}
			}
			sort.Strings(rest)
			for _, name := range rest {
				done[name] = true
				order = append(order, containers[byName[name]])
			}
			break
		}
		done[next] = true
		order = append(order, containers[byName[next]])
		for _, dep := range dependents[next] {
			indegree[dep]--
		}
	}
	return order
}

func imageBase(image string) string {
	base := image
	if i := strings.IndexAny(base, "@"); i >= 0 {
		base = base[:i]
	}
	if i := strings.LastIndex(base, ":"); i > strings.LastIndex(base, "/") {
		base = base[:i]
	}
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	return strings.ToLower(base)
}

func (ct l4Container) imageRef() string {
	if ct.RepoDigest != "" {
		return ct.RepoDigest
	}
	return ct.Image
}

// otherDBEngines are image-name fragments of data stores that are not
// postgres. A service merely *named* like a database ("db") running one
// of these must never receive a postgres dump or postgres checks.
var otherDBEngines = []string{
	"mariadb", "mysql", "percona", "mongo", "redis", "valkey", "keydb",
	"dragonfly", "memcached", "couchdb", "influxdb", "clickhouse",
	"cockroach", "neo4j",
}

// otherDBDataDirs lists, per otherDBEngines fragment, where the common
// images (official, Bitnami, LinuxServer) keep their databases. Key-value
// caches are left out: their data never stands in for a database dump.
var otherDBDataDirs = map[string][]string{
	"mariadb":    {"/var/lib/mysql", "/bitnami/mariadb/data", "/config/databases"},
	"mysql":      {"/var/lib/mysql", "/bitnami/mysql/data"},
	"percona":    {"/var/lib/mysql"},
	"mongo":      {"/data/db", "/bitnami/mongodb/data/db"},
	"couchdb":    {"/opt/couchdb/data", "/bitnami/couchdb/data"},
	"influxdb":   {"/var/lib/influxdb", "/var/lib/influxdb2", "/var/lib/influxdb3", "/bitnami/influxdb/data"},
	"clickhouse": {"/var/lib/clickhouse", "/bitnami/clickhouse/data"},
	"cockroach":  {"/cockroach/cockroach-data"},
	"neo4j":      {"/data", "/bitnami/neo4j/data"},
}

// isDatabase reports whether the container is a data store.
func (ct l4Container) isDatabase() bool {
	base := imageBase(ct.Image)
	return ct.isPostgres() || slices.ContainsFunc(otherDBEngines, func(engine string) bool {
		return strings.Contains(base, engine)
	})
}

// isDurableOtherDB reports whether the container is a non-postgres database
// server that keeps its data on disk, as opposed to a key-value cache.
func (ct l4Container) isDurableOtherDB() bool {
	base := imageBase(ct.Image)
	for engine := range otherDBDataDirs {
		if strings.Contains(base, engine) {
			return true
		}
	}
	return false
}

// isPostgres matches by image first, then by conventional service name
// for custom postgres builds (Immich's pgvecto-rs image runs as
// "database"), unless the image is a known other engine.
func (ct l4Container) isPostgres() bool {
	base := imageBase(ct.Image)
	if strings.Contains(base, "postgres") {
		return true
	}
	for _, engine := range otherDBEngines {
		if strings.Contains(base, engine) {
			return false
		}
	}
	switch strings.ToLower(ct.Name) {
	case "db", "database", "postgres", "postgresql", "pg":
		return true
	}
	return false
}

// relaxesDBAuth reports whether L4 starts this container on the drill
// pg_hba.conf: a postgres server launched the official image's way
// (docker-entrypoint.sh, or a wrapper named like it, running
// "postgres" or bare server flags). Tools built on a postgres image
// (dump sidecars, exporters) keep their own entrypoint and are left alone.
func (ct l4Container) relaxesDBAuth() bool {
	if !ct.isPostgres() {
		return false
	}
	if len(ct.Entrypoint) > 0 && !strings.HasSuffix(path.Base(ct.Entrypoint[0]), "docker-entrypoint.sh") {
		return false
	}
	// An exporter takes flags too: only a known entrypoint tells them apart.
	if ct.hasBareFlags() {
		return len(ct.Entrypoint) > 0
	}
	return len(ct.Cmd) == 0 || ct.Cmd[0] == "postgres"
}

// hasBareFlags reports whether the command starts with a flag, which the
// official entrypoint passes to "postgres".
func (ct l4Container) hasBareFlags() bool {
	return len(ct.Cmd) > 0 && strings.HasPrefix(ct.Cmd[0], "-")
}

// withImageDefaults returns a postgres, MariaDB or MySQL container with the
// image's entrypoint and command filled in where relaxesDBAuth and
// relaxesMySQLAuth need them: no entrypoint is recorded and, on postgres,
// the command is empty or only flags.
func (ct l4Container) withImageDefaults(ctx context.Context, docker *DockerRunner) (l4Container, error) {
	if len(ct.Entrypoint) > 0 {
		return ct, nil
	}
	if ct.mysqlFlavor() == "" && (!ct.isPostgres() || (len(ct.Cmd) > 0 && !ct.hasBareFlags())) {
		return ct, nil
	}
	entrypoint, cmd, err := docker.ImageDefaults(ctx, ct.imageRef())
	if err != nil {
		return ct, err
	}
	ct.Entrypoint = entrypoint
	if len(ct.Cmd) == 0 {
		ct.Cmd = cmd
	}
	return ct, nil
}

// drillHBAArchive packs drillHBAConf for CopyTarTo at "/": the rf-drill
// directory and the file, root-owned and world-readable. Without a
// gateway to reject it refuses, since the host could then log in.
func drillHBAArchive(gateways []netip.Addr) ([]byte, error) {
	if len(gateways) == 0 {
		return nil, fmt.Errorf("drill network has no gateway address to reject")
	}
	drillHBA := drillHBAConf(gateways)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	name := strings.TrimPrefix(drillHBAPath, "/")
	if err := tw.WriteHeader(&tar.Header{Name: path.Dir(name) + "/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		return nil, err
	}
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(drillHBA))}); err != nil {
		return nil, err
	}
	if _, err := tw.Write([]byte(drillHBA)); err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// pgUser and pgDB mirror the official image's rules: POSTGRES_DB
// defaults to POSTGRES_USER, which defaults to postgres. Placeholdered
// (secret) values are unusable for identity and fall through.
func (ct l4Container) pgUser() string {
	if v := ct.envValue("POSTGRES_USER"); v != "" && v != l4Placeholder {
		return v
	}
	return "postgres"
}

func (ct l4Container) pgDB() string {
	if v := ct.envValue("POSTGRES_DB"); v != "" && v != l4Placeholder {
		return v
	}
	return ct.pgUser()
}

func (ct l4Container) envValue(name string) string {
	for _, kv := range ct.Env {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			return v
		}
	}
	return ""
}

// spec builds the guarded container spec for one stack member.
func (ct l4Container) spec(base, network string, plan *l4Plan) ContainerSpec {
	spec := ContainerSpec{
		Name:       base + "-" + sanitizeName(ct.Name),
		Image:      ct.imageRef(),
		Env:        ct.Env,
		Entrypoint: ct.Entrypoint,
		Cmd:        ct.Cmd,
		User:       ct.User,
		Network:    network,
		HealthTest: ct.HealthTest,
	}
	// A relaxed postgres server reads the drill pg_hba.conf, which runL4
	// copies in before start, and logs each login. Copy the command:
	// never alias ct.Cmd.
	if ct.relaxesDBAuth() {
		cmd := append([]string(nil), ct.Cmd...)
		if len(cmd) == 0 {
			cmd = []string{"postgres"}
		}
		cmd = append(cmd, "-c", "hba_file="+drillHBAPath)
		spec.Cmd = append(cmd, drillLogFlags...)
	}
	if ct.relaxesMySQLAuth() {
		spec.Cmd, spec.Env = ct.mysqlServerCmd(), ct.mysqlServerEnv()
	}
	// Original names stay resolvable: restored configs reference their
	// dependencies by compose service or container name.
	spec.Aliases = append(spec.Aliases, ct.Name)
	if ct.Alias != "" && ct.Alias != ct.Name {
		spec.Aliases = append(spec.Aliases, ct.Alias)
	}
	dests := make([]string, 0, len(plan.mounts[ct.Name]))
	for dest := range plan.mounts[ct.Name] {
		dests = append(dests, dest)
	}
	sort.Strings(dests)
	for _, dest := range dests {
		volName := plan.mounts[ct.Name][dest]
		if v := plan.volume(volName); v == nil || v.dropped {
			continue
		}
		ro := false
		for _, mnt := range ct.Mounts {
			if mnt.Dest == dest {
				ro = mnt.RO
			}
		}
		spec.Mounts = append(spec.Mounts, VolumeMount{Volume: volName, Dest: dest, RO: ro})
	}
	return spec
}

var nameSanitizer = regexp.MustCompile(`[^a-zA-Z0-9_.-]`)

func sanitizeName(name string) string {
	s := nameSanitizer.ReplaceAllString(name, "-")
	if s == "" {
		s = "svc"
	}
	return s
}

func specOrder(spec *probe.Spec) []string {
	if spec == nil {
		return nil
	}
	return spec.Restore.Order
}

// memberDependencies maps member entity id → ids it DEPENDS_ON via
// observed compose labels (the same edges composegen trusts).
func (e *Engine) memberDependencies(members []store.Entity) (map[string][]string, error) {
	out := map[string][]string{}
	for _, m := range members {
		if m.Kind != "Container" || m.DeletedAt != nil {
			continue
		}
		edges, err := e.st.ListEdges(store.EdgeFilter{EntityID: m.ID})
		if err != nil {
			return nil, err
		}
		for _, ed := range edges {
			if ed.Kind == "DEPENDS_ON" && ed.RuleID == "docker.compose.depends_on" && ed.Src == m.ID {
				out[m.ID] = append(out[m.ID], ed.Dst)
			}
		}
	}
	return out, nil
}

// --- restore --------------------------------------------------------------

// resolveRestores picks the newest covering snapshot per volume and
// pre-sniffs each dump path: a directory dumps as a tar stream, a
// single file does not, and a file cannot back a volume mount, so
// those are dropped (with their mounts) before docker is touched.
func (e *Engine) resolveRestores(ctx context.Context, plan *l4Plan, rc *runContext) error {
	for _, vol := range plan.Volumes {
		snap, err := e.chooseSnapshot(rc, vol.Subject)
		if err != nil {
			return failf(FailSnapshotMissing, "no snapshot covers %s: %v", vol.Subject.Path, err)
		}
		snapID := snap.id
		vol.snapshotID, vol.snapshotTime = snapID, snap.time

		row, err := e.st.BackupRepoByID(vol.Subject.RepoID)
		if err != nil || row == nil {
			return failf(FailInternal, "repo %s not found", vol.Subject.RepoID)
		}
		runner, err := rc.tools.Open(row.Kind)
		if err != nil {
			return failf(FailInternal, "%v", err)
		}
		repo, err := e.openRepo(*row, rc.evidence)
		if err != nil {
			return failf(FailRepoUnreachable, "credentials: %v", err)
		}
		head, err := runner.DumpHead(ctx, *repo, snapID, vol.DumpPath, 512)
		if vol.secretFile && (err != nil || !isTarHeader(head)) {
			vol.dropped = true
			if vol.content, err = readSecretFile(ctx, runner, *repo, snapID, vol.DumpPath); err != nil {
				return failf(FailRestore, "read %s from snapshot %s: %v", vol.DumpPath, snapID, err)
			}
			continue
		}
		if err != nil {
			return failf(FailRestore, "read %s from snapshot %s: %v", vol.DumpPath, snapID, err)
		}
		if !isTarHeader(head) {
			vol.dropped = true
			rc.evidence.Step("restore", "snapshot path is not a restorable directory (single file, or empty): a volume cannot replace it; image defaults apply",
				vol.DumpPath, nil)
		}
	}
	plan.markMissingSecretFiles()
	return nil
}

// isTarHeader sniffs the ustar magic at offset 257 (present in both
// ustar and PAX archives, which is what every backup tool dumps a directory as).
func isTarHeader(head []byte) bool {
	return len(head) >= 262 && string(head[257:262]) == "ustar"
}

// restoreVolumes streams each volume's data out of its snapshot into
// the drill volume: the tool's dump (a tar of the directory) → prefix
// rewrite + quota guard → daemon-side extraction with uid/gid intact.
func (e *Engine) restoreVolumes(ctx context.Context, docker *DockerRunner, utilID string, plan *l4Plan, rc *runContext) error {
	quota := rc.budgets.MaxScratchMB * 1024 * 1024
	var totalBytes int64
	restoreStart := time.Now()
	restored := 0
	for _, vol := range plan.Volumes {
		if vol.dropped {
			continue
		}
		row, err := e.st.BackupRepoByID(vol.Subject.RepoID)
		if err != nil || row == nil {
			return failf(FailInternal, "repo %s not found", vol.Subject.RepoID)
		}
		runner, err := rc.tools.Open(row.Kind)
		if err != nil {
			return failf(FailInternal, "%v", err)
		}
		repo, err := e.openRepo(*row, rc.evidence)
		if err != nil {
			return failf(FailRepoUnreachable, "credentials: %v", err)
		}

		dest := vol.UtilPath()
		if vol.SubDir != "" {
			dest = path.Join(dest, vol.SubDir)
			if out, code, err := docker.Exec(ctx, utilID, []string{"mkdir", "-p", dest}, nil, nil); err != nil || code != 0 {
				return failf(FailRestore, "prepare %s: %v %s", dest, err, out)
			}
		}

		stream, wait, err := runner.DumpStream(ctx, *repo, vol.snapshotID, vol.DumpPath)
		if err != nil {
			return failf(FailRestore, "open restore stream for %s: %v", vol.DumpPath, err)
		}
		prefix := strings.TrimPrefix(vol.DumpPath, "/")
		rewritten, counted := tarRewrite(stream, prefix, quota-totalBytes)
		copyErr := docker.CopyTarTo(ctx, utilID, dest, rewritten)
		stream.Close()
		streamErr := wait()
		totalBytes += counted.n()

		detail := fmt.Sprintf("restore snapshot %s path %s into %s", shortSnap(vol.snapshotID), vol.DumpPath, vol.Name)
		outcome := fmt.Sprintf("%s extracted", humanBytes(counted.n()))
		if copyErr != nil || streamErr != nil {
			rc.evidence.Step("restore", detail, outcome, firstErr(copyErr, streamErr))
			if ctx.Err() != nil {
				return failf(FailBudget, "budget exceeded during restore")
			}
			if counted.overQuota() {
				return failf(FailBudget, "restore of %s exceeds the scratch quota (%d MB)", vol.DumpPath, rc.budgets.MaxScratchMB)
			}
			return failf(FailRestore, "restore %s: %v %v", vol.DumpPath, copyErr, streamErr)
		}
		if err := restoreRootMeta(ctx, docker, utilID, dest, counted.root, func() (*backup.DirMeta, error) {
			if s, ok := runner.(backup.DirStater); ok {
				return s.DirMeta(ctx, *repo, vol.snapshotID, vol.DumpPath)
			}
			return nil, nil
		}); err != nil {
			rc.evidence.Step("restore", detail, outcome, err)
			return failf(FailRestore, "restore the owner of %s: %v", vol.DumpPath, err)
		}
		rc.evidence.Step("restore", detail, outcome, nil)
		restored++
	}
	rc.metrics["volumes_restored"] = restored
	rc.metrics["bytes_restored"] = totalBytes
	rc.metrics["restore_ms"] = time.Since(restoreStart).Milliseconds()
	return nil
}

// restoreRootMeta gives the restored directory itself its owner and
// mode, from the archive's entry for it, else from stat.
func restoreRootMeta(ctx context.Context, docker *DockerRunner, utilID, dest string, meta *backup.DirMeta, stat func() (*backup.DirMeta, error)) error {
	if meta == nil {
		var err error
		if meta, err = stat(); err != nil || meta == nil {
			return err
		}
	}
	for _, argv := range [][]string{
		{"chown", fmt.Sprintf("%d:%d", meta.UID, meta.GID), dest},
		{"chmod", fmt.Sprintf("%04o", meta.Mode), dest},
	} {
		if out, code, err := docker.Exec(ctx, utilID, argv, nil, nil); err != nil || code != 0 {
			return fmt.Errorf("%s: exit %d %v %s", argv[0], code, err, strings.TrimSpace(out))
		}
	}
	return nil
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// tarCounter tracks rewritten bytes, quota state and the root entry
// across the pipe.
type tarCounter struct {
	bytes int64
	over  bool
	root  *backup.DirMeta // the restored directory's own entry, if the archive has one
}

func (c *tarCounter) n() int64        { return c.bytes }
func (c *tarCounter) overQuota() bool { return c.over }

// tarRewrite re-roots a dumped directory archive: entry names lose the
// snapshot path prefix so the directory's contents land at the volume
// root. Entries outside the prefix or escaping it are dropped; the
// quota aborts the stream rather than filling the disk.
func tarRewrite(src io.Reader, prefix string, quota int64) (io.Reader, *tarCounter) {
	counter := &tarCounter{}
	strip := func(raw string) (string, bool) {
		name := strings.TrimPrefix(path.Clean("/"+raw), "/")
		if prefix == "" {
			return name, name != ""
		}
		rel, ok := strings.CutPrefix(name, prefix+"/")
		if !ok || rel == "" || rel == ".." || strings.HasPrefix(rel, "../") {
			return "", false
		}
		return rel, true
	}
	pr, pw := io.Pipe()
	go func() {
		tr := tar.NewReader(src)
		tw := tar.NewWriter(pw)
		err := func() error {
			for {
				hdr, err := tr.Next()
				if err == io.EOF {
					return tw.Close()
				}
				if err != nil {
					return fmt.Errorf("read restore stream: %w", err)
				}
				if hdr.Typeflag == tar.TypeDir && strings.Trim(path.Clean("/"+hdr.Name), "/") == prefix {
					counter.root = &backup.DirMeta{UID: hdr.Uid, GID: hdr.Gid, Mode: uint32(hdr.Mode) & 0o7777}
				}
				rel, ok := strip(hdr.Name)
				if !ok {
					continue // outside the restored directory
				}
				if counter.bytes += hdr.Size; quota > 0 && counter.bytes > quota {
					counter.over = true
					return fmt.Errorf("scratch quota exceeded")
				}
				hdr.Name = rel
				if hdr.Typeflag == tar.TypeDir {
					hdr.Name += "/"
				}
				// Hard links name their target by archive path; it moves
				// with the same re-rooting.
				if hdr.Typeflag == tar.TypeLink {
					if target, ok := strip(hdr.Linkname); ok {
						hdr.Linkname = target
					}
				}
				if err := tw.WriteHeader(hdr); err != nil {
					return err
				}
				if _, err := io.Copy(tw, tr); err != nil {
					return err
				}
			}
		}()
		pw.CloseWithError(err)
	}()
	return pr, counter
}

// ensureL4Images pulls every pinned image the plan needs. Containers
// observed without a digest may use an image that the runner's engine has
// under the tag: drills never pull by tag.
func (e *Engine) ensureL4Images(ctx context.Context, docker *DockerRunner, plan *l4Plan, utilityImage string, rc *runContext) error {
	if err := docker.EnsureImage(ctx, utilityImage); err != nil {
		return failf(FailStart, "pull utility image: %v", err)
	}
	seen := map[string]bool{utilityImage: true}
	for _, ct := range plan.Containers {
		ref := ct.imageRef()
		if ref == "" {
			return failf(FailStart, "%s: no image reference observed", ct.Name)
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		if strings.Contains(ref, "@sha256:") {
			if err := docker.EnsureImage(ctx, ref); err != nil {
				return failf(FailStart, "pull %s for %s: %v", ref, ct.Name, err)
			}
			continue
		}
		if !docker.ImagePresent(ctx, ref) {
			return failf(FailStart,
				"%s: no digest observed, and image %s is not present on %s: load it there under this tag, drills never pull by tag", ct.Name, ref, docker.engine())
		}
		rc.evidence.Step("image", "no digest observed; using the image by tag", fmt.Sprintf("%s: %s, present on %s", ct.Name, ref, docker.engine()), nil)
	}
	return nil
}

// waitL4Ready blocks until one readiness signal fires: the matched
// probe spec's ready check, the container's healthcheck, its ports (see
// portSurvey.ready), or (for portless helpers) simply staying up. A one-shot
// container is ready once it has exited with code 0. A database server
// must have finished its image's init phase as well, and a MariaDB or
// MySQL server its init-file.
func (e *Engine) waitL4Ready(ctx context.Context, docker *DockerRunner, utilID string, ct l4Container, ctID string, spec *probe.Spec) error {
	timeout := cmp.Or(e.readyTimeout, l4ReadyTimeout)
	var ready *probe.ReadyCheck
	if spec != nil && spec.Restore.Ready != nil && ct.matches(spec) {
		ready = spec.Restore.Ready
		if ready.HTTP != nil && ready.HTTP.Timeout != "" {
			if d, err := time.ParseDuration(ready.HTTP.Timeout); err == nil && d > 0 {
				timeout = d
			}
		}
	}
	ct, err := ct.withImageDefaults(ctx, docker)
	if err != nil {
		return fmt.Errorf("inspect image: %w", err)
	}
	serverUp := func() bool { return true }
	pending := ""
	switch {
	case ct.relaxesDBAuth():
		serverUp = func() bool { return lastingPostgresUp(ctx, docker, ctID) }
		pending = "the postgres image's init phase did not give way to its final server"
	case ct.relaxesMySQLAuth():
		serverUp = func() bool { return mysqlServerUp(ctx, docker, ctID, ct.mysqlFlavor()) }
		pending = "the server did not finish the drill's init-file"
	}
	initPhase := false
	deadline := time.Now().Add(timeout)
	began := time.Now()
	pendingPorts := ""
	var answered time.Time // when a port other than SSH first answered

	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Each round starts from a fresh inspect: it also tells us
		// whether a healthcheck exists at all (observed or image-baked).
		state, health, err := docker.ContainerState(ctx, ctID)
		if err != nil {
			return err
		}
		if state == "exited" || state == "dead" {
			if ct.completed(ctx, docker, ctID, state) {
				return nil
			}
			return fmt.Errorf("container %s", describeStop(ctx, docker, ctID, state))
		}
		signalled := false
		switch {
		case ready != nil && ready.HTTP != nil:
			status, _, err := httpProbe(ctx, docker, utilID, ct.Name, ct.Ports[0], ready.HTTP.Path)
			signalled = err == nil && status == ready.HTTP.ExpectStatus
		case ready != nil && ready.TCP != nil:
			signalled = tcpProbe(ctx, docker, utilID, ct.Name, ready.TCP.Port)
		case health != "":
			signalled = health == "healthy"
		case len(ct.Ports) > 0 && ct.isDatabase():
			signalled = tcpProbe(ctx, docker, utilID, ct.Name, ct.probePort(ctx, docker, ctID))
		case len(ct.Ports) > 0:
			s := surveyPorts(ctx, docker, utilID, ct)
			if answered.IsZero() && (s.HTTP != 0 || len(s.TCP) > 0) {
				answered = time.Now()
			}
			signalled = s.ready(ct.Published, time.Since(answered))
			if !signalled {
				pendingPorts = s.pending()
			}
		default:
			// No signal to probe: staying up for a few seconds is the bar.
			signalled = state == "running" && time.Since(began) > 3*time.Second
		}
		if signalled {
			if serverUp() {
				return nil
			}
			initPhase = true
		}
		time.Sleep(2 * time.Second)
	}
	if initPhase {
		return fmt.Errorf("not ready within %s: %s", timeout, pending)
	}
	if pendingPorts != "" {
		pendingPorts = ": " + pendingPorts
	}
	return fmt.Errorf("not ready within %s%s (%s)", timeout, pendingPorts, lastLogLines(ctx, docker, ctID))
}

// lastingPostgresUp reports whether the container's final postgres server
// accepts connections, as opposed to the temporary one of the init phase.
func lastingPostgresUp(ctx context.Context, docker *DockerRunner, ctID string) bool {
	// Read process 1 before the pid file: a final server seen here has had
	// time to write its own.
	comm, code, err := docker.Exec(ctx, ctID, []string{"cat", "/proc/1/comm"}, nil, nil)
	if err != nil || code != 0 {
		return false
	}
	pidFile, err := readPostmasterPID(ctx, docker, ctID)
	if err != nil {
		return false
	}
	return isLastingPostgres(strings.TrimSpace(comm), pidFile)
}

// postmasterPIDScript prints the postmaster.pid of the server process $1. The
// server works in its data directory; until it does, $PGDATA is the best guess.
const postmasterPIDScript = `dir=$PGDATA
[ -f "/proc/$1/cwd/PG_VERSION" ] && dir=/proc/$1/cwd
cat "$dir/postmaster.pid"`

// readPostmasterPID returns the content of the postmaster.pid that a running
// postgres server keeps in its data directory, empty when there is none.
func readPostmasterPID(ctx context.Context, docker *DockerRunner, ctID string) (string, error) {
	// cat fails when a process ends while it reads: what it printed is enough.
	status, _, err := docker.Exec(ctx, ctID, []string{"sh", "-c", "cat /proc/[0-9]*/status"}, nil, nil)
	if err != nil {
		return "", err
	}
	// Only the server's own user may follow /proc/PID/cwd: root in a
	// container lacks the capability to do it for another user.
	pid, user := postgresServerProcess(status)
	pidFile, code, err := docker.ExecAs(ctx, ctID, user, []string{"sh", "-c", postmasterPIDScript, "sh", pid}, nil, nil)
	if err != nil || code != 0 {
		return "", err
	}
	return pidFile, nil
}

// postgresServerProcess finds the postgres server in the concatenated
// /proc/PID/status files of a container, and returns its process ID and its
// "uid:gid". Both are empty when no server runs.
func postgresServerProcess(status string) (pid, user string) {
	type process struct{ name, pid, parent, uid, gid string }
	var procs []process
	names := map[string]string{} // process ID -> name
	for line := range strings.SplitSeq(status, "\n") {
		key, value, _ := strings.Cut(line, ":")
		if key == "Name" {
			procs = append(procs, process{name: strings.TrimSpace(value)})
			continue
		}
		fields := strings.Fields(value)
		if len(procs) == 0 || len(fields) == 0 {
			continue
		}
		p := &procs[len(procs)-1]
		switch key {
		case "Pid":
			p.pid = fields[0]
			names[p.pid] = p.name
		case "PPid":
			p.parent = fields[0]
		case "Uid":
			p.uid = fields[0]
		case "Gid":
			p.gid = fields[0]
		}
	}
	for _, p := range procs {
		// The server's children carry its name too.
		if p.name == "postgres" && names[p.parent] != "postgres" && p.uid != "" && p.gid != "" {
			return p.pid, p.uid + ":" + p.gid
		}
	}
	return "", ""
}

// postmasterLine returns line n of a postmaster.pid, counted from 1, empty
// when the file is shorter.
func postmasterLine(pidFile string, n int) string {
	lines := strings.Split(pidFile, "\n")
	if n > len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[n-1])
}

// postmasterPort returns the port on line 4 of a postmaster.pid, 0 when
// there is none.
func postmasterPort(pidFile string) int {
	port, err := strconv.ParseUint(postmasterLine(pidFile, 4), 10, 16)
	if err != nil {
		return 0
	}
	return int(port)
}

// postmasterHost returns what a client in the server's container passes as
// host: the first socket directory (line 5 of postmaster.pid), or the first
// listen address (line 6) of a server without a socket. It is empty when the
// file has neither.
func postmasterHost(pidFile string) string {
	dir := postmasterLine(pidFile, 5)
	switch {
	case strings.HasPrefix(dir, "/"), strings.HasPrefix(dir, "@"): // @ marks an abstract socket
		return dir
	case dir != "": // relative to the data directory
		return path.Join(postmasterLine(pidFile, 2), dir)
	}
	switch addr := postmasterLine(pidFile, 6); addr {
	case "*", "0.0.0.0":
		return "127.0.0.1"
	case "::":
		return "::1"
	default:
		return addr
	}
}

// execPGClient runs a postgres client program inside a database container,
// on the port and the socket its server listens on. Without a postmaster.pid
// the client keeps its own defaults.
func execPGClient(ctx context.Context, docker *DockerRunner, ctID string, cmd []string, stdin io.Reader, env []string) (string, int, error) {
	pidFile, err := readPostmasterPID(ctx, docker, ctID)
	if err != nil {
		return "", -1, err
	}
	if port := postmasterPort(pidFile); port > 0 {
		env = append(slices.Clone(env), "PGPORT="+strconv.Itoa(port))
	}
	if host := postmasterHost(pidFile); host != "" {
		env = append(slices.Clone(env), "PGHOST="+host)
	}
	return docker.Exec(ctx, ctID, cmd, stdin, env)
}

// probePort returns the port on which the drill expects a container with
// observed ports to answer: a postgres server's own port when known, since
// its image exposes 5432 wherever it listens.
func (ct l4Container) probePort(ctx context.Context, docker *DockerRunner, ctID string) int {
	if ct.isPostgres() {
		if pidFile, err := readPostmasterPID(ctx, docker, ctID); err == nil {
			if port := postmasterPort(pidFile); port > 0 {
				return port
			}
		}
	}
	return ct.Ports[0]
}

// isLastingPostgres decides from the name of process 1 and the content of
// postmaster.pid, empty when there is none. The entrypoint execs the final
// server; under a wrapper that does not, a listen address tells it from the
// temporary server, which has only a unix socket.
func isLastingPostgres(comm, pidFile string) bool {
	// Line 6 is the listen address, line 8 the status (PostgreSQL 10 and
	// later).
	if status := postmasterLine(pidFile, 8); status == "starting" || status == "stopping" {
		return false
	}
	return comm == "postgres" || postmasterLine(pidFile, 6) != ""
}

// applyDump streams the newest mapped database dump into the stack's
// own database container: the L3 machinery pointed at the resurrected
// stack instead of a scratch sandbox.
func (e *Engine) applyDump(ctx context.Context, docker *DockerRunner, ctID string, ct l4Container, dump *dumpCandidate, repo *backup.Repo, rc *runContext) error {
	user, db := ct.pgUser(), ct.pgDB()
	if err := waitPostgresReady(ctx, docker, ctID, user, db, 90*time.Second); err != nil {
		return failf(FailStart, "database in %s not ready for dump restore: %v", ct.Name, err)
	}
	restoreStart := time.Now()
	stream, wait, err := dump.tool.DumpStream(ctx, *repo, dump.snapshotID, dump.path)
	if err != nil {
		return failf(FailRestore, "open dump stream: %v", err)
	}
	restoreCmd := dump.restoreCommand(user, db)
	out, exitCode, execErr := execPGClient(ctx, docker, ctID, restoreCmd, stream, []string{"PGPASSWORD=" + l4Placeholder})
	stream.Close()
	streamErr := wait()
	rc.metrics["dump_restore_ms"] = time.Since(restoreStart).Milliseconds()
	rc.metrics["dump_file"] = dump.path
	rc.metrics["dump_format"] = dump.format

	rc.evidence.Step("dump",
		fmt.Sprintf("stream %s (%s, %s) into %s via %s", path.Base(dump.path), dump.format, humanBytes(dump.size), ct.Name, strings.Join(restoreCmd, " ")),
		out, execErr)
	if execErr != nil || streamErr != nil || exitCode != 0 {
		if ctx.Err() != nil {
			return failf(FailBudget, "budget exceeded during dump restore")
		}
		return dumpError(exitCode, out, execErr, streamErr)
	}
	return nil
}

// applyMySQLDump loads the newest mapped dump into the stack's own fresh
// MariaDB or MySQL server, then restarts it so that the init-file covers
// the accounts the dump brought.
func (e *Engine) applyMySQLDump(ctx context.Context, docker *DockerRunner, ctID string, plan *l4Plan, ct l4Container, dump *dumpCandidate, repo *backup.Repo, rc *runContext) error {
	flavor := ct.mysqlFlavor()
	// An option file can move the data directory, which only the server knows.
	dir, code, err := execMySQLClient(ctx, docker, ctID, flavor, []string{"-Nse", "SELECT @@datadir"}, nil)
	if err != nil || code != 0 {
		return failf(FailRestore, "read the data directory of %s: %v (%s)", ct.Name, err, mysqlClientError(dir))
	}
	_, lost := plan.lostData[ct.Name]
	if dir = path.Clean(strings.TrimSpace(dir)); !lost && plan.restoredAt(ct, dir) {
		return failf(FailRestore, "database dump %s was not loaded: %s keeps its data in %s, which was restored from a snapshot", dump.path, ct.Name, dir)
	}
	db, err := ct.mysqlDatabase(func(file string) (string, error) {
		out, code, err := docker.Exec(ctx, ctID, []string{"cat", file}, nil, nil)
		if err == nil && code != 0 {
			err = fmt.Errorf("cannot read %s in %s", file, ct.Name)
		}
		return out, err
	})
	if err != nil {
		return failf(FailRestore, "%v", err)
	}
	restoreStart := time.Now()
	stream, wait, err := dump.tool.DumpStream(ctx, *repo, dump.snapshotID, dump.path)
	if err != nil {
		return failf(FailRestore, "open dump stream: %v", err)
	}
	args := mysqlImportArgs(db)
	var out string
	exitCode := -1
	reader, readErr := newMySQLDumpReader(stream)
	if readErr == nil {
		out, exitCode, err = execMySQLClient(ctx, docker, ctID, flavor, args, reader)
		readErr = reader.Verify()
	}
	stream.Close()
	streamErr := wait()
	rc.metrics["dump_restore_ms"] = time.Since(restoreStart).Milliseconds()
	rc.metrics["dump_file"] = dump.path
	rc.metrics["dump_format"] = dump.format

	// A client that stops at an SQL error leaves the stream unread: its own
	// message comes first.
	var failure error
	switch {
	case err != nil:
		failure = err
	case exitCode > 0:
		clientError := mysqlClientError(out)
		failure = fmt.Errorf("the client stopped with exit code %d: %s%s", exitCode, clientError, ct.unnamedDatabaseHint(clientError))
	default:
		failure = firstErr(readErr, streamErr)
	}
	rc.evidence.Step("dump",
		fmt.Sprintf("stream %s (%s, %s) into %s via %s %s", path.Base(dump.path), dump.format, humanBytes(dump.size), ct.Name, mysqlClient(flavor), strings.Join(args, " ")),
		"", failure)
	if failure != nil {
		if ctx.Err() != nil {
			return failf(FailBudget, "budget exceeded during dump restore")
		}
		return failf(FailRestore, "dump restore failed: %v", failure)
	}
	if !reader.CompletenessKnown() {
		rc.evidence.Step("dump", "the dump has no header or end line, so a dump cut between two statements would go unnoticed", "", nil)
	}

	err = relaxMySQLAfterDump(ctx, docker, ctID, flavor)
	rc.evidence.Step("auth", ct.Name+": restarted so that the accounts from the dump accept the drill placeholder too", "", err)
	if err != nil {
		if ctx.Err() != nil {
			return failf(FailBudget, "budget exceeded while restarting %s", ct.Name)
		}
		return failf(FailStart, "%s did not come back after the dump: %v", ct.Name, err)
	}
	return nil
}

// runL4Checks verifies the resurrected stack answers: probe-spec HTTP,
// TCP, and SQL checks when a spec matches, generic per-container
// signals otherwise.
func (e *Engine) runL4Checks(ctx context.Context, docker *DockerRunner, utilID string, plan *l4Plan, started map[string]string, spec *probe.Spec, rc *runContext) error {
	var pg *l4Container
	for i := range plan.Containers {
		if plan.Containers[i].isPostgres() {
			pg = &plan.Containers[i]
			break
		}
	}

	if spec == nil || !specChecksStack(plan, spec, pg != nil) {
		reason := "no probe spec matches this service"
		if spec != nil {
			reason = fmt.Sprintf("probe spec %s has no check that this stack can run", spec.Metadata.Name)
		}
		rc.evidence.Step("checks", reason+"; generic checks only", "", nil)
		return e.genericL4Checks(ctx, docker, utilID, plan, started, pg, rc)
	}

	// The spec's endpoint checks target the container the spec matched.
	target, _ := specTarget(plan, spec)

	type checkResult struct {
		Name string `json:"name"`
		OK   bool   `json:"ok"`
	}
	var results []checkResult
	failures := 0
	hasSQL := false
	if err := e.countMySQLServers(ctx, docker, plan, started, rc); err != nil {
		return err
	}
	for _, check := range spec.Checks {
		switch {
		case check.SQL != nil:
			hasSQL = true // handled in one batch below
			continue
		case check.HTTP != nil:
			if len(target.Ports) == 0 {
				rc.evidence.Step("check:"+check.Name, "GET "+check.HTTP.Path+" on "+target.Name, "no TCP port is known", fmt.Errorf("check failed"))
				failures++
				results = append(results, checkResult{Name: check.Name})
				continue
			}
			port := target.Ports[0]
			status, out, err := httpProbe(ctx, docker, utilID, target.Name, port, check.HTTP.Path)
			ok := err == nil && status == check.HTTP.ExpectStatus
			detail := fmt.Sprintf("GET http://%s:%d%s expect %d", target.Name, port, check.HTTP.Path, check.HTTP.ExpectStatus)
			outcome := fmt.Sprintf("status %d", status)
			if err != nil {
				outcome = docker.clip(out, 200)
			}
			var stepErr error
			if !ok {
				stepErr = fmt.Errorf("check failed")
				failures++
			}
			rc.evidence.Step("check:"+check.Name, detail, outcome, stepErr)
			results = append(results, checkResult{Name: check.Name, OK: ok})
		case check.TCP != nil:
			ok := tcpProbe(ctx, docker, utilID, target.Name, check.TCP.Port)
			var stepErr error
			if !ok {
				stepErr = fmt.Errorf("check failed")
				failures++
			}
			rc.evidence.Step("check:"+check.Name, fmt.Sprintf("tcp connect %s:%d", target.Name, check.TCP.Port), fmt.Sprintf("open=%v", ok), stepErr)
			results = append(results, checkResult{Name: check.Name, OK: ok})
		}
	}
	rc.metrics["spec"] = spec.Metadata.Name
	rc.metrics["endpoint_checks"] = results

	if hasSQL {
		if pg == nil {
			rc.evidence.Step("checks", "spec has SQL checks but the stack has no postgres container; skipped", "", nil)
			hasSQL = false
		} else if err := e.runSpecSQLChecks(ctx, rc, docker, started[pg.Name], pg.pgUser(), l4Placeholder); err != nil {
			if spec.Success != "any" || failures == len(results) {
				return err
			}
		}
	}

	if len(results) > 0 {
		if spec.Success == "any" {
			if failures == len(results) && !hasSQL {
				return failf(FailProbe, "probe spec %s: no endpoint check passed against the resurrected stack", spec.Metadata.Name)
			}
		} else if failures > 0 {
			return failf(FailProbe, "probe spec %s: %d of %d endpoint checks failed against the resurrected stack", spec.Metadata.Name, failures, len(results))
		}
	}
	recordEvidence(rc, []containerEvidence{{Container: target.Name, Kind: evidenceProbe, Detail: "spec " + spec.Metadata.Name}})
	return nil
}

// genericL4Checks is the degraded-mode verification when no spec
// matches (design doc, "Probe library"): every container must satisfy
// its own best signal.
func (e *Engine) genericL4Checks(ctx context.Context, docker *DockerRunner, utilID string, plan *l4Plan, started map[string]string, pg *l4Container, rc *runContext) error {
	var checks []containerEvidence
	for _, ct := range plan.Containers {
		state, health, err := docker.ContainerState(ctx, started[ct.Name])
		if err != nil {
			return failf(FailInternal, "inspect %s: %v", ct.Name, err)
		}
		found := containerEvidence{Container: ct.Name, database: ct.isDatabase()}
		switch {
		case ct.completed(ctx, docker, started[ct.Name], state):
			rc.evidence.Step("check:"+ct.Name, "process state", "finished with exit code 0", nil)
			found.Kind, found.Detail = evidenceProcess, "finished with exit code 0"
		case state != "running":
			if stop := stoppedDuringCheck(ctx, docker, ct, started[ct.Name], rc); stop != nil {
				return stop
			}
		case health != "":
			if health != "healthy" {
				rc.evidence.Step("check:"+ct.Name, "healthcheck", health, fmt.Errorf("check failed"))
				return failf(FailProbe, "%s reports %s", ct.Name, health)
			}
			rc.evidence.Step("check:"+ct.Name, "healthcheck", "healthy", nil)
			found.Kind = evidenceHealthcheck
		case len(ct.Ports) > 0 && ct.isDatabase():
			port := ct.probePort(ctx, docker, started[ct.Name])
			if !tcpProbe(ctx, docker, utilID, ct.Name, port) {
				rc.evidence.Step("check:"+ct.Name, fmt.Sprintf("tcp connect %s:%d", ct.Name, port), "closed", fmt.Errorf("check failed"))
				return failf(FailProbe, "%s does not answer on port %d", ct.Name, port)
			}
			rc.evidence.Step("check:"+ct.Name, fmt.Sprintf("tcp connect %s:%d", ct.Name, port), "open", nil)
			found.Kind, found.Detail = evidencePort, fmt.Sprintf("port %d", port)
		case len(ct.Ports) > 0:
			if found, err = e.checkPorts(ctx, docker, utilID, ct, started[ct.Name], rc); err != nil {
				return err
			}
		default:
			rc.evidence.Step("check:"+ct.Name, "process state", state, nil)
			found.Kind = evidenceProcess
		}
		if ct.relaxesMySQLAuth() || (pg != nil && ct.Name == pg.Name) {
			found.Kind, found.Detail = evidenceTables, ""
		}
		checks = append(checks, found)
	}
	// With a database in the stack, restored tables are the minimum bar.
	if pg != nil {
		tables, err := countRestoredTables(ctx, docker, started[pg.Name], pg.pgUser(), l4Placeholder)
		rc.metrics["tables_found"] = tables
		if err != nil {
			return failf(FailProbe, "count restored tables: %v", err)
		}
		rc.evidence.Step("check:tables", "generic check: user tables present", fmt.Sprintf("%d tables", tables), nil)
		if tables == 0 {
			return failf(FailProbe, "database restored but no user tables exist")
		}
	}
	if err := e.countMySQLServers(ctx, docker, plan, started, rc); err != nil {
		return err
	}
	recordEvidence(rc, checks)
	return nil
}

// countMySQLServers fails when a MariaDB or MySQL server of the stack holds
// no user table.
func (e *Engine) countMySQLServers(ctx context.Context, docker *DockerRunner, plan *l4Plan, started map[string]string, rc *runContext) error {
	for _, ct := range plan.Containers {
		if !ct.relaxesMySQLAuth() {
			continue
		}
		tables, err := countMySQLTables(ctx, docker, started[ct.Name], ct.mysqlFlavor())
		if err != nil {
			return failf(FailProbe, "count restored tables: %v", err)
		}
		found, _ := rc.metrics["tables_found"].(int)
		rc.metrics["tables_found"] = found + tables
		rc.evidence.Step("check:tables", ct.Name+": user tables present", fmt.Sprintf("%d tables", tables), nil)
		if tables == 0 {
			return failf(FailProbe, "%s runs but holds no user tables", ct.Name)
		}
	}
	return nil
}

// checkNoServerError fails when the app speaks HTTP and keeps answering
// with server errors. Any other answer passes: a login page, a redirect
// or a 404 on / says the app is up.
func (e *Engine) checkNoServerError(ctx context.Context, docker *DockerRunner, utilID string, ct l4Container, ctID string, port int, rc *runContext) error {
	deadline := time.Now().Add(e.serverErrorGrace)
	for {
		status, _, err := httpProbe(ctx, docker, utilID, ct.Name, port, "/")
		title := fmt.Sprintf("GET http://%s:%d/", ct.Name, port)
		if err == nil && status < 500 {
			rc.evidence.Step("check:"+ct.Name, title, fmt.Sprintf("HTTP %d", status), nil)
			return nil
		}
		if stop := stoppedDuringCheck(ctx, docker, ct, ctID, rc); stop != nil {
			return stop
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			rc.evidence.Step("check:"+ct.Name, title, fmt.Sprintf("HTTP %d", status), fmt.Errorf("check failed"))
			if err != nil {
				return failf(FailProbe, "%s stopped answering HTTP on port %d", ct.Name, port)
			}
			hint := ""
			if len(ct.Placeholder) > 0 {
				hint = "; the drill ran it with placeholder secrets, which can cause this"
			}
			return failf(FailProbe, "%s answers HTTP %d on port %d%s", ct.Name, status, port, hint)
		}
		time.Sleep(2 * time.Second)
	}
}

var httpStatusRe = regexp.MustCompile(`HTTP/[0-9.]+ (\d{3})`)

// httpProbe fetches a URL from inside the sandbox via the utility
// container's wget and reports the last HTTP status seen.
func httpProbe(ctx context.Context, docker *DockerRunner, utilID, host string, port int, urlPath string) (int, string, error) {
	if !strings.HasPrefix(urlPath, "/") {
		urlPath = "/" + urlPath
	}
	url := fmt.Sprintf("http://%s:%d%s", host, port, urlPath)
	out, _, err := docker.Exec(ctx, utilID, []string{"wget", "-q", "-S", "-T", "5", "-O", "/dev/null", url}, nil, nil)
	matches := httpStatusRe.FindAllStringSubmatch(out, -1)
	if len(matches) == 0 {
		if err == nil {
			err = fmt.Errorf("no HTTP status in response")
		}
		return 0, out, err
	}
	status, _ := strconv.Atoi(matches[len(matches)-1][1])
	return status, out, nil
}

// tcpProbe reports whether host:port accepts connections, checked from
// inside the sandbox network.
func tcpProbe(ctx context.Context, docker *DockerRunner, utilID, host string, port int) bool {
	_, code, err := docker.Exec(ctx, utilID, []string{"nc", "-z", "-w", "2", host, strconv.Itoa(port)}, nil, nil)
	return err == nil && code == 0
}

// captureLogs stores each started container's log tail in the evidence
// bundle: the first thing anyone needs when a resurrection fails.
func (e *Engine) captureLogs(docker *DockerRunner, plan *l4Plan, started map[string]string, rc *runContext) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, ct := range plan.Containers {
		id, ok := started[ct.Name]
		if !ok {
			continue
		}
		var tail string
		if relaxed, _ := rc.metrics["db_auth_relaxed"].([]string); ct.isPostgres() && slices.Contains(relaxed, ct.Name) {
			tail = docker.postgresLogTail(ctx, id)
		} else {
			tail = docker.LogsTail(ctx, id, "80")
		}
		if tail == "" {
			continue
		}
		_ = rc.evidence.Artifact("logs-"+sanitizeName(ct.Name)+".txt", []byte(tail))
	}
}

// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/probe"
)

// DefaultPostgresImage is the pinned utility engine for L3 (multi-arch
// index digest, resolved 2026-07-19; override via settings drill.l3).
const DefaultPostgresImage = "docker.io/library/postgres:16-alpine@sha256:57c72fd2a128e416c7fcc499958864df5301e940bca0a56f58fddf30ffc07777"

// dumpExtensions are the artifact names recognized as database dumps
// (design doc, "Collectors"; db-dumps: naming patterns first, magic
// bytes second).
var dumpExtensions = []string{".sql", ".sql.gz", ".dump", ".pgdump", ".pg_dump", ".backup"}

// bakExtension names dumps and many other files: one is taken for a dump
// only when its first bytes say so.
const bakExtension = ".bak"

// maxBakReads bounds how many .bak files a drill opens in search of a dump.
const maxBakReads = 20

// runL3 proves the newest database dump actually restores: an ephemeral
// digest-pinned postgres on an egress-denied network, the dump streamed
// from the repository straight into psql/pg_restore (never touching
// disk outside the sandbox), then probe-spec SQL checks plus a generic
// tables-exist check. Wall time is the measured RTO for the data layer.
func (e *Engine) runL3(ctx context.Context, rc *runContext) error {
	subjects, err := e.confirmedSubjects(rc.service.ID)
	if err != nil {
		return failf(FailInternal, "resolve mappings: %v", err)
	}
	if len(subjects) == 0 {
		return failf(FailSnapshotMissing, "service %s has no confirmed backup mapping", rc.service.Name)
	}
	// Find the newest dump artifact across mapped snapshots.
	dump, repo, err := e.findNewestDump(ctx, subjects, rc, func(engine string) bool { return engine == "postgres" })
	if err != nil {
		return err
	}

	docker, err := e.drillDockerFor(rc.drill.Runner)
	if err != nil {
		return failf(FailStart, "drill docker runner: %v", err)
	}
	defer docker.Close()

	image := DefaultPostgresImage
	var l3cfg struct {
		PostgresImage string `json:"postgres_image,omitempty"`
	}
	if _, err := e.st.GetSetting("drill.l3", &l3cfg); err == nil && l3cfg.PostgresImage != "" {
		image = l3cfg.PostgresImage
	}
	if err := docker.EnsureImage(ctx, image); err != nil {
		return failf(FailStart, "pull postgres image: %v", err)
	}
	rc.evidence.Step("image", "ensure digest-pinned postgres", image, nil)

	base := sandboxBase(3, rc.drill.ID)
	netName, volName, ctName := base+"-net", base+"-pgdata", base+"-pg"

	pgPassword := randomHex(16)
	rc.evidence.AddSecret(pgPassword)

	if err := clearSandbox(ctx, docker, base, rc); err != nil {
		return err
	}
	if _, err := docker.CreateNetwork(ctx, netName); err != nil {
		return failf(FailStart, "create sandbox network: %v", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = docker.RemoveNetwork(cleanupCtx, netName)
	}()
	if err := docker.CreateVolume(ctx, volName); err != nil {
		return failf(FailStart, "create scratch volume: %v", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = docker.RemoveVolume(cleanupCtx, volName)
	}()

	ctID, err := docker.CreateContainer(ctx, ContainerSpec{
		Name:    ctName,
		Image:   image,
		Env:     []string{"POSTGRES_PASSWORD=" + pgPassword},
		Network: netName,
		Mounts:  []VolumeMount{{Volume: volName, Dest: "/var/lib/postgresql/data"}},
	})
	if err != nil {
		return failf(FailStart, "create postgres container: %v", err)
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = docker.RemoveContainer(cleanupCtx, ctID)
	}()
	if err := docker.StartContainer(ctx, ctID); err != nil {
		return failf(FailStart, "start postgres: %v", err)
	}
	rc.evidence.Step("sandbox", "ephemeral postgres started",
		fmt.Sprintf("container %s on internal network %s (no egress, no published ports)", ctName, netName), nil)

	readyStart := time.Now()
	if err := waitPostgresReady(ctx, docker, ctID, "postgres", "postgres", 90*time.Second); err != nil {
		tail := docker.LogsTail(ctx, ctID, "40")
		rc.evidence.Step("ready", "postgres did not become ready", tail, err)
		return failf(FailStart, "postgres not ready: %v", err)
	}
	readyMS := time.Since(readyStart).Milliseconds()
	rc.metrics["ready_ms"] = readyMS
	rc.evidence.Step("ready", "pg_isready", fmt.Sprintf("ready after %dms", readyMS), nil)

	// Stream the dump from the repository into the sandbox.
	restoreStart := time.Now()
	stream, wait, err := dump.tool.DumpStream(ctx, *repo, dump.snapshotID, dump.path)
	if err != nil {
		return failf(FailRestore, "open dump stream: %v", err)
	}
	restoreCmd := dump.restoreCommand("postgres", "postgres")
	out, exitCode, execErr := docker.Exec(ctx, ctID, restoreCmd, stream, []string{"PGPASSWORD=" + pgPassword})
	stream.Close()
	streamErr := wait()
	restoreMS := time.Since(restoreStart).Milliseconds()
	rc.metrics["restore_ms"] = restoreMS
	rc.metrics["dump_file"] = dump.path
	rc.metrics["dump_format"] = dump.format
	rc.metrics["dump_bytes"] = dump.size

	rc.evidence.Step("restore",
		fmt.Sprintf("stream %s (%s, %s) into %s", path.Base(dump.path), dump.format, humanBytes(dump.size), strings.Join(restoreCmd, " ")),
		out, execErr)
	if execErr != nil || streamErr != nil || exitCode != 0 {
		if ctx.Err() != nil {
			return failf(FailBudget, "budget exceeded during restore")
		}
		return failf(FailRestore, "dump restore failed (exit %d): %v %v", exitCode, execErr, streamErr)
	}

	// Generic integrity: at least one real table must exist somewhere.
	tables, err := countRestoredTables(ctx, docker, ctID, "postgres", pgPassword)
	rc.metrics["tables_found"] = tables
	if err != nil {
		return failf(FailProbe, "count restored tables: %v", err)
	}
	rc.evidence.Step("verify", "generic check: user tables present", fmt.Sprintf("%d tables across restored databases", tables), nil)
	if tables == 0 {
		return failf(FailProbe, "restore completed but no user tables exist: the dump may be empty or not a postgres dump")
	}

	// Probe-spec SQL checks, if a spec matches this service.
	if err := e.runSpecSQLChecks(ctx, rc, docker, ctID, "postgres", pgPassword); err != nil {
		return err
	}
	return nil
}

// dumpSniffBytes is how much of a dump is read to tell its format and the
// engine that wrote it.
const dumpSniffBytes = 4096

type dumpCandidate struct {
	tool       backup.Tool // the tool of the repository holding the dump
	path       string
	snapshotID string
	size       int64
	mtime      time.Time
	format     string // sql | custom | tar, after "gzip " when compressed; gzip is compressed SQL
	engine     string // postgres | mariadb | mysql, "" when unknown
}

func (d dumpCandidate) restoreCommand(user, db string) []string {
	switch d.format {
	case "custom", "tar":
		return []string{"pg_restore", "-U", user, "-d", db, "--no-owner", "--no-acl"}
	case "gzip custom", "gzip tar":
		return []string{"sh", "-c", fmt.Sprintf("gunzip -c | pg_restore -U %s -d %s --no-owner --no-acl", user, db)}
	case "gzip":
		return []string{"sh", "-c", fmt.Sprintf("gunzip -c | psql -q -U %s -d %s", user, db)}
	default:
		return []string{"psql", "-q", "-U", user, "-d", db}
	}
}

// findNewestDump picks the newest dump in the mapped snapshots. Its name
// decides, except for a .bak file: that one must start like a dump of an
// engine that loads accepts.
func (e *Engine) findNewestDump(ctx context.Context, subjects []mapping.Subject, rc *runContext, loads func(engine string) bool) (*dumpCandidate, *backup.Repo, error) {
	type found struct {
		dumpCandidate
		repo *backup.Repo
	}
	var candidates []found
	for _, subj := range subjects {
		row, err := e.st.BackupRepoByID(subj.RepoID)
		if err != nil || row == nil {
			continue
		}
		runner, err := e.toolFor(*row)
		if err != nil {
			return nil, nil, failf(FailInternal, "%v", err)
		}
		repo, err := e.openRepo(*row, rc.evidence)
		if err != nil {
			return nil, nil, failf(FailRepoUnreachable, "credentials: %v", err)
		}
		snap, err := e.chooseSnapshot(rc, subj)
		if err != nil {
			continue
		}
		snapID := snap.id
		entries, err := runner.Ls(ctx, *repo, snapID, 10000)
		if err != nil {
			return nil, nil, failf(FailRepoUnreachable, "%s ls: %v", kindName(*row), err)
		}
		for _, entry := range entries {
			if !isDumpName(entry.Path) && !isBakName(entry.Path) {
				continue
			}
			// A zero-byte "dump" (a cron that touched the file and
			// died) can never restore; never pick it over real data.
			if entry.Size == 0 {
				rc.evidence.Step("discover", "skipping empty dump artifact", entry.Path, nil)
				continue
			}
			candidates = append(candidates, found{repo: repo, dumpCandidate: dumpCandidate{
				tool: runner, path: entry.Path, snapshotID: snapID, size: entry.Size, mtime: entry.MTime}})
		}
	}
	// Equal mtimes happen when dumps were staged with cp;
	// timestamped names sort chronologically, so the
	// lexicographically-later path is the newer dump.
	slices.SortStableFunc(candidates, func(a, b found) int {
		if c := b.mtime.Compare(a.mtime); c != 0 {
			return c
		}
		return strings.Compare(b.path, a.path)
	})

	bakReads := 0
	for i := range candidates {
		best := &candidates[i]
		bak := isBakName(best.path)
		if bak {
			if bakReads++; bakReads > maxBakReads {
				if bakReads == maxBakReads+1 {
					rc.evidence.Step("discover", fmt.Sprintf("ignoring .bak files older than the newest %d", maxBakReads), best.path, nil)
				}
				continue
			}
		}
		head, err := best.tool.DumpHead(ctx, *best.repo, best.snapshotID, best.path, dumpSniffBytes)
		if err != nil {
			if bak && ctx.Err() == nil {
				rc.evidence.Step("discover", "ignoring a .bak file that cannot be read", best.path, err)
				continue
			}
			return nil, nil, failf(FailRestore, "read dump head: %v", err)
		}
		best.format = detectDumpFormat(best.path, head)
		best.engine = sniffDumpEngine(head)
		if bak && (best.engine == "" || !loads(best.engine)) {
			reason := "it does not start like a PostgreSQL, MariaDB or MySQL dump"
			if best.engine != "" {
				reason = "no server in this drill loads a " + best.engine + " dump"
			}
			rc.evidence.Step("discover", "ignoring a .bak file: "+reason, best.path, nil)
			continue
		}
		rc.evidence.Step("discover", "newest dump artifact selected",
			fmt.Sprintf("%s (%s, %s, modified %s)", best.path, best.format, humanBytes(best.size), best.mtime.UTC().Format(time.RFC3339)), nil)
		return &best.dumpCandidate, best.repo, nil
	}
	return nil, nil, failf(FailSnapshotMissing,
		"no database dump artifact (%s, or %s with a dump in it) found in mapped snapshots of service %s",
		strings.Join(dumpExtensions, ", "), bakExtension, rc.service.Name)
}

func isBakName(p string) bool {
	return strings.HasSuffix(strings.ToLower(p), bakExtension)
}

func isDumpName(p string) bool {
	lower := strings.ToLower(p)
	for _, ext := range dumpExtensions {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// detectDumpFormat tells the pg_dump formats apart by their first bytes, and
// whether they are compressed. Anything else is plain SQL.
func detectDumpFormat(name string, head []byte) string {
	_ = name
	format := "sql"
	switch plain := gunzipHead(head); {
	case isPGCustom(plain):
		format = "custom"
	case isPGTar(plain):
		format = "tar"
	}
	switch {
	case !isGzip(head):
		return format
	case format == "sql":
		return "gzip"
	}
	return "gzip " + format
}

func isPGCustom(head []byte) bool { return bytes.HasPrefix(head, []byte("PGDMP")) }

// isPGTar matches pg_dump's tar format, which starts with the file toc.dat.
func isPGTar(head []byte) bool {
	return bytes.HasPrefix(head, []byte("toc.dat\x00")) && isTarHeader(head)
}

// initServerMark is what readyQuery returns from a server that looks like
// the one the official entrypoint runs during its init phase.
const initServerMark = "refloat-init-server"

// readyQuery tells that server by its command line, which always sets the
// port and empties listen_addresses. Any role may read these settings.
const readyQuery = "SELECT CASE WHEN count(*) = 2 THEN '" + initServerMark + "' ELSE 'ready' END FROM pg_settings" +
	" WHERE source = 'command line' AND (name = 'port' OR (name = 'listen_addresses' AND setting = ''))"

// waitPostgresReady returns once the container's lasting server answers a
// query as user on db. The init phase of the official image runs a
// temporary server on the same socket, and stopping it drops its sessions.
func waitPostgresReady(ctx context.Context, docker *DockerRunner, containerID, user, db string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	initServer := false
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// The entrypoint execs the lasting server, which makes it process 1.
		// Read this before the query, so that the answer comes from it.
		comm, code, err := docker.Exec(ctx, containerID, []string{"cat", "/proc/1/comm"}, nil, nil)
		lasting := err == nil && code == 0 && strings.TrimSpace(comm) == "postgres"
		out, code, err := execPGClient(ctx, docker, containerID, []string{"psql", "-U", user, "-d", db, "-tAc", readyQuery}, nil, nil)
		if err == nil && code == 0 {
			// Exec merges stderr into out: a warning may precede the row.
			initServer = !lasting && strings.Contains(out, initServerMark)
			if !initServer {
				return nil
			}
		}
		time.Sleep(2 * time.Second)
	}
	if initServer {
		return fmt.Errorf("not ready within %s: only the temporary server of the image's init phase answered", timeout)
	}
	return fmt.Errorf("not ready within %s", timeout)
}

// countRestoredTables sums user tables across all non-template
// databases (plain dumps land in `postgres`, dumpall recreates its own).
func countRestoredTables(ctx context.Context, docker *DockerRunner, containerID, user, password string) (int, error) {
	out, code, err := execPGClient(ctx, docker, containerID,
		[]string{"psql", "-U", user, "-d", "postgres", "-tAc", "SELECT datname FROM pg_database WHERE NOT datistemplate"},
		nil, []string{"PGPASSWORD=" + password})
	if err != nil || code != 0 {
		return 0, fmt.Errorf("list databases: %v (%s)", err, strings.TrimSpace(out))
	}
	total := 0
	for db := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		db = strings.TrimSpace(db)
		if db == "" {
			continue
		}
		out, code, err := execPGClient(ctx, docker, containerID,
			[]string{"psql", "-U", user, "-d", db, "-tAc",
				"SELECT count(*) FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog','information_schema')"},
			nil, []string{"PGPASSWORD=" + password})
		if err != nil || code != 0 {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(out)); err == nil {
			total += n
		}
	}
	return total, nil
}

// runSpecSQLChecks executes the matched probe spec's SQL checks against
// every restored database, passing when any database satisfies the
// expectation: the design's "key tables non-empty" signal (design doc,
// "Drill engine").
func (e *Engine) runSpecSQLChecks(ctx context.Context, rc *runContext, docker *DockerRunner, containerID, user, password string) error {
	spec := e.matchSpecForService(rc.service.ID)
	if spec == nil {
		rc.evidence.Step("checks", "no probe spec matches this service; generic check only", "", nil)
		return nil
	}
	var sqlChecks []probe.Check
	for _, c := range spec.Checks {
		if c.SQL != nil {
			sqlChecks = append(sqlChecks, c)
		}
	}
	if len(sqlChecks) == 0 {
		rc.evidence.Step("checks", fmt.Sprintf("probe spec %s has no SQL checks", spec.Metadata.Name), "", nil)
		return nil
	}

	out, _, err := execPGClient(ctx, docker, containerID,
		[]string{"psql", "-U", user, "-d", "postgres", "-tAc", "SELECT datname FROM pg_database WHERE NOT datistemplate"},
		nil, []string{"PGPASSWORD=" + password})
	if err != nil {
		return failf(FailProbe, "list databases for spec checks: %v", err)
	}
	var dbs []string
	for db := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if db = strings.TrimSpace(db); db != "" {
			dbs = append(dbs, db)
		}
	}
	sort.Strings(dbs)

	type checkResult struct {
		Name  string `json:"name"`
		OK    bool   `json:"ok"`
		Value *int64 `json:"value,omitempty"`
	}
	var results []checkResult
	failures := 0
	for _, check := range sqlChecks {
		res := checkResult{Name: check.Name}
		for _, db := range dbs {
			out, code, err := execPGClient(ctx, docker, containerID,
				[]string{"psql", "-U", user, "-d", db, "-tAc", check.SQL.Query},
				nil, []string{"PGPASSWORD=" + password})
			if err != nil || code != 0 {
				continue
			}
			val, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
			if err != nil {
				continue
			}
			ok, err := probe.EvalExpect(check.SQL.Expect, val)
			if err != nil {
				continue
			}
			if ok {
				v := val
				res.OK, res.Value = true, &v
				break
			}
			v := val
			res.Value = &v // remember the best-effort observed value
		}
		if !res.OK {
			failures++
		}
		detail := fmt.Sprintf("query %q expect %q", check.SQL.Query, check.SQL.Expect)
		outcome := "not satisfied in any restored database"
		if res.OK {
			outcome = fmt.Sprintf("satisfied (value %d)", *res.Value)
		} else if res.Value != nil {
			outcome = fmt.Sprintf("observed %d, expectation not met", *res.Value)
		}
		var stepErr error
		if !res.OK {
			stepErr = fmt.Errorf("check failed")
		}
		rc.evidence.Step("check:"+check.Name, detail, outcome, stepErr)
		results = append(results, res)
	}
	rc.metrics["spec"] = spec.Metadata.Name
	rc.metrics["checks"] = results

	if spec.Success == "any" {
		if failures == len(results) {
			return failf(FailProbe, "probe spec %s: no SQL check passed on the restored data", spec.Metadata.Name)
		}
		return nil
	}
	if failures > 0 {
		return failf(FailProbe, "probe spec %s: %d of %d SQL checks failed on the restored data; the backup may be fine but incomplete, or the procedure is wrong", spec.Metadata.Name, failures, len(results))
	}
	return nil
}

// matchSpecForService finds the first probe spec matching any member
// container of the service.
func (e *Engine) matchSpecForService(serviceID string) *probe.Spec {
	if e.probes == nil {
		return nil
	}
	members, err := e.st.ServiceMembers(serviceID)
	if err != nil {
		return nil
	}
	for _, m := range members {
		if m.Kind != "Container" {
			continue
		}
		var attrs struct {
			Image          string `json:"image"`
			ComposeService string `json:"compose_service"`
		}
		if err := json.Unmarshal(m.Attrs, &attrs); err != nil {
			continue
		}
		if spec := e.probes.MatchContainer(attrs.Image, attrs.ComposeService); spec != nil {
			return spec
		}
	}
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

// drillLogFlags make a postgres server of the sandbox report every login
// to the container log, whatever its restored postgresql.conf says. The
// line prefix keeps the image's default "time [pid] " and appends the
// SQLSTATE, client host, session id and user for parsePGLogLine.
// log_connections supplies the client's application name, which a refused
// login line does not carry.
var drillLogFlags = []string{
	"-c", "log_line_prefix=%m [%p] rf-drill[%e %h %c %u]rf ",
	"-c", "log_destination=stderr",
	"-c", "logging_collector=off",
	"-c", "log_min_messages=warning",
	"-c", "log_hostname=off",
	"-c", "log_connections=on",
}

const (
	sqlstateSuccess = "00000"
	// sqlstateInvalidAuth covers a role that does not exist, a role
	// without LOGIN and a pg_hba.conf rejection.
	sqlstateInvalidAuth = "28000"

	maxLogLine      = 8 << 10
	maxLogSessions  = 4096
	maxRefusedRoles = 100
	evidenceLines   = 80
)

type pgLogLine struct {
	stamp    string // "time [pid] "
	sqlstate string
	host     string // empty outside client sessions
	session  string
	user     string // a translated "[unknown]" until the startup packet is read
	message  string
}

var pgLogLineRe = regexp.MustCompile(`^([^\[]{0,64}\[\d+\] )rf-drill\[(\S{5}) (\S*) (\S+) (.*?)\]rf (.*)$`)

func parsePGLogLine(line string) (pgLogLine, bool) {
	m := pgLogLineRe.FindStringSubmatch(line)
	if m == nil {
		return pgLogLine{}, false
	}
	return pgLogLine{stamp: m[1], sqlstate: m[2], host: m[3], session: m[4], user: m[5], message: m[6]}, true
}

// fromOtherContainer reports whether the client is neither on the unix
// socket nor on the server's loopback.
func (l pgLogLine) fromOtherContainer() bool {
	return l.host != "" && l.host != "[local]" && l.host != "::1" && !strings.HasPrefix(l.host, "127.")
}

var pgIsreadyRe = regexp.MustCompile(` application_name=pg_isready( |$)`)

// loginScan collects the roles that other containers were refused after
// passing pg_hba.conf, in bounded memory.
type loginScan struct {
	lines   int      // server log lines recognized
	refused []string // distinct role names, in log order

	// Clients by session id. Two generations bound the memory: the older
	// one is dropped whole when the younger one fills up.
	young, old map[string]loginClient
}

type loginClient struct {
	user    string // from the session's latest success line
	isready bool
}

func (s *loginScan) line(raw string) {
	l, ok := parsePGLogLine(raw)
	if !ok {
		return
	}
	s.lines++
	if !l.fromOtherContainer() {
		return
	}
	switch l.sqlstate {
	case sqlstateSuccess:
		if s.young == nil || len(s.young) >= maxLogSessions {
			s.old, s.young = s.young, map[string]loginClient{}
		}
		s.young[l.session] = loginClient{user: l.user, isready: pgIsreadyRe.MatchString(l.message)}
	case sqlstateInvalidAuth:
		c, ok := s.young[l.session]
		if !ok {
			c, ok = s.old[l.session]
		}
		// A success line names the user only once pg_hba.conf let the
		// client through; a client rejected there has none.
		if !ok || c.user != l.user || c.isready {
			return
		}
		if len(s.refused) < maxRefusedRoles && !slices.Contains(s.refused, l.user) {
			s.refused = append(s.refused, l.user)
		}
	}
}

// pgLogCleaner restores the image's default line format and drops client
// lines that report no error (connections, logged statements), with
// their tab-indented continuation lines. Other text passes unchanged.
type pgLogCleaner struct{ dropping bool }

func (c *pgLogCleaner) line(raw string) (string, bool) {
	l, ok := parsePGLogLine(raw)
	if !ok {
		c.dropping = c.dropping && strings.HasPrefix(raw, "\t")
		return raw, !c.dropping
	}
	c.dropping = l.sqlstate == sqlstateSuccess && l.host != ""
	return l.stamp + l.message, !c.dropping
}

// cleanPGLog applies pgLogCleaner to a whole text.
func cleanPGLog(text string) string {
	var out strings.Builder
	cleaner := &pgLogCleaner{}
	for raw := range strings.Lines(text) {
		body, ended := strings.CutSuffix(raw, "\n")
		line, ok := cleaner.line(body)
		if !ok {
			continue
		}
		out.WriteString(line)
		if ended {
			out.WriteByte('\n')
		}
	}
	return out.String()
}

// lineWriter calls emit for each line written to it, cut at maxLogLine.
type lineWriter struct {
	emit func(string)
	buf  []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		chunk, rest, ended := bytes.Cut(p, []byte("\n"))
		w.buf = append(w.buf, chunk[:min(len(chunk), maxLogLine-len(w.buf))]...)
		if ended {
			w.flush()
		}
		p = rest
	}
	return n, nil
}

func (w *lineWriter) flush() {
	w.emit(strings.TrimSuffix(string(w.buf), "\r"))
	w.buf = w.buf[:0]
}

// scanLogs streams a container's whole log, one line at a time, to the
// callback of the stream it was written on.
func (r *DockerRunner) scanLogs(ctx context.Context, containerID string, stdout, stderr func(string)) error {
	rc, err := r.cli.ContainerLogs(ctx, containerID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		return r.explain(err)
	}
	defer rc.Close()
	return scanLogStream(rc, stdout, stderr)
}

func scanLogStream(src io.Reader, stdout, stderr func(string)) error {
	outW, errW := &lineWriter{emit: stdout}, &lineWriter{emit: stderr}
	_, err := stdcopy.StdCopy(outW, errW, src)
	for _, w := range []*lineWriter{outW, errW} {
		if len(w.buf) > 0 {
			w.flush()
		}
	}
	return err
}

// postgresLogTail returns the last lines of a relaxed server's log
// without the drill's instrumentation.
func (r *DockerRunner) postgresLogTail(ctx context.Context, containerID string) string {
	var tail []string
	keep := func() func(string) {
		cleaner := &pgLogCleaner{}
		return func(raw string) {
			if len(raw) == maxLogLine {
				raw = r.scrubbed(raw) // the cut may have split a secret
			}
			line, ok := cleaner.line(raw)
			if !ok {
				return
			}
			if len(tail) == evidenceLines {
				tail = slices.Delete(tail, 0, 1)
			}
			tail = append(tail, line+"\n")
		}
	}
	// A read cut short still leaves lines to show.
	_ = r.scanLogs(ctx, containerID, keep(), keep())
	return r.scrubbed(strings.Join(tail, ""))
}

// checkLoginRoles fails the drill when a container of the stack logs in
// to a restored postgres server with a role that does not exist there:
// the app can keep answering while every query it makes is refused.
// checksErr is the failure of a container's start or of the checks that ran
// before; a missing role explains it and leads its summary.
func (e *Engine) checkLoginRoles(ctx context.Context, docker *DockerRunner, plan *l4Plan, started map[string]string, rc *runContext, checksErr error) error {
	kind := FailProbe
	if checksErr != nil {
		kind = Classify(checksErr)
		if ctx.Err() != nil || (kind != FailProbe && kind != FailStart) {
			return checksErr
		}
	}
	relaxed, _ := rc.metrics["db_auth_relaxed"].([]string)
	for _, ct := range plan.Containers {
		if !ct.isPostgres() || !slices.Contains(relaxed, ct.Name) {
			continue
		}
		missing, err := missingLoginRoles(ctx, docker, started[ct.Name], ct, rc)
		if err != nil {
			if checksErr != nil {
				return checksErr
			}
			if ctx.Err() != nil {
				return failf(FailBudget, "budget exceeded while checking the login roles of %s", ct.Name)
			}
			return err
		}
		if len(missing) == 0 {
			continue
		}
		rc.metrics["db_missing_roles"] = missing
		summary := missingRolesSummary(ct.Name, missing, plan.restoredDataDir(ct))
		if checksErr != nil {
			return failf(kind, "%s (%w)", summary, checksErr)
		}
		return failf(FailProbe, "%s", summary)
	}
	return checksErr
}

func missingRolesSummary(db string, missing []string, dataDir bool) string {
	quoted := make([]string, len(missing))
	for i, role := range missing {
		quoted[i] = fmt.Sprintf("%q", role)
	}
	noun, verb := "role", "does"
	if len(missing) > 1 {
		noun, verb = "roles", "do"
	}
	remedy := "the backup lacks it; " + rolesRemedy
	if dataDir {
		remedy = "the data directory in the backup lacks it; check that the role exists in production and that the backup is recent"
	}
	return fmt.Sprintf("the stack logs in to %s as %s %s, which %s not exist after the restore: %s",
		db, noun, strings.Join(quoted, ", "), verb, remedy)
}

// missingLoginRoles returns the roles that other containers were refused
// and that the live server still does not have.
func missingLoginRoles(ctx context.Context, docker *DockerRunner, ctID string, ct l4Container, rc *runContext) ([]string, error) {
	const step = "check:db-roles"
	detail := fmt.Sprintf("roles the stack logs in to %s with", ct.Name)
	scan := &loginScan{}
	err := docker.scanLogs(ctx, ctID, scan.line, scan.line)
	if err == nil && scan.lines == 0 {
		err = errors.New("no server log line recognized")
	}
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		rc.evidence.Step(step, detail, fmt.Sprintf("not checked: read the server log: %v", err), nil)
		return nil, nil
	}
	// A redacted user name reaches the server as the placeholder, which
	// says nothing about the backup.
	refused := slices.DeleteFunc(scan.refused, func(role string) bool { return strings.Contains(role, l4Placeholder) })
	if len(refused) == 0 {
		rc.evidence.Step(step, detail, "no login refused for a missing role", nil)
		return nil, nil
	}

	roles, named, err := serverRoles(ctx, docker, ctID, ct.pgUser())
	if err != nil {
		rc.evidence.Step(step, detail, fmt.Sprintf("refused: %q", refused), err)
		return nil, failf(FailProbe, "%s refused logins as %q and its roles could not be listed: %v", ct.Name, refused, err)
	}
	missing := slices.DeleteFunc(refused, func(role string) bool { return slices.Contains(roles, role) })
	switch {
	case len(missing) == 0:
		rc.evidence.Step(step, detail, "every refused role exists by now", nil)
	case !named:
		rc.evidence.Step(step, detail, fmt.Sprintf(
			"not decided: %q refused, but PostgreSQL 11 and older do not log whether the client was pg_isready", missing), nil)
		return nil, nil
	default:
		rc.evidence.Step(step, detail, fmt.Sprintf("missing: %q", missing), errors.New("check failed"))
	}
	return missing, nil
}

// serverRoles lists the roles of a live server, and reports whether its
// connection log names the client application (PostgreSQL 12 and later).
func serverRoles(ctx context.Context, docker *DockerRunner, ctID, user string) (roles []string, namesClients bool, err error) {
	const query = `SELECT 'role:' || rolname FROM pg_roles
UNION ALL SELECT 'names-clients' WHERE current_setting('server_version_num')::int >= 120000`
	out, code, err := execPGClient(ctx, docker, ctID, []string{"psql", "-X", "-U", user, "-d", "postgres", "-tAc", query}, nil, nil)
	if err != nil || code != 0 {
		return nil, false, fmt.Errorf("list roles: exit %d: %v (%s)", code, err, docker.clip(strings.TrimSpace(out), 200))
	}
	for line := range strings.SplitSeq(out, "\n") {
		if role, ok := strings.CutPrefix(line, "role:"); ok {
			roles = append(roles, role)
		}
		namesClients = namesClients || line == "names-clients"
	}
	if len(roles) == 0 {
		return nil, false, errors.New("list roles: the server returned none")
	}
	return roles, namesClients, nil
}

// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/secret"
)

// What an L4 pass rests on, strongest first.
const (
	evidenceProbe       = "probe"       // the app's probe spec
	evidenceTables      = "tables"      // user tables counted in a database server
	evidenceHealthcheck = "healthcheck" // the container's own healthcheck
	evidenceHTTP        = "http"        // an HTTP answer below 500
	evidencePort        = "port"        // a TCP port that accepts connections
	evidenceProcess     = "process"     // the process runs, or finished with exit code 0
)

var evidenceOrder = []string{evidenceProbe, evidenceTables, evidenceHealthcheck, evidenceHTTP, evidencePort, evidenceProcess}

var evidenceText = map[string]string{
	evidenceProbe:       "app probe",
	evidenceTables:      "database tables counted",
	evidenceHealthcheck: "healthcheck only",
	evidenceHTTP:        "HTTP answer only",
	evidencePort:        "open port only",
	evidenceProcess:     "running process only",
}

const (
	// l4ReadyTimeout is how long a container gets to become ready.
	l4ReadyTimeout = 180 * time.Second
	// portGrace is how long an open port that is not HTTP waits for the
	// container's closed ports to open.
	portGrace = 20 * time.Second
	// l4Settle is how long the stack must stay up after its checks.
	l4Settle = 5 * time.Second
)

// containerEvidence is what the checks established about one container.
type containerEvidence struct {
	Container string `json:"container"`
	Kind      string `json:"kind"`
	Detail    string `json:"detail,omitempty"`

	database bool
}

// recordEvidence stores in the run's metrics what the checks rest on.
func recordEvidence(rc *runContext, checks []containerEvidence) {
	level, note := weakestEvidence(checks)
	if level == "" {
		return
	}
	rc.metrics["evidence_level"] = level
	rc.metrics["evidence_note"] = note
	rc.metrics["evidence_checks"] = checks
	rc.evidence.Step("evidence", "what the checks rest on", note, nil)
}

// weakestEvidence returns the weakest kind among the stack's apps and a
// line naming the containers it applies to. Databases count only in a stack
// without an app, containers checked as a process only in a stack of those.
func weakestEvidence(checks []containerEvidence) (level, note string) {
	apps := slices.DeleteFunc(slices.Clone(checks), func(c containerEvidence) bool {
		return c.database || c.Kind == evidenceProcess
	})
	if len(apps) == 0 {
		apps = slices.DeleteFunc(slices.Clone(checks), func(c containerEvidence) bool { return c.Kind == evidenceProcess })
	}
	if len(apps) == 0 {
		apps = checks
	}
	if len(apps) == 0 {
		return "", ""
	}
	weakest := 0
	for _, c := range apps {
		weakest = max(weakest, slices.Index(evidenceOrder, c.Kind))
	}
	level = evidenceOrder[weakest]
	var names []string
	for _, c := range apps {
		if c.Kind != level {
			continue
		}
		name := c.Container
		if c.Detail != "" {
			name += " (" + c.Detail + ")"
		}
		names = append(names, name)
	}
	return level, evidenceText[level] + ": " + strings.Join(names, ", ")
}

// specTarget returns the container the spec's endpoint checks run against,
// and whether the spec matched it.
func specTarget(plan *l4Plan, spec *probe.Spec) (l4Container, bool) {
	for _, ct := range plan.Containers {
		if ct.matches(spec) {
			return ct, true
		}
	}
	return plan.Containers[len(plan.Containers)-1], false
}

// matches reports whether the spec describes ct: a worker shares the app's
// image but does not answer the app's checks.
func (ct l4Container) matches(spec *probe.Spec) bool {
	return !ct.Worker && spec.MatchesContainer(ct.Image, ct.Name)
}

// findHTTPPorts makes sure that a port is known for each container the spec
// probes over HTTP. Where none was observed, as on the host network, it uses
// the ports that the image exposes. It fails when the drill cannot pass
// without an answer from a container that has none.
func findHTTPPorts(ctx context.Context, docker *DockerRunner, plan *l4Plan, spec *probe.Spec, rc *runContext) error {
	if spec == nil {
		return nil
	}
	ready := spec.Restore.Ready != nil && spec.Restore.Ready.HTTP != nil
	checks := slices.ContainsFunc(spec.Checks, func(c probe.Check) bool { return c.HTTP != nil })
	target, _ := specTarget(plan, spec)
	for i := range plan.Containers {
		ct := &plan.Containers[i]
		waits, checked := ready && ct.matches(spec), checks && ct.Name == target.Name
		if len(ct.Ports) > 0 || (!waits && !checked) {
			continue
		}
		ports, err := docker.ImagePorts(ctx, ct.imageRef())
		if err != nil {
			return failf(FailStart, "inspect image of %s: %v", ct.Name, err)
		}
		if len(ports) > 0 {
			ct.Ports = ports
			rc.evidence.Step("plan", fmt.Sprintf("%s: no port observed; probed on the port its image exposes", ct.Name), portList(ports), nil)
			continue
		}
		if waits || spec.Success != "any" {
			return failf(FailProbe, "probe spec %s has an HTTP check, but no TCP port is known for %s: "+
				"neither its container nor its image declares one. Unless it uses the network of the host or of another container, "+
				"add the port to expose: in the compose file and recreate it",
				spec.Metadata.Name, ct.Name)
		}
	}
	return nil
}

// specChecksStack reports whether the spec has anything to run against
// this stack: an endpoint check, a readiness check, or SQL with a postgres
// server to run it on.
func specChecksStack(plan *l4Plan, spec *probe.Spec, hasPostgres bool) bool {
	if ready := spec.Restore.Ready; ready != nil && (ready.HTTP != nil || ready.TCP != nil) {
		if _, matched := specTarget(plan, spec); matched {
			return true
		}
	}
	return slices.ContainsFunc(spec.Checks, func(c probe.Check) bool {
		return c.HTTP != nil || c.TCP != nil || (c.SQL != nil && hasPostgres)
	})
}

// portSurvey is what a container's exposed TCP ports answer.
type portSurvey struct {
	HTTP   int   // the port that speaks HTTP, published ones first; 0 = none
	TCP    []int // open, neither HTTP nor SSH
	SSH    []int
	Closed []int
}

// openPortsScript prints the ports, given after the host, that accept a
// connection.
const openPortsScript = `host=$1; shift; for port; do nc -z -w 2 "$host" "$port" && echo "$port"; done`

func surveyPorts(ctx context.Context, docker *DockerRunner, utilID string, ct l4Container) portSurvey {
	var s portSurvey
	ports := slices.Clone(ct.Ports)
	slices.SortStableFunc(ports, func(a, b int) int {
		switch pa, pb := slices.Contains(ct.Published, a), slices.Contains(ct.Published, b); {
		case pa == pb:
			return 0
		case pa:
			return -1
		}
		return 1
	})
	cmd := []string{"sh", "-c", openPortsScript, "sh", ct.Name}
	for _, port := range ports {
		cmd = append(cmd, strconv.Itoa(port))
	}
	out, _, _ := docker.Exec(ctx, utilID, cmd, nil, nil)
	open := strings.Fields(out)
	for _, port := range ports {
		switch {
		case !slices.Contains(open, strconv.Itoa(port)):
			s.Closed = append(s.Closed, port)
		case port == 22:
			s.SSH = append(s.SSH, port)
		case s.HTTP != 0:
			// One HTTP port is enough evidence.
		default:
			if _, _, err := httpProbe(ctx, docker, utilID, ct.Name, port, "/"); err == nil {
				s.HTTP = port
			} else if isSSHGreeting(greeting(ctx, docker, utilID, ct.Name, port)) {
				s.SSH = append(s.SSH, port)
			} else {
				s.TCP = append(s.TCP, port)
			}
		}
	}
	return s
}

// greeting reads what a server sends before the client speaks.
func greeting(ctx context.Context, docker *DockerRunner, utilID, host string, port int) string {
	out, _, _ := docker.Exec(ctx, utilID, []string{"sh", "-c",
		`timeout 2 nc "$1" "$2" </dev/null 2>/dev/null | head -c 64`, "sh", host, strconv.Itoa(port)}, nil, nil)
	return out
}

// isSSHGreeting recognises an SSH server, including OpenSSH's answer to a
// client it penalises for connecting without logging in.
func isSSHGreeting(text string) bool {
	return strings.HasPrefix(text, "SSH-") || strings.HasPrefix(text, "Not allowed at this time")
}

// onlySSH reports whether an SSH server answers while the container's other
// ports are closed, which says nothing about the app behind them.
func (s portSurvey) onlySSH() bool {
	return s.HTTP == 0 && len(s.TCP) == 0 && len(s.SSH) > 0 && len(s.Closed) > 0
}

func (s portSurvey) silent() bool {
	return s.HTTP == 0 && len(s.TCP) == 0 && len(s.SSH) == 0
}

// ready reports whether the ports show an app that finished starting.
// waited is the time since a port other than SSH first answered. An HTTP
// answer is enough, on a published port if one other than SSH is published.
func (s portSurvey) ready(published []int, waited time.Duration) bool {
	if s.silent() || s.onlySSH() {
		return false
	}
	if len(s.Closed) == 0 || waited >= portGrace {
		return true
	}
	app := slices.DeleteFunc(slices.Clone(published), func(p int) bool { return slices.Contains(s.SSH, p) })
	return s.HTTP != 0 && (len(app) == 0 || slices.Contains(app, s.HTTP))
}

// pending says why the ports do not show a started app.
func (s portSurvey) pending() string {
	if s.onlySSH() {
		return fmt.Sprintf("only SSH answers (port %s), port %s stayed closed", portList(s.SSH), portList(s.Closed))
	}
	return fmt.Sprintf("port %s stayed closed", portList(s.Closed))
}

func portList(ports []int) string {
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ", ")
}

// checkPorts verifies a container by its best answering port.
func (e *Engine) checkPorts(ctx context.Context, docker *DockerRunner, utilID string, ct l4Container, ctID string, rc *runContext) (containerEvidence, error) {
	found := containerEvidence{Container: ct.Name}
	s := surveyPorts(ctx, docker, utilID, ct)
	switch {
	case s.silent() || s.onlySSH():
		if stop := stoppedDuringCheck(ctx, docker, ct, ctID, rc); stop != nil {
			return found, stop
		}
		err := failf(FailProbe, "%s does not answer: %s", ct.Name, s.pending())
		rc.evidence.Step("check:"+ct.Name, "ports "+portList(ct.Ports), s.pending(), fmt.Errorf("check failed"))
		return found, err
	case s.HTTP != 0:
		found.Kind, found.Detail = evidenceHTTP, fmt.Sprintf("port %d", s.HTTP)
		return found, e.checkNoServerError(ctx, docker, utilID, ct, ctID, s.HTTP, rc)
	case len(s.TCP) > 0:
		found.Kind, found.Detail = evidencePort, "port "+portList(s.TCP)
	default:
		found.Kind, found.Detail = evidencePort, "SSH port "+portList(s.SSH)
	}
	output := "open, no HTTP answer"
	if len(s.Closed) > 0 {
		output += "; closed: " + portList(s.Closed)
	}
	rc.evidence.Step("check:"+ct.Name, fmt.Sprintf("tcp connect %s, %s", ct.Name, found.Detail), output, nil)
	return found, nil
}

// stoppedDuringCheck returns the failure of a container that is no longer
// running, or nil.
func stoppedDuringCheck(ctx context.Context, docker *DockerRunner, ct l4Container, ctID string, rc *runContext) error {
	state, _, err := docker.ContainerState(ctx, ctID)
	if err != nil || state == "running" {
		return nil
	}
	stop := describeStop(ctx, docker, ctID, state)
	rc.evidence.Step("check:"+ct.Name, "process state", stop, fmt.Errorf("check failed"))
	return failf(FailStart, "%s does not stay up: %s", ct.Name, stop)
}

// completed reports whether ct is a one-shot container that did its work:
// nothing says that it is a server, and it exited with code 0.
func (ct l4Container) completed(ctx context.Context, docker *DockerRunner, ctID, state string) bool {
	return ct.MayFinish && state == "exited" && docker.ExitCode(ctx, ctID) == 0
}

// describeStop says how a container stopped, with its last log lines.
func describeStop(ctx context.Context, docker *DockerRunner, ctID, state string) string {
	return fmt.Sprintf("%s with code %d (%s)", state, docker.ExitCode(ctx, ctID), lastLogLines(ctx, docker, ctID))
}

// lastLogLines returns the end of a container's log, without the
// credentials that SanitizeText recognises.
func lastLogLines(ctx context.Context, docker *DockerRunner, ctID string) string {
	text := strings.TrimSpace(secret.SanitizeText(docker.LogsTail(ctx, ctID, "10")))
	if text == "" {
		return "no log output"
	}
	if len(text) > 600 {
		text = "..." + strings.ToValidUTF8(text[len(text)-600:], "")
	}
	return "last log lines: " + text
}

// watchStack fails when a container stops within the settle time after the
// checks. A completed one-shot container is not a failure.
func (e *Engine) watchStack(ctx context.Context, docker *DockerRunner, plan *l4Plan, started map[string]string) error {
	deadline := time.Now().Add(e.settle)
	for {
		for _, ct := range plan.Containers {
			id := started[ct.Name]
			state, _, err := docker.ContainerState(ctx, id)
			if ctx.Err() != nil {
				return failf(FailBudget, "budget exceeded while watching the stack after its checks")
			}
			if err != nil {
				return failf(FailInternal, "inspect %s: %v", ct.Name, err)
			}
			if state != "running" && !ct.completed(ctx, docker, id, state) {
				return failf(FailStart, "%s does not stay up: %s", ct.Name, describeStop(ctx, docker, id, state))
			}
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		time.Sleep(time.Second)
	}
}

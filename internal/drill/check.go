// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"net"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/client"
)

// ErrUnknownRunner is returned for a runner that is not configured.
var ErrUnknownRunner = errors.New("unknown drill runner")

// checkTimeout bounds a whole runner check.
const checkTimeout = 8 * time.Second

// RunnerCheck is the outcome of trying a runner's address. Error is one
// of the texts below: it never quotes the address or what the remote
// side sent.
type RunnerCheck struct {
	State     string        `json:"state"`            // "ok", "limited" (drills run, with less evidence) or "failed"
	Reason    string        `json:"reason,omitempty"` // a Reason constant, unless ok
	Error     string        `json:"error,omitempty"`
	Refused   []string      `json:"refused,omitempty"` // proxy settings that are off
	Engine    *RunnerEngine `json:"engine,omitempty"`
	CheckedAt string        `json:"checked_at"`
}

// RunnerEngine describes the Docker engine that answered.
type RunnerEngine struct {
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

// Why a check did not end in "ok".
const (
	ReasonAddress      = "bad_address"
	ReasonUnreachable  = "unreachable"
	ReasonTimeout      = "timeout"
	ReasonClosed       = "closed"
	ReasonTLS          = "tls"
	ReasonSSH          = "ssh"
	ReasonEngineDown   = "engine_down"
	ReasonNotDocker    = "not_docker"
	ReasonIncompatible = "incompatible"
	ReasonRefused      = "refused"
)

// CheckRunner tries a configured runner and tells whether a drill can
// use it. It changes nothing on the engine: every call names an object
// that does not exist.
func (e *Engine) CheckRunner(ctx context.Context, name string) (RunnerCheck, error) {
	host, ok := e.runnerHost(name)
	if !ok {
		return RunnerCheck{}, ErrUnknownRunner
	}
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	res := e.checkRunner(ctx, name, host)
	res.CheckedAt = time.Now().UTC().Format(time.RFC3339)
	return res, nil
}

func (e *Engine) checkRunner(ctx context.Context, name, host string) RunnerCheck {
	if strings.HasPrefix(host, "ssh://") {
		return failedCheck(ReasonSSH, "ssh:// addresses are not supported. Open an SSH tunnel to the drill proxy and use the tunnel's tcp:// address.")
	}
	r, err := e.drillDockerFor(name)
	if errors.Is(err, errNoAddress) {
		return failedCheck(ReasonAddress, "This runner has no address. Remove it and add it again with one.")
	}
	if err != nil {
		if host == "" {
			return failedCheck(ReasonAddress, "The Docker settings in Refloat's environment are not valid.")
		}
		return failedCheck(ReasonAddress, "This is not a Docker host address. Use the form tcp://host:2375.")
	}
	defer r.Close()

	ping, err := r.cli.Ping(ctx, client.PingOptions{NegotiateAPIVersion: true})
	// The HTTP client drops what a server says before the request is sent,
	// as SSH servers do. Another try usually catches it.
	for range 5 {
		if err == nil || !strings.Contains(err.Error(), spokeFirst) {
			break
		}
		ping, err = r.cli.Ping(ctx, client.PingOptions{NegotiateAPIVersion: true})
	}
	switch {
	case errdefs.IsPermissionDenied(err):
		return refusedCheck(host, []string{"PING"}, nil)
	case err != nil && ping.APIVersion != "":
		return failedCheck(ReasonIncompatible, "The Docker engine and Refloat have no API version in common. Update the engine.")
	case err != nil:
		return classify(ctx, err)
	case ping.APIVersion == "":
		return notDocker()
	}

	var engine *RunnerEngine
	v, err := r.cli.ServerVersion(ctx, client.ServerVersionOptions{})
	switch {
	case err == nil:
		engine = &RunnerEngine{Version: plainWord(v.Version), OS: plainWord(v.Os), Arch: plainWord(v.Arch)}
	case !errdefs.IsPermissionDenied(err): // no drill needs the version
		return classify(ctx, err)
	}

	refused, err := r.refusedSettings(ctx)
	if err != nil {
		return classify(ctx, err)
	}
	if len(refused) > 0 {
		return refusedCheck(host, refused, engine)
	}
	return RunnerCheck{State: "ok", Engine: engine}
}

// errUnexpectedObject reports an engine that claims to hold an object
// with a random name.
var errUnexpectedObject = errors.New("an object that does not exist was found")

// refusedSettings returns the socket proxy settings that are off among
// those a drill needs. Each call names a random object: an engine that
// receives it answers "not found", and a proxy that stops it "forbidden".
func (r *DockerRunner) refusedSettings(ctx context.Context) ([]string, error) {
	name := DrillPrefix + "check-" + strings.ToLower(rand.Text())
	calls := []struct {
		setting     string
		onContainer bool // refused as well without CONTAINERS
		call        func() error
	}{
		{"CONTAINERS", false, func() error {
			_, err := r.cli.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
			return err
		}},
		{"IMAGES", false, func() error {
			_, err := r.cli.ImageInspect(ctx, name)
			return err
		}},
		{"NETWORKS", false, func() error {
			_, err := r.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
			return err
		}},
		{"VOLUMES", false, func() error {
			_, err := r.cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{})
			return err
		}},
		{"EXEC", false, func() error {
			_, err := r.cli.ExecInspect(ctx, name, client.ExecInspectOptions{})
			return err
		}},
		// Waiting is a POST that changes nothing, whatever it names.
		{"POST", true, func() error {
			wait := r.cli.ContainerWait(ctx, name, client.ContainerWaitOptions{})
			select {
			case err := <-wait.Error:
				return err
			case <-wait.Result:
				return nil
			}
		}},
		{"ALLOW_ARCHIVE", true, func() error {
			_, err := r.cli.ContainerStatPath(ctx, name, client.ContainerStatPathOptions{Path: "/"})
			return err
		}},
		{"ALLOW_LOGS", true, func() error {
			rc, err := r.cli.ContainerLogs(ctx, name, client.ContainerLogsOptions{ShowStdout: true, Tail: "1"})
			if err == nil {
				_ = rc.Close()
			}
			return err
		}},
	}
	var refused []string
	for _, c := range calls {
		if c.onContainer && slices.Contains(refused, "CONTAINERS") {
			continue
		}
		switch err := c.call(); {
		case errdefs.IsNotFound(err):
		case errdefs.IsPermissionDenied(err):
			refused = append(refused, c.setting)
		case err == nil:
			return nil, errUnexpectedObject
		default:
			return nil, err
		}
	}
	return refused, nil
}

// spokeFirst marks the net/http error for a server that sent something
// before it received a request.
const spokeFirst = "readLoopPeekFailLocked"

func failedCheck(reason, text string) RunnerCheck {
	return RunnerCheck{State: "failed", Reason: reason, Error: text}
}

func notDocker() RunnerCheck {
	return failedCheck(ReasonNotDocker, "Something answers at this address, but not as a Docker engine does. Check the port.")
}

func refusedCheck(host string, refused []string, engine *RunnerEngine) RunnerCheck {
	res := RunnerCheck{State: "failed", Reason: ReasonRefused, Refused: refused, Engine: engine}
	switch {
	case slices.Equal(refused, []string{"ALLOW_LOGS"}):
		res.State = "limited"
		res.Error = "The proxy refuses to read logs. An L4 drill can still pass, but it does not check the database roles, " +
			"and a failure lacks the containers' last log lines. Set ALLOW_LOGS=1 on the drill proxy."
	case host == "":
		res.Error = "This is the engine Refloat observes, and its proxy refuses calls that a drill needs (" + strings.Join(refused, ", ") + "). " +
			"Leave that proxy read-only: run a second one for drills and add it here as a runner."
	default:
		res.Error = "The proxy refuses calls that a drill needs. Set " + strings.Join(refused, "=1, ") + "=1 on the drill proxy."
		if slices.Contains(refused, "POST") {
			res.Error += " If this is the read-only proxy Refloat observes with, leave it as it is and use the drill proxy's address."
		}
	}
	return res
}

// classify explains a call that got no usable answer.
func classify(ctx context.Context, err error) RunnerCheck {
	msg := err.Error()
	has := func(parts ...string) bool {
		return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(msg, p) })
	}
	var dns *net.DNSError
	switch {
	case ctx.Err() != nil, errors.Is(err, context.DeadlineExceeded):
		return failedCheck(ReasonTimeout, "No answer in time. Check the address, and that no firewall blocks the port.")
	case has(`malformed HTTP response "SSH-`):
		return failedCheck(ReasonSSH, "An SSH server answers at this address. Open an SSH tunnel to the drill proxy and use the tunnel's tcp:// address.")
	case has("HTTP request to an HTTPS server", `malformed HTTP response "\x15\x03`):
		return failedCheck(ReasonTLS, "This port expects TLS, which a runner address cannot use. Reach the drill proxy through an SSH tunnel instead.")
	case has("tls: ", "x509: ", "server gave HTTP response to HTTPS client"):
		return failedCheck(ReasonTLS, "The TLS connection failed. Check the certificates in DOCKER_CERT_PATH, and that the engine uses TLS on this port.")
	case errdefs.IsUnavailable(err), errdefs.IsInternal(err):
		return failedCheck(ReasonEngineDown, "The proxy answers, but reports that the Docker engine behind it does not work.")
	case errors.As(err, &dns):
		return failedCheck(ReasonUnreachable, "The host name cannot be resolved.")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return failedCheck(ReasonClosed, "The connection was closed without an answer. If it goes through an SSH tunnel, check that the drill proxy runs at the other end.")
	case errors.Is(err, fs.ErrNotExist):
		return failedCheck(ReasonUnreachable, "The socket does not exist on the Refloat host, or is not mounted into its container.")
	case has("permission denied while trying to connect"):
		return failedCheck(ReasonUnreachable, "Refloat has no permission to open this socket.")
	case client.IsErrConnectionFailed(err) && !has("malformed HTTP", spokeFirst):
		return failedCheck(ReasonUnreachable, "Nothing accepts connections at this address. Check the host and the port, and that the drill proxy runs.")
	}
	return notDocker()
}

var plainWordRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+~_-]{0,63}$`)

// plainWord drops a value that does not look like a version or an
// architecture.
func plainWord(s string) string {
	if !plainWordRe.MatchString(s) {
		return ""
	}
	return s
}

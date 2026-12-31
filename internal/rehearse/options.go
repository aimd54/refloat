// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package rehearse is the one-shot migration rehearsal behind
// `refloat rehearse`: observe one running compose project, inventory
// its restic, borg or kopia repositories, map every mount a snapshot
// covers, rebuild the whole stack in an L4 sandbox (on the new box
// when asked), and print the verdict, the timings and the recovery
// closure report.
// Nothing outlives the command: the store, the key and the evidence
// live in a temp dir that is deleted at the end unless Options.Keep.
package rehearse

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/backup"
	"github.com/aimd54/refloat/internal/secret"
)

// Exit codes of refloat rehearse.
const (
	ExitPassed      = 0 // the drill passed: the backups bring the project back
	ExitDrillFailed = 1 // the drill ran and failed
	ExitSetup       = 2 // usage or setup error: nothing was rehearsed
)

// Options configure one rehearsal. Only Project is required.
type Options struct {
	Project      string        // compose project (label com.docker.compose.project)
	Kind         string        // tool of every repository: restic, borg or kopia; "" = restic
	Repos        []string      // repository URIs; none = the kind's repository variable (toolVars)
	PasswordFile string        // repository password file; "" = the kind's password variables (toolVars)
	Paths        []string      // extra backed-up paths to map (a dump directory no container mounts)
	Needs        []string      // containers outside the project that it needs (container name or project/service)
	SourceHost   string        // Docker engine running the project; "" = $DOCKER_HOST or the local socket
	DrillHost    string        // Docker engine that builds the sandbox (the new box); "" = $DOCKER_HOST or the local socket
	ProbesDir    string        // extra probe specs (*.yaml) besides the built-in ones; "" = built-in only
	MaxWallClock time.Duration // drill time budget; 0 = the L4 default (45m)
	MaxScratchGB int           // restored-data budget in GiB; 0 = the L4 default (20)
	Keep         bool          // keep the workspace (store, evidence) instead of deleting it
	JSON         bool          // print one JSON object instead of the text report
	Env          []string      // process environment (os.Environ()), read for toolVars, backend credentials and Docker TLS
}

// kind is the repository kind of the run.
func (o Options) kind() string {
	if o.Kind == "" {
		return backup.KindRestic
	}
	return o.Kind
}

// toolVars are the variables each tool reads for its repository and
// password, in the order it reads them. kopia has no repository
// variable, and only restic has a password-file variable.
var toolVars = map[string]struct{ repo, passwordFile, password string }{
	backup.KindRestic: {repo: "RESTIC_REPOSITORY", passwordFile: "RESTIC_PASSWORD_FILE", password: "RESTIC_PASSWORD"},
	backup.KindBorg:   {repo: "BORG_REPO", password: "BORG_PASSPHRASE"},
	backup.KindKopia:  {password: "KOPIA_PASSWORD"},
}

// Validate checks the options without touching Docker, a backup tool or the
// file system. An empty host falls back to $DOCKER_HOST, so that is
// checked too; Docker CLI contexts are not read.
func (o Options) Validate() error {
	if strings.TrimSpace(o.Project) == "" {
		return errors.New("--project is required: the compose project to rehearse")
	}
	if o.Kind != "" && !backup.Known(o.Kind) {
		return fmt.Errorf("--kind %q: want restic, borg or kopia", o.Kind)
	}
	for _, r := range o.Repos {
		if strings.TrimSpace(r) == "" {
			return errors.New("--repo must not be empty")
		}
	}
	for _, p := range o.Paths {
		if !strings.HasPrefix(p, "/") {
			return fmt.Errorf("--path %q must be an absolute path, as the backup recorded it", p)
		}
	}
	for _, n := range o.Needs {
		if strings.TrimSpace(n) == "" {
			return errors.New("--needs must not be empty")
		}
	}
	if err := validHost("--source-host", o.SourceHost); err != nil {
		return err
	}
	if err := validHost("--drill-host", o.DrillHost); err != nil {
		return err
	}
	if o.SourceHost == "" || o.DrillHost == "" {
		if err := validHost("DOCKER_HOST", lookupEnv(o.Env, "DOCKER_HOST")); err != nil {
			return err
		}
	}
	if o.MaxWallClock < 0 {
		return errors.New("--max-wall-clock must not be negative")
	}
	if o.MaxScratchGB < 0 {
		return errors.New("--max-scratch-gb must not be negative")
	}
	return nil
}

// validHost accepts the Docker host forms the SDK can dial. ssh:// is
// rejected with a workaround: the SDK has no SSH transport.
func validHost(flag, host string) error {
	switch {
	case host == "", strings.HasPrefix(host, "unix://"), strings.HasPrefix(host, "tcp://"):
		return nil
	case strings.HasPrefix(host, "ssh://"):
		return fmt.Errorf("%s %s: ssh:// is not supported; forward the socket instead "+
			"(ssh -NL /tmp/box.sock:/var/run/docker.sock user@box) and pass unix:///tmp/box.sock", flag, secret.MaskServer(host))
	default:
		return fmt.Errorf("%s %q: want unix:///path/to/docker.sock or tcp://host:port", flag, secret.MaskServer(host))
	}
}

// lookupEnv reads one variable from an os.Environ()-style list.
func lookupEnv(env []string, key string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v
		}
	}
	return ""
}

// repoURIs returns the --repo values, or the kind's repository variable.
func repoURIs(opts Options) ([]string, error) {
	if len(opts.Repos) > 0 {
		return opts.Repos, nil
	}
	kind := opts.kind()
	v := toolVars[kind]
	if v.repo == "" {
		return nil, fmt.Errorf("no %s repository: pass --repo", kind)
	}
	if uri := lookupEnv(opts.Env, v.repo); uri != "" {
		return []string{uri}, nil
	}
	return nil, fmt.Errorf("no %s repository: pass --repo, or set %s", kind, v.repo)
}

// repoPassword resolves the repository password: --password-file, then
// the kind's variables in the order the tool reads them. A password
// file is trimmed of surrounding whitespace, as restic does.
func repoPassword(opts Options) (string, error) {
	v := toolVars[opts.kind()]
	file := opts.PasswordFile
	if file == "" && v.passwordFile != "" {
		file = lookupEnv(opts.Env, v.passwordFile)
	}
	if file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read the repository password: %w", err)
		}
		pw := strings.TrimSpace(string(raw))
		if pw == "" {
			return "", fmt.Errorf("password file %s is empty", file)
		}
		return pw, nil
	}
	if pw := lookupEnv(opts.Env, v.password); pw != "" {
		return pw, nil
	}
	names := v.password
	if v.passwordFile != "" {
		names = v.passwordFile + " or " + v.password
	}
	return "", fmt.Errorf("no repository password: pass --password-file, or set %s", names)
}

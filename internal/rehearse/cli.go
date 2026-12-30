// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/aimd54/refloat/internal/backup"
)

const usageHead = `Usage: refloat rehearse --project NAME [flags]

Rehearse a migration of one compose project: rebuild it from its backups
(restic, borg or kopia) in an isolated sandbox (on the new box with
--drill-host), prove that it boots and answers, and list what a real
restore still needs that no backup contains. The running stack is only
read, and nothing is kept unless --keep.

Flags:
`

const usageTail = `
Environment:
  RESTIC_REPOSITORY     restic repository when no --repo is given
  RESTIC_PASSWORD_FILE  restic password file when no --password-file is given
  RESTIC_PASSWORD       restic password when no password file is given
  BORG_REPO             borg repository when no --repo is given
  BORG_PASSPHRASE       borg password when no --password-file is given
  KOPIA_PASSWORD        kopia password when no --password-file is given
  DOCKER_HOST           default for --source-host and --drill-host
  DOCKER_TLS_VERIFY     any non-empty value: connect to tcp:// hosts over TLS,
                        verify the server and send a client certificate
  DOCKER_CERT_PATH      directory of ca.pem, cert.pem and key.pem
                        (default $DOCKER_CONFIG, then ~/.docker)
  REFLOAT_RESTIC_BIN, REFLOAT_BORG_BIN, REFLOAT_KOPIA_BIN
                        the tool's binary (default: .tools/<tool>, then PATH)
  AWS_*, B2_*, AZURE_*, GOOGLE_*, OS_*, ST_*, RCLONE_*, RESTIC_REST_*,
  RESTIC_CACERT, RESTIC_TLS_CLIENT_CERT, BORG_RSH, SSH_AUTH_SOCK
                        handed to the tool for remote backends

Exit status: 0 the rehearsal passed, 1 it failed, 2 usage or setup error.
`

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// ParseArgs parses the arguments that follow "rehearse". -h/--help
// prints the usage to stdout and returns flag.ErrHelp; any other
// problem prints to stderr and returns the error.
func ParseArgs(args []string, stdout, stderr io.Writer) (Options, error) {
	var opts Options
	var repos, paths, needs stringList
	fs := flag.NewFlagSet("refloat rehearse", flag.ContinueOnError)
	fs.SetOutput(stderr)
	for _, a := range args {
		if a == "-h" || a == "-help" || a == "--help" {
			fs.SetOutput(stdout)
		}
	}
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usageHead)
		fs.PrintDefaults()
		fmt.Fprint(fs.Output(), usageTail)
	}
	fs.StringVar(&opts.Project, "project", "", "compose project to rehearse (required)")
	fs.StringVar(&opts.Kind, "kind", backup.KindRestic, "repository `kind` of every --repo: restic, borg or kopia")
	fs.Var(&repos, "repo", "repository `URI`; repeat for several (default $RESTIC_REPOSITORY or $BORG_REPO, by --kind)")
	fs.StringVar(&opts.PasswordFile, "password-file", "", "`file` holding the repository password (default: see Environment)")
	fs.Var(&paths, "path", "also map this backed-up `path`, e.g. a dump directory no container mounts; repeatable")
	fs.Var(&needs, "needs", "also check the mounts of this `container` outside the project, by container name or project/service; repeatable")
	fs.StringVar(&opts.SourceHost, "source-host", "", "Docker `host` running the project (default $DOCKER_HOST or the local socket)")
	fs.StringVar(&opts.DrillHost, "drill-host", "", "Docker `host` that builds the sandbox: the new box (default $DOCKER_HOST or the local socket)")
	fs.StringVar(&opts.ProbesDir, "probes", "", "also load the probe specs (*.yaml) in this `dir`, next to the built-in ones")
	fs.DurationVar(&opts.MaxWallClock, "max-wall-clock", 0, "drill time budget, e.g. 90m (0 = the L4 default, 45m)")
	fs.IntVar(&opts.MaxScratchGB, "max-scratch-gb", 0, "restored-data budget in GiB (0 = the L4 default, 20)")
	fs.BoolVar(&opts.Keep, "keep", false, "keep the workspace (store and evidence bundle, credentials removed) and print the bundle's path")
	fs.BoolVar(&opts.JSON, "json", false, "print one JSON object instead of the text report")
	if err := fs.Parse(args); err != nil {
		return Options{}, err
	}
	if fs.NArg() > 0 {
		err := fmt.Errorf("unexpected argument %q (did you mean --project %s?)", fs.Arg(0), fs.Arg(0))
		fmt.Fprintf(stderr, "%v\n", err)
		return Options{}, err
	}
	opts.Repos, opts.Paths, opts.Needs = repos, paths, needs
	if err := opts.Validate(); err != nil {
		fmt.Fprintf(stderr, "%v\nRun 'refloat rehearse --help' for usage.\n", err)
		return Options{}, err
	}
	return opts, nil
}

// Main is `refloat rehearse`: args are what follows the subcommand,
// env is os.Environ(). It returns the process exit code.
func Main(ctx context.Context, args, env []string, stdout, stderr io.Writer) int {
	opts, err := ParseArgs(args, stdout, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return ExitPassed
	}
	if err != nil {
		return ExitSetup
	}
	opts.Env = env
	log := slog.New(slog.NewTextHandler(stderr, nil))
	code, err := Run(ctx, opts, stdout, log)
	if err != nil {
		fmt.Fprintf(stderr, "refloat rehearse: %v\n", err)
	}
	return code
}

// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/aimd54/refloat/internal/kube"
)

// Exit codes. They say how much was read, and nothing about the backups:
// 1, the code of a failed rehearsal, is not used.
const (
	ExitComplete   = 0
	ExitNothing    = 2
	ExitIncomplete = 3
)

const usageHead = `Usage: refloat kube-report --namespace NAME [flags]

Experimental. Report what a restore of one Kubernetes namespace would have
and what it would miss: the newest completed backup recorded for each
claim, and the Secrets and ConfigMaps the workloads name. Longhorn is the
only backup source. The command only reads the API, with get and list. It
restores nothing, opens no backup and reads no Secret or ConfigMap, so it
does not show that a restore works.

Flags:
`

const usageTail = `
Credentials: --kubeconfig, then $KUBECONFIG (one file), then
~/.kube/config, then the service account of the pod it runs in. A token, a
token file or a client certificate is supported. Credential plugins (exec),
auth providers, passwords and impersonation are refused with an error.

Exit status, which says how much was read and nothing about the backups:
  0  everything the report needs was read; it can still list missing backups
  2  usage or setup error, or nothing was read or found
  3  the report is incomplete, and says what is missing
`

type options struct {
	namespace, kubeconfig, context, longhornNamespace string
	json                                              bool
	timeout                                           time.Duration
}

// namespaceRe is a DNS label, the form of a namespace's name.
var namespaceRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

func parseArgs(args []string, stdout, stderr io.Writer) (options, error) {
	var opts options
	fs := flag.NewFlagSet("refloat kube-report", flag.ContinueOnError)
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
	fs.StringVar(&opts.namespace, "namespace", "", "namespace to report on (required)")
	fs.StringVar(&opts.kubeconfig, "kubeconfig", "", "kubeconfig `file` (default: see Credentials)")
	fs.StringVar(&opts.context, "context", "", "`context` of the kubeconfig (default: its current one)")
	fs.StringVar(&opts.longhornNamespace, "longhorn-namespace", "longhorn-system", "`namespace` Longhorn is installed in")
	fs.DurationVar(&opts.timeout, "timeout", 5*time.Minute, "time limit of the whole run")
	fs.BoolVar(&opts.json, "json", false, "print one JSON object instead of the text report")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	var err error
	switch {
	case fs.NArg() > 0:
		err = fmt.Errorf("unexpected argument %q (did you mean --namespace %s?)", fs.Arg(0), fs.Arg(0))
	case opts.namespace == "":
		err = errors.New("--namespace is required")
	case opts.timeout <= 0:
		err = errors.New("--timeout must be positive")
	case !namespaceRe.MatchString(opts.namespace):
		err = fmt.Errorf("--namespace: %q is not a namespace name", opts.namespace)
	case !namespaceRe.MatchString(opts.longhornNamespace):
		err = fmt.Errorf("--longhorn-namespace: %q is not a namespace name", opts.longhornNamespace)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%v\nRun 'refloat kube-report --help' for usage.\n", err)
	}
	return opts, err
}

// Main is `refloat kube-report`: args are what follows the subcommand. It
// returns the process exit code.
func Main(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	opts, err := parseArgs(args, stdout, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return ExitComplete
	}
	if err != nil {
		return ExitNothing
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "refloat kube-report: %s\n", visible(err.Error()))
		return ExitNothing
	}
	cfg, err := kube.Load(opts.kubeconfig, opts.context, getenv)
	if err != nil {
		return fail(err)
	}
	client, err := kube.NewClient(cfg)
	if err != nil {
		return fail(err)
	}
	for _, warning := range client.Warnings() {
		fmt.Fprintf(stderr, "refloat kube-report: warning: %s\n", visible(warning))
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()
	sources := []Source{longhorn{client: client, namespace: opts.longhornNamespace}}
	report := Build(ctx, client, opts.namespace, sources, time.Now())
	if err := report.write(stdout, opts.json); err != nil {
		return fail(err)
	}
	switch {
	case report.unread:
		return fail(errors.New("nothing could be read"))
	case report.empty:
		return fail(errors.New("nothing found in this namespace, or it does not exist"))
	case !report.Complete:
		return ExitIncomplete
	}
	return ExitComplete
}

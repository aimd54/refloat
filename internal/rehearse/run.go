// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/backup/tools"
)

// Run performs one rehearsal and writes the report to stdout. The exit
// code is ExitPassed or ExitDrillFailed when a drill ran; ExitSetup,
// with a non-nil error, when nothing could be rehearsed (with --json,
// stdout still gets {"verdict":"error",...}).
func Run(ctx context.Context, opts Options, stdout io.Writer, log *slog.Logger) (int, error) {
	start := time.Now()
	res, err := rehearse(ctx, opts, log)
	res.TotalMS = time.Since(start).Milliseconds()
	if err != nil {
		res.Verdict, res.Error = "error", err.Error()
		if opts.JSON {
			_ = res.write(stdout, true)
		}
		return ExitSetup, err
	}
	if err := res.write(stdout, opts.JSON); err != nil {
		return ExitSetup, err
	}
	if res.Verdict == "passed" {
		return ExitPassed, nil
	}
	return ExitDrillFailed, nil
}

// rehearse runs the stages in order; any error means nothing was
// rehearsed. A failed drill is a verdict, not an error. Everything
// that needs neither Docker nor a backup tool is checked first.
func rehearse(ctx context.Context, opts Options, log *slog.Logger) (Result, error) {
	res := newResult(opts.Project)
	if err := opts.Validate(); err != nil {
		return res, err
	}
	source, err := opts.dockerEndpoint(opts.SourceHost)
	if err != nil {
		return res, err
	}
	target, err := opts.dockerEndpoint(opts.DrillHost)
	if err != nil {
		return res, err
	}
	for _, e := range []dockerEndpoint{source, target} {
		if err := e.checkCerts(); err != nil {
			return res, err
		}
	}
	uris, err := repoURIs(opts)
	if err != nil {
		return res, err
	}
	password, err := repoPassword(opts)
	if err != nil {
		return res, err
	}
	probes, err := loadProbes(opts.ProbesDir)
	if err != nil {
		return res, err
	}
	// Opening the tool only resolves its binary; the drill opens its own.
	kind := opts.kind()
	if _, err := tools.New(nil, "").Open(kind); err != nil {
		return res, fmt.Errorf("%s not found: install %s, or set REFLOAT_%s_BIN to its path", kind, kind, strings.ToUpper(kind))
	}

	ws, err := openWorkspace(log)
	if err != nil {
		return res, err
	}
	defer func() {
		if err := ws.close(opts.Keep); err != nil {
			log.Warn("workspace cleanup failed", "dir", ws.dir, "err", err)
		}
	}()
	if opts.Keep {
		log.Info("keeping the workspace", "dir", ws.dir)
	}

	log.Info("observing the source Docker engine", "project", opts.Project)
	svc, members, err := observe(ctx, ws, opts, source, log)
	if err != nil {
		return res, err
	}
	outside, err := findOutside(ws, members, opts.Needs)
	if err != nil {
		return res, err
	}
	log.Info("inventorying repositories", "kind", kind, "repos", len(uris))
	if err := inventory(ctx, ws, kind, uris, password, backendEnv(opts.Env), log); err != nil {
		return res, err
	}
	if res.Mounts, err = autoMap(ws, svc, members, opts.Paths, log); err != nil {
		return res, err
	}
	if err := coverOutside(ws, outside.Containers, log); err != nil {
		return res, err
	}
	res.Outside, res.OutsideNotChecked = outside.Containers, outside.NotChecked
	log.Info("running the L4 rehearsal drill", "containers", len(members))
	run, err := rehearseDrill(ctx, ws, svc, opts, target, outside.Containers, probes, log)
	if err != nil {
		return res, err
	}
	if ctx.Err() != nil {
		return res, errors.New("interrupted: the drill was aborted and its sandbox removed")
	}
	res.fillFromRun(run, opts.Keep)
	return res, nil
}

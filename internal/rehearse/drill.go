// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/store"
)

// nopBus satisfies drill.Publisher: a one-shot run has no SSE clients.
type nopBus struct{}

func (nopBus) Publish(string, any) {}

// drillBudgets maps the flags onto L4 budgets; zero keeps the engine
// default (45m wall clock, 20 GiB scratch).
func drillBudgets(opts Options) json.RawMessage {
	var b drill.Budgets
	if opts.MaxWallClock > 0 {
		b.MaxWallClock = opts.MaxWallClock.String()
	}
	if opts.MaxScratchGB > 0 {
		b.MaxScratchMB = int64(opts.MaxScratchGB) * 1024
	}
	raw, _ := json.Marshal(b)
	return raw
}

// loadProbes loads the built-in probe specs plus, with --probes, every
// *.yaml spec in that directory (the server reads <data dir>/probes).
func loadProbes(dir string) (*probe.Library, error) {
	if dir != "" {
		info, err := os.Stat(dir)
		if err != nil {
			return nil, fmt.Errorf("--probes: %w", err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("--probes %s is not a directory", dir)
		}
	}
	lib, err := probe.LoadLibrary(dir)
	if err != nil {
		return nil, fmt.Errorf("load probe specs: %w", err)
	}
	return lib, nil
}

// rehearseDrill runs one L4 drill synchronously. --drill-host becomes
// the default runner's host (settings key drill.runner); the backup
// tool still runs here and streams into that engine.
func rehearseDrill(ctx context.Context, ws *workspace, svc store.Service, opts Options, target dockerEndpoint, outside []OutsideContainer, probes *probe.Library, log *slog.Logger) (*store.DrillRun, error) {
	if target.host != "" {
		if err := ws.st.PutSetting("drill.runner", map[string]string{"docker_host": target.host}); err != nil {
			return nil, err
		}
	}
	var runner *drill.DockerRunner
	var err error
	if target.certDir != "" {
		runner, err = drill.NewDockerRunnerTLS(target.host, target.certDir)
	} else {
		runner, err = drill.NewDockerRunner(target.host)
	}
	if err != nil {
		return nil, fmt.Errorf("drill host: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	err = runner.Ping(pingCtx)
	cancel()
	runner.Close()
	if err != nil {
		return nil, fmt.Errorf("the drill Docker engine does not answer: %w", err)
	}

	d, err := ws.st.CreateDrill(svc.ID, 4, drill.DefaultSchedule(4), drillBudgets(opts), "", "", "")
	if err != nil {
		return nil, err
	}
	engine := drill.NewEngine(ws.st, ws.g, ws.box, nopBus{}, ws.dir, log)
	engine.SetProbes(probes)
	engine.SetOutside(closureOutside(outside))
	engine.SetLocalCertDir(target.certDir)
	engine.SetProgress(func(step, detail, errText string) {
		if errText != "" {
			log.Warn("drill "+step, "detail", detail, "err", errText)
			return
		}
		log.Info("drill "+step, "detail", detail)
	})
	return engine.RunSync(ctx, d.ID, "rehearse")
}

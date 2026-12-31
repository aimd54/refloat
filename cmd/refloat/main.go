// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Command refloat runs the Refloat server: collectors, drill scheduler,
// API, and embedded web UI in a single process. `refloat rehearse`
// runs one migration rehearsal instead and exits; `refloat kube-report`
// reports on one Kubernetes namespace and exits.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/collect"
	"github.com/aimd54/refloat/internal/collect/dockercol"
	"github.com/aimd54/refloat/internal/collect/resticcol"
	"github.com/aimd54/refloat/internal/config"
	"github.com/aimd54/refloat/internal/demo"
	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/kubereport"
	"github.com/aimd54/refloat/internal/mapping"
	"github.com/aimd54/refloat/internal/notify"
	"github.com/aimd54/refloat/internal/probe"
	"github.com/aimd54/refloat/internal/rehearse"
	"github.com/aimd54/refloat/internal/retain"
	"github.com/aimd54/refloat/internal/runbook"
	"github.com/aimd54/refloat/internal/score"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/server"
	"github.com/aimd54/refloat/internal/store"
	"github.com/aimd54/refloat/internal/version"
)

const usage = `Usage:
  refloat             run the server (configured by REFLOAT_* environment variables)
  refloat -demo       run the server against a simulated lab
  refloat rehearse    rehearse the migration of one compose project (refloat rehearse --help)
  refloat kube-report report what backups are recorded for one Kubernetes namespace;
                      experimental, restores nothing (refloat kube-report --help)
`

func main() {
	if isCommand(os.Args[1:]) {
		os.Exit(command(os.Args[1:]))
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(log)

	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

// isCommand reports whether args name a subcommand or ask for help.
// Other flags, such as -demo, belong to the server.
func isCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "-h", "-help", "--help":
		return true
	}
	return !strings.HasPrefix(args[0], "-")
}

// command runs a subcommand and returns the exit code. No arguments
// (handled in main) keeps the server.
func command(args []string) int {
	switch args[0] {
	case "rehearse":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		// The first Ctrl-C aborts the drill and tears the sandbox down;
		// a second one kills the process.
		context.AfterFunc(ctx, stop)
		return rehearse.Main(ctx, args[1:], os.Environ(), os.Stdout, os.Stderr)
	case "kube-report":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return kubereport.Main(ctx, args[1:], os.Getenv, os.Stdout, os.Stderr)
	case "help", "-h", "-help", "--help":
		fmt.Fprint(os.Stdout, usage)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "refloat: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}

func run(log *slog.Logger) error {
	demoFlag := flag.Bool("demo", false, "run against a simulated lab in a throwaway data directory (same as REFLOAT_DEMO=1)")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if *demoFlag && !cfg.Demo {
		if err := cfg.UseDemo(); err != nil {
			return err
		}
	}
	if cfg.Demo {
		defer os.RemoveAll(cfg.DataDir)
		log.Warn("demo mode: a simulated lab, no sign-in, nothing touches Docker or restic; all data is discarded on exit",
			"data_dir", cfg.DataDir)
	}

	st, err := store.Open(filepath.Join(cfg.DataDir, "refloat.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	box, created, err := secret.LoadOrCreate(cfg.AgeKeyFile)
	if err != nil {
		return err
	}
	if created && !cfg.Demo {
		log.Warn("generated a new secret key: back this file up; without it stored credentials are unrecoverable",
			"path", cfg.AgeKeyFile, "public_key", box.Recipient())
	}

	if err := st.DeleteExpiredSessions(time.Now()); err != nil {
		log.Warn("could not clean expired sessions", "err", err)
	}

	bus := server.NewBus()
	g := graph.New(st)
	g.SetLogger(log)

	probes, err := probe.LoadLibrary(filepath.Join(cfg.DataDir, "probes"))
	if err != nil {
		return fmt.Errorf("load probe library: %w", err)
	}
	if err := probes.Persist(st); err != nil {
		return fmt.Errorf("persist probe library: %w", err)
	}
	log.Info("probe library loaded", "specs", len(probes.Names()))

	mapper := mapping.New(st, g, log)
	mapper.SetProbes(probes)

	// One opener for the backup tools, shared by collector and drills.
	backupTools := tools.New(st, cfg.DataDir)

	var lab *demo.Lab
	repoCollector := resticcol.New(st, g, box, backupTools.Lister, log)
	mgr := collect.NewManager(st, bus, log)
	if cfg.Demo {
		lab = demo.New(time.Now())
		mgr.Register(dockercol.NewWithClient(st, g, log, lab.Docker))
		mgr.Register(resticcol.NewWithLister(st, g, box, log, lab.Restic))
	} else {
		mgr.Register(dockercol.New(st, g, log))
		mgr.Register(repoCollector)
	}
	mgr.AfterRun = func(ctx context.Context, collector string) {
		if err := mapper.Refresh(ctx); err != nil {
			log.Warn("mapping refresh failed", "after", collector, "err", err)
			return
		}
		bus.Publish("mapping.updated", map[string]string{"after": collector})
	}

	drills := drill.NewEngine(st, g, box, bus, cfg.DataDir, log)
	drills.SetProbes(probes)
	drills.SetTools(backupTools)
	drills.SetRefresher(repoCollector)

	scorer := score.New(st)
	rb := runbook.New(st, g, mapper, scorer, cfg.DataDir)

	notifier := notify.New(st, box, mapper, scorer, bus, log)
	janitor := retain.New(st, log)

	srv := server.New(cfg, st, box, g, mgr, mapper, drills, scorer, rb, notifier, bus, log)

	if cfg.Demo {
		// The demo sends no notifications, so its drills get no notifier.
		drills.SetSimulator(lab.Drills.Simulate)
		if err := lab.Seed(context.Background(), demo.Deps{
			Store: st, Mapper: mapper, Engine: drills, Runbook: rb,
			DockerCol: dockercol.NewWithClient(st, g, log, lab.Docker),
			ResticCol: resticcol.NewWithLister(st, g, box, log, lab.Restic),
		}); err != nil {
			return fmt.Errorf("seed demo lab: %w", err)
		}
		lab.Drills.Pace = 1500 * time.Millisecond
		user, err := st.UserByUsername(demo.DemoUser)
		if err != nil || user == nil {
			return fmt.Errorf("demo user missing: %v", err)
		}
		srv.EnableDemo(user.ID)
	} else {
		drills.SetNotifier(notifier)
	}

	if err := srv.DeleteStrayTokens(); err != nil {
		log.Warn("could not look for credentials stored in plain text", "err", err)
	}

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go mgr.Start(ctx)
	go drills.Start(ctx)
	if !cfg.Demo {
		go notifier.Start(ctx)
		go janitor.Start(ctx)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("refloat starting", "listen", cfg.Listen, "version", version.Version, "data_dir", cfg.DataDir)
		if cfg.SourceURL == "" && !version.ExactSource() {
			log.Warn("the Source code link does not match this build exactly; set REFLOAT_SOURCE_URL if others can reach it", "link", version.SourceURL())
		}
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}

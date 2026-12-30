// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package demo

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/aimd54/refloat/internal/drill"
)

// Drills acts out drill runs. Each level reports the steps a real run
// would take; the documents stack fails its data-store restore, as its
// stalled backups would make it. With Pace set, steps take a moment
// each, so a run started from the interface is seen running.
type Drills struct {
	Pace time.Duration

	mu      sync.Mutex
	healthy bool // the documents restore still works (early history)
}

type step struct{ name, detail string }

var levelSteps = map[int][]step{
	0: {
		{"render", "rebuild the compose definitions from the observed graph"},
		{"validate", "docker compose config: definitions are valid"},
	},
	1: {
		{"open", "open the repository and read its index"},
		{"check", "restic check --read-data-subset=2%: no errors"},
		{"coverage", "newest snapshot covers every mapped path"},
	},
	2: {
		{"select", "pick the newest snapshot covering the mapped paths"},
		{"restore", "restore 200 sampled files into the sandbox"},
		{"verify", "every sampled file matches its recorded size and hash"},
	},
	3: {
		{"select", "pick the newest snapshot holding the database volume"},
		{"restore", "restore the volume into rf-drill-sandbox"},
		{"start", "start the database image on the restored data"},
		{"probe", "probe: the database accepts connections and answers a query"},
	},
	4: {
		{"restore", "restore every mapped path into the sandbox"},
		{"boot", "start the whole stack on an isolated network"},
		{"probe", "probe: the web endpoint answers 200"},
	},
}

// Simulate is a drill.Simulator.
func (d *Drills) Simulate(ctx context.Context, level int, service string, report func(name, detail string)) error {
	steps, ok := levelSteps[level]
	if !ok {
		return drill.Fail(drill.FailInternal, "level %d is not simulated", level)
	}
	for i, s := range steps {
		if err := d.wait(ctx); err != nil {
			return err
		}
		if service == "paperwork" && level == 3 && i == len(steps)-1 && !d.isHealthy() {
			return drill.Fail(drill.FailProbe,
				"the database started but refused queries: relation \"documents_document\" does not exist (the newest snapshot predates the last migration)")
		}
		report(s.name, s.detail)
	}
	return d.wait(ctx)
}

func (d *Drills) wait(ctx context.Context) error {
	if d.Pace <= 0 {
		return nil
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("simulated drill: %w", ctx.Err())
	case <-time.After(d.Pace):
		return nil
	}
}

func (d *Drills) isHealthy() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.healthy
}

func (d *Drills) setHealthy(v bool) {
	d.mu.Lock()
	d.healthy = v
	d.mu.Unlock()
}

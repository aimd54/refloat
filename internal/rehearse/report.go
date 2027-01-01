// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/aimd54/refloat/internal/drill"
	"github.com/aimd54/refloat/internal/store"
)

// Result is one rehearsal's outcome; --json prints it as is.
type Result struct {
	Project      string             `json:"project"`
	Verdict      string             `json:"verdict"`         // passed | failed | error
	FailureClass string             `json:"failure_class"`   // drill failure kind; "" unless failed
	Summary      string             `json:"summary"`         // one line from the drill
	Error        string             `json:"error,omitempty"` // setup error (verdict "error")
	DrillMS      int64              `json:"drill_ms"`        // the drill's wall clock: measured RTO
	TotalMS      int64              `json:"total_ms"`        // the whole command
	Mounts       []MountCoverage    `json:"mounts"`
	Outside      []OutsideContainer `json:"outside"` // containers of other projects this one needs; never restored
	// OutsideNotChecked counts the other containers sharing a network with the project.
	OutsideNotChecked int             `json:"outside_not_checked"`
	Metrics           json.RawMessage `json:"metrics"`            // the drill run's metrics
	Closure           json.RawMessage `json:"closure"`            // closure.json; null when the drill stopped before it
	Evidence          string          `json:"evidence,omitempty"` // evidence bundle, with --keep only

	closureText string
}

func newResult(project string) Result {
	return Result{
		Project: project,
		Mounts:  []MountCoverage{},
		Outside: []OutsideContainer{},
		Metrics: json.RawMessage(`{}`),
		Closure: json.RawMessage(`null`),
	}
}

// fillFromRun copies a finished drill run, and the closure report from
// its evidence bundle, into the result.
func (r *Result) fillFromRun(run *store.DrillRun, keep bool) {
	r.Verdict = run.Status
	r.FailureClass = run.FailureKind
	r.Summary = run.Summary
	if run.RTOms != nil {
		r.DrillMS = *run.RTOms
	}
	if len(run.Metrics) > 0 {
		r.Metrics = run.Metrics
	}
	r.uncoverSecretFiles()
	if run.EvidencePath == "" {
		return
	}
	if raw, err := drill.ReadBundleFile(run.EvidencePath, "closure.json"); err == nil && json.Valid(raw) {
		r.Closure = raw
	}
	if text, err := drill.ReadBundleFile(run.EvidencePath, "closure.txt"); err == nil {
		r.closureText = string(text)
	}
	if keep {
		r.Evidence = run.EvidencePath
	}
}

// uncoverSecretFiles corrects the mounts of secret files that the drill did
// not find in the snapshot of the folder they are in.
func (r *Result) uncoverSecretFiles() {
	var metrics struct {
		Missing []string `json:"secret_files_missing"`
	}
	_ = json.Unmarshal(r.Metrics, &metrics)
	for i, m := range r.Mounts {
		if slices.Contains(metrics.Missing, m.Container+" "+m.Dest) {
			r.Mounts[i].Covered, r.Mounts[i].Path = false, ""
		}
	}
}

func (r Result) write(w io.Writer, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	_, err := io.WriteString(w, r.text())
	return err
}

func (r Result) text() string {
	var b strings.Builder
	verdict := strings.ToUpper(r.Verdict)
	if r.FailureClass != "" {
		verdict += " (" + r.FailureClass + ")"
	}
	fmt.Fprintf(&b, "Rehearsal of compose project %s: %s\n", r.Project, verdict)
	if r.Summary != "" {
		fmt.Fprintf(&b, "  %s\n", r.Summary)
	}

	b.WriteString("\nTimings\n")
	fmt.Fprintf(&b, "  %-14s %s\n", "drill", msString(r.DrillMS))
	var metrics map[string]any
	_ = json.Unmarshal(r.Metrics, &metrics)
	for _, m := range []struct{ key, label string }{
		{"restore_ms", "volume restore"}, {"dump_restore_ms", "dump restore"}, {"boot_ms", "stack boot"},
	} {
		if v, ok := metrics[m.key].(float64); ok {
			fmt.Fprintf(&b, "  %-14s %s\n", m.label, msString(int64(v)))
		}
	}
	fmt.Fprintf(&b, "  %-14s %s\n", "total", msString(r.TotalMS))

	covered := 0
	for _, m := range r.Mounts {
		if m.Covered {
			covered++
		}
	}
	fmt.Fprintf(&b, "\nMounts (%d of %d backed up)\n", covered, len(r.Mounts))
	for _, m := range r.Mounts {
		if m.Covered {
			fmt.Fprintf(&b, "  backed up  %s %s <- %s\n", m.Container, m.Dest, m.Path)
		} else {
			fmt.Fprintf(&b, "  NO BACKUP  %s %s (%s)\n", m.Container, m.Dest, m.Source)
		}
	}

	r.writeOutside(&b)

	b.WriteString("\n")
	if r.closureText != "" {
		b.WriteString(strings.TrimRight(r.closureText, "\n") + "\n")
	} else {
		b.WriteString("No closure report: the drill stopped before planning the restore.\n")
	}
	if r.Evidence != "" {
		fmt.Fprintf(&b, "\nEvidence bundle: %s\n", r.Evidence)
	}
	return b.String()
}

// writeOutside lists the containers of other projects this one needs and
// whether a backup holds their mounts. It names no other container.
func (r Result) writeOutside(b *strings.Builder) {
	if len(r.Outside) == 0 && r.OutsideNotChecked == 0 {
		return
	}
	b.WriteString("\nNeeded from outside this project (not rehearsed, nothing here was restored)\n")
	if len(r.Outside) == 0 {
		b.WriteString("  none found\n")
	}
	for _, o := range r.Outside {
		if o.Uncertain {
			fmt.Fprintf(b, "  %s (uncertain): %s\n", o.Name, o.Reason)
			continue
		}
		fmt.Fprintf(b, "  %s: %s\n", o.Name, o.Reason)
		if len(o.Mounts) == 0 {
			b.WriteString("    no mounts to back up\n")
		}
		for _, m := range o.Mounts {
			if m.Covered {
				fmt.Fprintf(b, "    in backup  %s <- %s\n", m.Dest, m.Path)
			} else {
				fmt.Fprintf(b, "    NO BACKUP  %s (%s)\n", m.Dest, m.Source)
			}
		}
	}
	switch n := r.OutsideNotChecked; {
	case n == 1:
		b.WriteString("  Not checked: 1 other container shares a network with this project (--needs NAME adds it).\n")
	case n > 1:
		fmt.Fprintf(b, "  Not checked: %d other containers share a network with this project (--needs NAME adds one).\n", n)
	}
}

// msString renders milliseconds for people: 850ms, 4.2s, 8m31s.
func msString(ms int64) string {
	d := time.Duration(ms) * time.Millisecond
	switch {
	case d < time.Second:
		return d.String()
	case d < 10*time.Second:
		return d.Round(100 * time.Millisecond).String()
	default:
		return d.Round(time.Second).String()
	}
}

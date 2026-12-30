// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package metrics renders a Prometheus text-exposition snapshot (format
// 0.0.4) with no external dependency. Refloat ships as a single static
// binary, and the exposition format is exactly what scrapers consume,
// independent of the client library that produced it, so a small,
// dependency-free encoder buys ecosystem compatibility without the
// supply-chain surface of a metrics SDK.
//
// Samples may be added in any order; the encoder groups them by metric
// family (each family's HELP/TYPE emitted once, its samples contiguous, as
// the format requires) and produces deterministic output.
package metrics

import (
	"sort"
	"strconv"
	"strings"
)

type Label struct{ Name, Value string }

type sample struct {
	labels []Label
	value  float64
}

type family struct {
	help    string
	typ     string
	order   int
	samples []sample
}

// Encoder accumulates metric families and renders them on demand.
type Encoder struct {
	fams map[string]*family
	next int
}

func New() *Encoder { return &Encoder{fams: map[string]*family{}} }

// Gauge adds a gauge sample. The first call for a name fixes its HELP and
// TYPE and its position in the output.
func (e *Encoder) Gauge(name, help string, value float64, labels ...Label) {
	e.add(name, help, "gauge", value, labels)
}

// Counter adds a counter sample.
func (e *Encoder) Counter(name, help string, value float64, labels ...Label) {
	e.add(name, help, "counter", value, labels)
}

func (e *Encoder) add(name, help, typ string, value float64, labels []Label) {
	f := e.fams[name]
	if f == nil {
		f = &family{help: help, typ: typ, order: e.next}
		e.next++
		e.fams[name] = f
	}
	f.samples = append(f.samples, sample{labels: labels, value: value})
}

// String renders the exposition text: families in first-seen order, and
// samples within each family sorted for stable, diff-friendly output.
func (e *Encoder) String() string {
	names := make([]string, 0, len(e.fams))
	for n := range e.fams {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool { return e.fams[names[i]].order < e.fams[names[j]].order })

	var b strings.Builder
	for _, name := range names {
		f := e.fams[name]
		if f.help != "" {
			b.WriteString("# HELP ")
			b.WriteString(name)
			b.WriteByte(' ')
			b.WriteString(escapeHelp(f.help))
			b.WriteByte('\n')
		}
		b.WriteString("# TYPE ")
		b.WriteString(name)
		b.WriteByte(' ')
		b.WriteString(f.typ)
		b.WriteByte('\n')

		lines := make([]string, len(f.samples))
		for i, s := range f.samples {
			lines[i] = renderSample(name, s)
		}
		sort.Strings(lines)
		for _, l := range lines {
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func renderSample(name string, s sample) string {
	var b strings.Builder
	b.WriteString(name)
	if len(s.labels) > 0 {
		ls := append([]Label(nil), s.labels...)
		sort.Slice(ls, func(i, j int) bool { return ls[i].Name < ls[j].Name })
		b.WriteByte('{')
		for i, l := range ls {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(l.Name)
			b.WriteString(`="`)
			b.WriteString(escapeLabel(l.Value))
			b.WriteByte('"')
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(strconv.FormatFloat(s.value, 'g', -1, 64))
	return b.String()
}

// HELP text escapes backslash and newline (not the double quote).
func escapeHelp(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(s)
}

// Label values escape backslash, double quote, and newline.
func escapeLabel(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

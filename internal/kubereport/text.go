// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package kubereport

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

func (r Report) write(w io.Writer, asJSON bool) error {
	out := r.text()
	if asJSON {
		data, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		out = visibleJSON(string(data)) + "\n"
	}
	_, err := io.WriteString(w, out)
	return err
}

// visible replaces every character that is not printable with its escape,
// so that a name or a message from the cluster cannot break a line, move
// the cursor or change the direction of the text.
func visible(text string) string {
	var b strings.Builder
	for _, r := range text {
		if unicode.IsPrint(r) && r != unicode.ReplacementChar {
			b.WriteRune(r)
		} else {
			writeEscape(&b, r)
		}
	}
	return b.String()
}

// visibleJSON escapes what is not ASCII. Outside its strings JSON has none,
// and a reader decodes the same strings.
func visibleJSON(text string) string {
	var b strings.Builder
	for _, r := range text {
		if r == '\n' || (r >= ' ' && r <= '~') {
			b.WriteRune(r)
		} else {
			writeEscape(&b, r)
		}
	}
	return b.String()
}

func writeEscape(b *strings.Builder, r rune) {
	for _, unit := range utf16.Encode([]rune{r}) {
		fmt.Fprintf(b, `\u%04x`, unit)
	}
}

// page is the text report. printf is the only way to write to it.
type page struct{ b strings.Builder }

// printf formats like fmt.Sprintf, with every string made visible. format
// is a constant.
func (p *page) printf(format string, args ...any) {
	for i, arg := range args {
		if s, ok := arg.(string); ok {
			args[i] = visible(s)
		}
	}
	fmt.Fprintf(&p.b, format, args...)
}

func (r Report) text() string {
	var p page
	p.printf("Recovery report for namespace %s (experimental)\n", r.Namespace)
	p.printf("  Not a restore test: nothing was restored and no backup was opened.\n")
	for _, warning := range r.ConnectionWarnings {
		p.printf("  WARNING: %s\n", warning)
	}
	switch {
	case r.unread:
		p.printf("  NOTHING READ: this report says nothing about the namespace.\n")
	case r.empty:
		p.printf("  NOTHING FOUND: the namespace is empty or does not exist; the API answers the same for both.\n")
	case !r.Complete:
		p.printf("  INCOMPLETE: some of it could not be read or judged, as marked below.\n")
	}

	if len(r.NotRead) > 0 {
		p.printf("\nNot read\n")
		for _, n := range r.NotRead {
			where := "cluster-wide"
			if n.Namespace != "" {
				where = "in " + n.Namespace
			}
			p.printf("  %s %s: %s\n    so %s\n", n.Resource, where, n.Reason, n.Effect)
		}
	}
	if r.unread || r.empty {
		return p.b.String()
	}

	r.writeClaims(&p)
	r.writeTargets(&p)
	r.writeReferences(&p, "Secrets", r.Secrets)
	r.writeReferences(&p, "ConfigMaps", r.ConfigMaps)
	if len(r.Secrets)+len(r.ConfigMaps) > 0 {
		p.printf("  No volume backup holds these. They were not read, and may be kept elsewhere, in Git for instance.\n")
	}

	if r.section(&p, "What looks like a secret written in a manifest (values not shown)", len(r.Literals)) {
		for _, l := range r.Literals {
			p.printf("  %s, container %s: %s\n", l.Workload, l.Container, l.Where)
		}
		p.printf("  No volume backup holds the manifests.\n")
	}

	if r.section(&p, "Databases (recognised by image name)", len(r.Databases)) {
		for _, d := range r.Databases {
			claims := "no claim"
			if len(d.Claims) > 0 {
				claims = "claims " + strings.Join(d.Claims, ", ")
			}
			p.printf("  %s: %s, %s; dump age UNKNOWN\n", d.Workload, d.Engine, claims)
		}
		p.printf("  No volume was opened: whether a dump exists, and how old it is, is not known.\n")
	}

	if r.section(&p, "Volumes that are not claims (backups not checked)", len(r.OtherVolumes)) {
		for _, v := range r.OtherVolumes {
			p.printf("  %s: %s (%s)\n", v.Workload, v.Volume, v.Type)
		}
	}

	p.printf(`
Limits
  Only a restore proves a backup. A recorded backup may be damaged or incomplete.
  DaemonSets, Jobs, CronJobs and workloads of operators are seen through their pods: one without a pod now is missing here.
  Services, Ingresses, other manifests and the Secrets they name are not listed.
`)
	return p.b.String()
}

// section writes the title of a list that comes from the workloads, with
// what is missing of it, and reports whether it has entries to show.
func (r Report) section(p *page, title string, entries int) bool {
	switch {
	case r.noWorkloads:
		p.printf("\n%s: NOT READ\n", title)
		return false
	case r.partial:
		p.printf("\n%s (INCOMPLETE, some workloads were not read)\n", title)
		if entries == 0 {
			p.printf("  none in what was read\n")
		}
	default:
		p.printf("\n%s\n", title)
		if entries == 0 {
			p.printf("  none\n")
		}
	}
	return entries > 0
}

func (r Report) writeClaims(p *page) {
	title := "Claims of the workloads"
	if r.Claims != nil {
		count := map[string]int{}
		for _, c := range r.Claims {
			count[c.State]++
		}
		title = fmt.Sprintf("Claims of the workloads (%d: %d with a completed backup recorded, %d with none, %d unknown)",
			len(r.Claims), count[StateBackup], count[StateNoBackup], count[StateUnknown])
	}
	if r.section(p, title, len(r.Claims)) {
		r.writeClaimLines(p, r.Claims)
	}

	const unused = "Claims that no workload seen here uses"
	switch {
	case r.UnusedClaims == nil:
		p.printf("\n%s: NOT READ\n", unused)
		return
	case r.partial:
		p.printf("\n%s (INCOMPLETE, a workload that was not read may use them)\n", unused)
	default:
		p.printf("\n%s\n", unused)
	}
	if len(r.UnusedClaims) == 0 {
		p.printf("  none\n")
	}
	r.writeClaimLines(p, r.UnusedClaims)
}

func (r Report) writeClaimLines(p *page, claims []Claim) {
	for _, c := range claims {
		label, detail := "UNKNOWN", c.Reason
		newer := ""
		if n := c.NewerNotCompleted; n != nil {
			newer = "the newest is in state " + n.NewestState
		}
		switch c.State {
		case StateBackup:
			label, detail = "recorded", "time of the data NOT RECORDED"
			if t := c.Backup.DataTime; t != nil {
				detail = "data of " + r.when(*t)
			}
			if c.Backup.SizeBytes > 0 {
				detail += ", " + sizeString(c.Backup.SizeBytes)
			}
			if c.Target != "" {
				detail += ", target " + c.Target
			}
		case StateNoBackup:
			label, detail = "NO BACKUP", c.Source+" records no completed backup"
			if newer != "" {
				detail += " (" + c.Reason + "; " + newer + ")"
			}
		}
		p.printf("  %-9s  %s: %s\n", label, c.Name, detail)
		if c.State == StateBackup && newer != "" {
			count := "1 newer backup"
			if c.NewerNotCompleted.Count > 1 {
				count = fmt.Sprintf("%d newer backups", c.NewerNotCompleted.Count)
			}
			p.printf("             WARNING: %s did not complete; %s\n", count, newer)
		}
		for _, doubt := range c.Doubts {
			p.printf("             WARNING: %s\n", doubt)
		}
		if len(c.UsedBy) > 0 {
			p.printf("             used by %s\n", strings.Join(c.UsedBy, ", "))
		}
	}
}

func (r Report) writeTargets(p *page) {
	if r.Targets == nil {
		p.printf("\nBackup targets: NOT READ\n")
		return
	}
	p.printf("\nBackup targets\n")
	if len(r.Targets) == 0 {
		p.printf("  none known for these claims\n")
	}
	for _, t := range r.Targets {
		if t.Warning == "" {
			p.printf("  %s: last synced %s\n", t.Name, r.when(*t.LastSync))
			continue
		}
		p.printf("  WARNING    %s: %s\n", t.Name, t.Warning)
		if t.ReportedAvailable {
			p.printf("             It reports itself available, which only describes its last attempt.\n")
		}
		p.printf("             The backups above may no longer be there, or newer ones may be missing.\n")
	}
}

func (r Report) writeReferences(p *page, title string, refs []Reference) {
	r.section(p, title+" the workloads name", len(refs))
	for _, ref := range refs {
		keys := strings.Join(ref.Keys, ", ")
		switch {
		case ref.AllKeys && keys != "":
			keys = "every key, " + keys + " by name"
		case ref.AllKeys:
			keys = "every key"
		}
		p.printf("  %s: %s\n             used by %s\n", ref.Name, keys, strings.Join(ref.UsedBy, ", "))
	}
}

// when renders a time and its age at the time of the report.
func (r Report) when(t time.Time) string {
	stamp := t.Format("2006-01-02 15:04 UTC")
	if age := r.Time.Sub(t); age >= 0 {
		return stamp + " (" + ageString(age) + " ago)"
	}
	return stamp + " (in the future: the clocks disagree)"
}

func ageString(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < 2*time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func sizeString(bytes int64) string {
	const mib = 1 << 20
	if bytes >= 1<<30 {
		return fmt.Sprintf("%.1f GiB", float64(bytes)/(1<<30))
	}
	return fmt.Sprintf("%.1f MiB", float64(bytes)/mib)
}

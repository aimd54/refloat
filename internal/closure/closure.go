// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Package closure computes the recovery closure of a restore: what a
// real restore of a service still needs that no backup contains
// (secrets, unbacked mounts, files restored by hand) and how far apart
// in time the backups it combines are. It is pure: the drill engine
// feeds it facts and gets back findings ranked by what to fix first.
package closure

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Severity ranks a finding by what it means for a real restore.
type Severity string

const (
	// SeverityBlocker: the restore cannot bring the data back until
	// this is fixed.
	SeverityBlocker Severity = "blocker"
	// SeverityGap: a real restore needs something no backup contains,
	// or brings back older data than the rest; the drill worked
	// around it, a human must close it before migrating.
	SeverityGap Severity = "gap"
	// SeverityInfo: something the drill did differently from
	// production or could not prove. No backup change is needed.
	SeverityInfo Severity = "info"
)

// Finding kinds.
const (
	KindSecretRequired    = "secret-required"
	KindUnbackedMount     = "unbacked-mount"
	KindFileMount         = "file-mount"
	KindUnpinnedImage     = "unpinned-image"
	KindRecoveryPointSkew = "recovery-point-skew"
	KindLiveDataDir       = "live-datadir"
	KindDBAuthNotVerified = "db-auth-not-verified"
	KindOutsideMount      = "outside-mount"
	KindOutsideUncertain  = "outside-uncertain"
)

// DefaultMaxSkew is the spread between the oldest and newest source
// tolerated when Input.MaxSkew is zero.
const DefaultMaxSkew = 24 * time.Hour

// Finding is one line of the closure report.
type Finding struct {
	Kind     string   `json:"kind"`
	Severity Severity `json:"severity"`
	Subject  string   `json:"subject"`
	Detail   string   `json:"detail"`
	Fix      string   `json:"fix"`
}

// Secret is an environment variable whose value no backup contains. With
// File set, it is that file in the container, which Var points to when it is
// not empty; Source is the file's host path, empty when unknown.
type Secret struct {
	Container string
	Var       string
	File      string
	Source    string
}

// Mount is a container mount. Source is the host path (bind source or
// volume mountpoint) or, for file mounts, the path inside the snapshot.
type Mount struct {
	Container string
	Dest      string
	Source    string
	Content   Content
}

// Content is what a mount is known to hold.
type Content int

const (
	ContentUnknown    Content = iota // judged by its destination
	ContentPostgres                  // the data directory of a PostgreSQL server
	ContentMySQL                     // the data directory of a MariaDB or MySQL server
	ContentNoDatabase                // nothing of the container's database
)

// dumpTool names the program that dumps the database kept in the mount, or
// "" when it holds none.
func (m Mount) dumpTool() string {
	switch m.Content {
	case ContentPostgres:
		return "pg_dump"
	case ContentMySQL:
		return mysqlDumpTools
	case ContentNoDatabase:
		return ""
	}
	return dumpToolFor(m.Dest)
}

// Image is an image reference that carries no digest.
type Image struct {
	Container string
	Ref       string
}

// Source is one backup the restore used. Time is when its data was
// captured: the snapshot time for a restored directory, the file
// modification time for a database dump. Dump marks the database dump, and
// Container the server it was loaded into, empty when unknown.
type Source struct {
	Label      string
	Path       string
	SnapshotID string
	Time       time.Time
	Dump       bool
	Container  string
}

// DataDir is a database restored from a file copy of its data directory.
// DumpTool names the program that would dump it.
type DataDir struct {
	Container string
	DumpTool  string
}

// Outside is a container that is not part of the restored service and
// that the service needs, or may need when Uncertain. Name is the
// container name or project/service. Reason is a verb phrase whose subject
// is the container. NeededBy is the member that needs it, empty when the
// user named it. Unbacked lists the mounts no backup covers.
type Outside struct {
	Name      string
	Reason    string
	NeededBy  string
	Uncertain bool
	Unbacked  []Mount
}

// Input is everything the drill learned about one service's restore.
type Input struct {
	Service        string
	Secrets        []Secret
	Unmapped       []Mount   // mounts no backup mapping covers
	FileMounts     []Mount   // mounts whose backup is a single file
	UnpinnedImages []Image   // images observed without a digest
	Sources        []Source  // backups the restore used
	LiveDataDirs   []DataDir // database containers restored from a data dir copy with no dump
	AuthRelaxed    []string  // database containers the drill opened to placeholder passwords
	Outside        []Outside // containers outside the service that it needs
	MaxSkew        time.Duration
}

// Report is the recovery closure of one service.
type Report struct {
	Service       string        `json:"service"`
	RecoveryPoint time.Time     `json:"recovery_point,omitzero"` // oldest source time
	Skew          time.Duration `json:"skew_ns"`                 // newest minus oldest source time
	Findings      []Finding     `json:"findings"`
}

// Build turns the drill's facts into ranked findings.
func Build(in Input) Report {
	r := Report{Service: in.Service, Findings: []Finding{}}
	hasDump := func(container string) bool {
		return slices.ContainsFunc(in.Sources, func(s Source) bool {
			return s.Dump && (s.Container == "" || s.Container == container)
		})
	}

	for _, s := range in.Secrets {
		if s.File != "" {
			r.Findings = append(r.Findings, missingSecretFile(s))
			continue
		}
		what := secretName(s.Var)
		r.Findings = append(r.Findings, Finding{
			Kind: KindSecretRequired, Severity: SeverityGap,
			Subject: s.Container + " " + s.Var,
			Detail:  fmt.Sprintf("%s needs %s, and no backup contains it: the drill ran with a placeholder.", s.Container, what),
			Fix:     fmt.Sprintf("Keep %s for %s in your password manager; a real restore must set it again.", what, s.Container),
		})
	}
	for _, m := range in.Unmapped {
		if HostSystemPath(m.Source) {
			continue
		}
		r.Findings = append(r.Findings, unbackedMount(m, hasDump(m.Container)))
	}
	for _, m := range in.FileMounts {
		r.Findings = append(r.Findings, Finding{
			Kind: KindFileMount, Severity: SeverityGap,
			Subject: m.Container + " " + m.Dest,
			Detail: fmt.Sprintf("%s mount %s comes from %s, which your backup holds as a single file (or an empty folder). "+
				"The drill cannot mount that as a volume, so %s started from the image default.", m.Container, m.Dest, m.Source, m.Container),
			Fix: fmt.Sprintf("On the new box copy %s out of your backup by hand, "+
				"or mount its parent folder instead of the file.", m.Source),
		})
	}
	for _, img := range in.UnpinnedImages {
		r.Findings = append(r.Findings, Finding{
			Kind: KindUnpinnedImage, Severity: SeverityGap,
			Subject: img.Container,
			Detail: fmt.Sprintf("%s runs %s with no recorded digest. On a new box that tag can pull a newer version "+
				"than the one that wrote your data.", img.Container, img.Ref),
			Fix: fmt.Sprintf("Pin %s to the digest you run today (image: name@sha256:<digest>) in your compose file before you migrate.", img.Container),
		})
	}
	for _, dir := range in.LiveDataDirs {
		name := dir.Container
		r.Findings = append(r.Findings, Finding{
			Kind: KindLiveDataDir, Severity: SeverityGap,
			Subject: name,
			Detail: fmt.Sprintf("%s was restored from a file copy of its data directory and no database dump exists. "+
				"A copy taken while the database runs can boot and pass checks yet hold half-written pages.", name),
			Fix: fmt.Sprintf("Schedule a %s of %s into a backed-up folder before each backup, or stop %s while the backup runs.", dir.DumpTool, name, name),
		})
	}
	for _, name := range in.AuthRelaxed {
		r.Findings = append(r.Findings, Finding{
			Kind: KindDBAuthNotVerified, Severity: SeverityInfo,
			Subject: name,
			Detail: fmt.Sprintf("The drill opened %s to the placeholder password it gave your apps, because no backup holds the real ones. "+
				"Whether your apps' saved database passwords still match was not tested.", name),
			Fix: "Keep the database passwords in your password manager and set them exactly as before on the new box.",
		})
	}
	for _, o := range in.Outside {
		r.Findings = append(r.Findings, outsideFindings(o)...)
	}

	if oldest, newest, ok := timeRange(in.Sources); ok {
		r.RecoveryPoint = oldest.Time.UTC()
		r.Skew = newest.Time.Sub(oldest.Time)
		maxSkew := in.MaxSkew
		if maxSkew <= 0 {
			maxSkew = DefaultMaxSkew
		}
		if r.Skew > maxSkew {
			r.Findings = append(r.Findings, Finding{
				Kind: KindRecoveryPointSkew, Severity: SeverityGap,
				Subject: oldest.Label,
				Detail: fmt.Sprintf("The %s is %s older than the %s: a restore pairs data from %s with data from %s.",
					oldest.Label, humanDuration(r.Skew), newest.Label,
					oldest.Time.UTC().Format("2006-01-02"), newest.Time.UTC().Format("2006-01-02")),
				Fix: "Back up this service in one job (dump the database first, then snapshot every path in the same backup run) " +
					"so all of its data shares one recovery point.",
			})
		}
	}

	sortFindings(r.Findings)
	return r
}

// missingSecretFile reports a secret that a container reads from a file.
func missingSecretFile(s Secret) Finding {
	f := Finding{Kind: KindSecretRequired, Severity: SeverityGap, Subject: s.Container + " " + cmp.Or(s.Var, s.File)}
	named, source := "", ""
	if s.Var != "" {
		named = " (" + s.Var + ")"
	}
	backUp := ""
	if s.Source != "" {
		source = ", host path " + s.Source + ","
		backUp = ", or add " + s.Source + " to an encrypted backup"
	}
	f.Detail = fmt.Sprintf("%s reads a secret from the file %s%s%s and no backup contains it: the drill put a placeholder there.",
		s.Container, s.File, named, source)
	f.Fix = fmt.Sprintf("Keep the content of %s in your password manager%s; a real restore must create the file again.", s.File, backUp)
	return f
}

// timeRange returns the oldest and newest sources that carry a time.
// Ties break by label so the report is deterministic.
func timeRange(sources []Source) (oldest, newest Source, ok bool) {
	for _, s := range sources {
		if s.Time.IsZero() {
			continue
		}
		if !ok {
			oldest, newest, ok = s, s, true
			continue
		}
		if s.Time.Before(oldest.Time) || (s.Time.Equal(oldest.Time) && s.Label < oldest.Label) {
			oldest = s
		}
		if s.Time.After(newest.Time) || (s.Time.Equal(newest.Time) && s.Label < newest.Label) {
			newest = s
		}
	}
	return oldest, newest, ok
}

// humanDuration renders a duration the way a person says it: whole
// days from two days up, whole hours from two hours up, else minutes.
func humanDuration(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return plural(int(d/(24*time.Hour)), "day")
	case d >= 2*time.Hour:
		return plural(int(d/time.Hour), "hour")
	case d >= time.Minute:
		return plural(int(d/time.Minute), "minute")
	default:
		return "less than a minute"
	}
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// Count returns how many findings have the given severity.
func (r Report) Count(s Severity) int {
	n := 0
	for _, f := range r.Findings {
		if f.Severity == s {
			n++
		}
	}
	return n
}

// Text renders the report for people: the recovery point, then the
// findings grouped by severity, each with its fix.
func (r Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Recovery closure report for %s\n", r.Service)
	if r.RecoveryPoint.IsZero() {
		b.WriteString("Recovery point: unknown, no backup snapshot was resolved.\n")
	} else {
		fmt.Fprintf(&b, "Recovery point: %s, the oldest backup this restore used.\n",
			r.RecoveryPoint.UTC().Format("2006-01-02 15:04 UTC"))
		if r.Skew > 0 {
			fmt.Fprintf(&b, "The backups it combines span %s.\n", humanDuration(r.Skew))
		}
	}
	if len(r.Findings) == 0 {
		b.WriteString("No closure findings.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "%s, %s, %s.\n", plural(r.Count(SeverityBlocker), "blocker"),
		plural(r.Count(SeverityGap), "gap"), plural(r.Count(SeverityInfo), "note"))
	sections := []struct {
		severity Severity
		title    string
	}{
		{SeverityBlocker, "Blockers: the restore cannot bring your data back until you fix these."},
		{SeverityGap, "Gaps: close these before you rely on this restore."},
		{SeverityInfo, "Notes: worth knowing, no backup change needed."},
	}
	for _, sec := range sections {
		if r.Count(sec.severity) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s\n", sec.title)
		for _, f := range r.Findings {
			if f.Severity == sec.severity {
				fmt.Fprintf(&b, "  - %s\n    Fix: %s\n", f.Detail, f.Fix)
			}
		}
	}
	return b.String()
}

// unbackedMount rates a mount no backup covers. A postgres, MariaDB or
// MySQL data dir with no dump means the database itself is unrecoverable;
// with a dump the drill rebuilt it from the dump, which is the reliable
// setup. L4 loads no dump into other engines, so their data dirs are
// ordinary unbacked mounts.
func unbackedMount(m Mount, hasDump bool) Finding {
	f := Finding{Kind: KindUnbackedMount, Subject: m.Container + " " + m.Dest}
	where := m.Dest
	if m.Source != "" {
		where = fmt.Sprintf("%s (host path %s)", m.Dest, m.Source)
	}
	backupPath := m.Source
	if backupPath == "" {
		backupPath = m.Dest
	}
	dumpTool := m.dumpTool()
	switch {
	case dumpTool != "" && !hasDump:
		f.Severity = SeverityBlocker
		f.Detail = fmt.Sprintf("%s keeps its database in %s, which is in no backup, and no dump of it was found: "+
			"a restore brings back an empty database.", m.Container, where)
		f.Fix = fmt.Sprintf("Schedule a %s of %s into a folder your backup covers, or back up %s with the database stopped.",
			dumpTool, m.Container, backupPath)
	case dumpTool != "":
		f.Severity = SeverityInfo
		f.Detail = fmt.Sprintf("%s keeps its database in %s, which is in no backup; the drill rebuilt it from the database dump instead.",
			m.Container, where)
		f.Fix = "Nothing to do while the dump job keeps running: restoring from a dump is the reliable way."
	default:
		f.Severity = SeverityGap
		f.Detail = fmt.Sprintf("%s mount %s is in no backup: the drill started it from the image defaults.", m.Container, where)
		f.Fix = fmt.Sprintf("Add %s to a backup, or confirm in Refloat that it holds nothing you need.", backupPath)
	}
	return f
}

const mysqlDumpTools = "mariadb-dump or mysqldump"

// dumpToolFor names the program that dumps the database kept in dest, or
// "" when dest is not a PostgreSQL, MariaDB or MySQL data directory.
func dumpToolFor(dest string) string {
	switch {
	case strings.HasPrefix(dest, "/var/lib/postgresql"):
		return "pg_dump"
	case dest == "/var/lib/mysql" || strings.HasPrefix(dest, "/var/lib/mysql/"):
		return mysqlDumpTools
	}
	return ""
}

// outsideFindings reports a container outside the service: one gap per
// unbacked mount, or one note when the dependency is uncertain. Dumps of an
// outside database are not searched for, so its data directory is a gap
// and never a blocker.
func outsideFindings(o Outside) []Finding {
	if o.Uncertain {
		return []Finding{{
			Kind: KindOutsideUncertain, Severity: SeverityInfo,
			Subject: o.Name,
			Detail:  fmt.Sprintf("%s %s. This rehearsal did not check it.", o.Name, o.Reason),
			Fix:     fmt.Sprintf("If %s needs it, run again with --needs %s.", o.NeededBy, o.Name),
		}}
	}
	needed := fmt.Sprintf("%s appears to depend on %s, which this rehearsal did not start.", o.NeededBy, o.Name)
	if o.NeededBy == "" {
		needed = fmt.Sprintf("You named %s as needed, and this rehearsal did not start it.", o.Name)
	}
	var out []Finding
	for _, m := range o.Unbacked {
		f := Finding{
			Kind: KindOutsideMount, Severity: SeverityGap,
			Subject: o.Name + " " + m.Dest,
			Detail: fmt.Sprintf("%s Its mount %s (host path %s) is in no recent snapshot of the repositories you gave.",
				needed, m.Dest, m.Source),
			Fix: fmt.Sprintf("Add %s to a backup, or plan how the new box gets its own %s.", m.Source, o.Name),
		}
		if tool := dumpToolFor(m.Dest); tool != "" {
			f.Detail += " Refloat did not look for a dump of that database."
			f.Fix = fmt.Sprintf("Schedule a %s of %s into a folder your backup covers.", tool, o.Name)
		}
		out = append(out, f)
	}
	return out
}

// HostSystemPath reports host paths a container borrows from the
// machine it runs on (clock, docker socket, kernel interfaces). The new
// box has its own, so they never belong in a backup.
func HostSystemPath(p string) bool {
	switch p {
	case "/etc/localtime", "/etc/timezone", "/var/run/docker.sock", "/run/docker.sock":
		return true
	}
	for _, dir := range []string{"/proc", "/sys", "/dev", "/run", "/var/run"} {
		if p == dir || strings.HasPrefix(p, dir+"/") {
			return true
		}
	}
	return false
}

// secretName names a secret for people. The drill records a secret
// found in an entrypoint, a command or a CMD-SHELL healthcheck under
// the pseudo-names (entrypoint), (cmd) and (healthcheck); every other
// name is an environment variable.
func secretName(v string) string {
	switch v {
	case "(entrypoint)":
		return "the secret in its entrypoint"
	case "(cmd)":
		return "the secret in its command"
	case "(healthcheck)":
		return "the secret in its healthcheck"
	}
	return v
}

func severityRank(s Severity) int {
	switch s {
	case SeverityBlocker:
		return 0
	case SeverityGap:
		return 1
	default:
		return 2
	}
}

// sortFindings orders blockers, gaps, then info; within a severity by
// subject, then kind and detail so the output is fully deterministic.
func sortFindings(fs []Finding) {
	slices.SortStableFunc(fs, func(a, b Finding) int {
		return cmp.Or(
			cmp.Compare(severityRank(a.Severity), severityRank(b.Severity)),
			strings.Compare(a.Subject, b.Subject),
			strings.Compare(a.Kind, b.Kind),
			strings.Compare(a.Detail, b.Detail),
		)
	})
}

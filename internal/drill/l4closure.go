// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aimd54/refloat/internal/closure"
)

// closureInput gathers the recovery closure facts from the resurrection
// plan, the dump discovery and authRelaxed, the database servers runL4
// started with relaxed logins (rc.metrics["db_auth_relaxed"]). It
// is pure (no docker, no backup tool) so it is unit-tested without a daemon.
// authRelaxed must come from the run: relaxesDBAuth() on the plan is
// only a prediction until runL4 has read the image defaults.
func closureInput(service string, plan *l4Plan, dump *dumpCandidate, authRelaxed []string) closure.Input {
	in := closure.Input{Service: service, Unmapped: plan.unmappedMounts(), AuthRelaxed: authRelaxed}
	server, _ := plan.dumpServer(dump) // nil when several could take it
	labels := map[string]string{}      // drill volume name -> "<container> data at <dest>"
	for i := range plan.Containers {
		ct := &plan.Containers[i]
		for _, name := range ct.Placeholder {
			in.Secrets = append(in.Secrets, closure.Secret{Container: ct.Name, Var: name})
		}
		if ref := ct.imageRef(); ref != "" && !strings.Contains(ref, "@sha256:") {
			in.UnpinnedImages = append(in.UnpinnedImages, closure.Image{Container: ct.Name, Ref: ref})
		}
		if (ct.isPostgres() || ct.relaxesMySQLAuth()) && plan.restoredServerData(*ct) && (server == nil || server.Name != ct.Name) {
			dir := closure.DataDir{Container: ct.Name, DumpTool: "pg_dump"}
			if !ct.isPostgres() {
				dir.DumpTool = "mariadb-dump or mysqldump"
			}
			in.LiveDataDirs = append(in.LiveDataDirs, dir)
		}
		for _, dest := range slices.Sorted(maps.Keys(plan.mounts[ct.Name])) {
			vol := plan.volume(plan.mounts[ct.Name][dest])
			if vol == nil || vol.secretFile && vol.dropped {
				continue // reported with the secret files
			}
			if vol.dropped {
				in.FileMounts = append(in.FileMounts, closure.Mount{Container: ct.Name, Dest: dest, Source: vol.DumpPath})
			} else if labels[vol.Name] == "" {
				labels[vol.Name] = fmt.Sprintf("%s data at %s", ct.Name, dest)
			}
		}
	}
	for _, f := range plan.secretFiles {
		if f.missing {
			in.Secrets = append(in.Secrets, closure.Secret{
				Container: f.Container, Var: strings.Join(f.Vars, ", "), File: f.Path, Source: f.Source,
			})
		}
	}
	for _, vol := range plan.Volumes {
		if label := labels[vol.Name]; label != "" && !vol.snapshotTime.IsZero() {
			in.Sources = append(in.Sources, closure.Source{
				Label: label, Path: vol.DumpPath, SnapshotID: vol.snapshotID, Time: vol.snapshotTime,
			})
		}
	}
	// runL4 streams the dump into the first server that takes it unless
	// that server's data dir was restored; only then is it a source.
	if server != nil && !plan.restoredServerData(*server) {
		in.Sources = append(in.Sources, closure.Source{
			Label: "database dump", Path: dump.path, SnapshotID: dump.snapshotID, Time: dump.mtime, Dump: true, Container: server.Name,
		})
	}
	return in
}

// recordClosure stores the recovery closure report in the evidence
// bundle (closure.json for tools, closure.txt for people) and counts its
// findings in the run metrics. runL4 defers it, so a failed drill still
// reports what a real restore would need. The servers reported as
// opened without passwords are the ones runL4 recorded as relaxed.
func recordClosure(rc *runContext, plan *l4Plan, dump *dumpCandidate) {
	relaxed, _ := rc.metrics["db_auth_relaxed"].([]string)
	in := closureInput(rc.service.Name, plan, dump, relaxed)
	in.Outside = rc.outside
	report := closure.Build(in)
	raw, _ := json.MarshalIndent(report, "", "  ")
	_ = rc.evidence.Artifact("closure.json", append(raw, '\n'))
	_ = rc.evidence.Artifact("closure.txt", []byte(report.Text()))
	blockers, gaps := report.Count(closure.SeverityBlocker), report.Count(closure.SeverityGap)
	rc.metrics["closure_blockers"] = blockers
	rc.metrics["closure_gaps"] = gaps
	var missing []string
	for _, f := range plan.secretFiles {
		if f.missing {
			missing = append(missing, f.Container+" "+f.Path)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		rc.metrics["secret_files_missing"] = missing
	}
	rc.evidence.Step("closure", "recovery closure report (closure.txt in this bundle)",
		fmt.Sprintf("%d blocker(s), %d gap(s), %d note(s)", blockers, gaps, report.Count(closure.SeverityInfo)), nil)
}

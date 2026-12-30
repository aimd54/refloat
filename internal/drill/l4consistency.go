// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// pg_amcheck runs amcheck's heap and btree checks across a cluster.
// Flags and supported versions (PostgreSQL 14.0 and later):
// https://www.postgresql.org/docs/current/app-pgamcheck.html
// Exit status is not documented on that page; the end of main() in
// https://github.com/postgres/postgres/blob/REL_17_STABLE/src/bin/pg_amcheck/pg_amcheck.c
// exits 0 when every check passed, 2 when any check reported
// corruption (or errored on a relation), and 1 when it could not run
// its checks at all (connection failure, CREATE EXTENSION failure).

// amcheckCommand checks every connectable database (--all skips
// template0). --install-missing runs CREATE EXTENSION IF NOT EXISTS
// amcheck (a contrib module the official images ship) in the drill
// copy only; production is never touched.
func amcheckCommand(user string) []string {
	return []string{"pg_amcheck", "-U", user, "--all", "--install-missing"}
}

// amcheckVerdict maps pg_amcheck's exit status to the consistency
// metric. Only exit 2 is evidence against the backup; anything else
// means the check could not run, which must not fail a good backup.
func amcheckVerdict(exitCode int, execErr error) string {
	switch {
	case execErr != nil:
		return "skipped"
	case exitCode == 0:
		return "passed"
	case exitCode == 2:
		return "corrupt"
	default:
		return "skipped"
	}
}

// checkPostgresConsistency runs pg_amcheck in a postgres container whose
// data dir was restored from a file-level copy. Such a copy, taken while
// the database ran, can boot and answer probes while holding torn pages.
// runL4 calls it only for servers on the drill pg_hba.conf, so the
// local login as the image's superuser needs no password.
func (e *Engine) checkPostgresConsistency(ctx context.Context, docker *DockerRunner, ctID string, ct l4Container, rc *runContext) error {
	if err := waitPostgresReady(ctx, docker, ctID, ct.pgUser(), ct.pgDB(), 90*time.Second); err != nil {
		if ctx.Err() != nil {
			return failf(FailBudget, "budget exceeded while waiting for %s", ct.Name)
		}
		return failf(FailStart, "database in %s not ready for the consistency check: %v", ct.Name, err)
	}
	if _, code, err := docker.Exec(ctx, ctID, []string{"sh", "-c", "command -v pg_amcheck"}, nil, nil); err != nil || code != 0 {
		rc.metrics["consistency"] = "skipped"
		rc.evidence.Step("consistency",
			fmt.Sprintf("pg_amcheck not found in %s (PostgreSQL 13 or older, or a minimal image); consistency check skipped", ct.Name),
			"", nil)
		return nil
	}

	cmd := amcheckCommand(ct.pgUser())
	start := time.Now()
	out, code, err := execPGClient(ctx, docker, ctID, cmd, nil, nil)
	rc.metrics["consistency_ms"] = time.Since(start).Milliseconds()
	verdict := amcheckVerdict(code, err)
	rc.metrics["consistency"] = verdict
	detail := fmt.Sprintf("%s in %s (data dir restored from a file copy)", strings.Join(cmd, " "), ct.Name)

	switch verdict {
	case "passed":
		rc.evidence.Step("consistency", detail, "no corruption found", nil)
		return nil
	case "corrupt":
		rc.evidence.Step("consistency", detail, out, fmt.Errorf("pg_amcheck found corruption"))
		return failf(FailProbe,
			"pg_amcheck found corruption in the restored data directory of %s: the backup copied a running database; back it up from a dump instead",
			ct.Name)
	default:
		if ctx.Err() != nil {
			return failf(FailBudget, "budget exceeded during the consistency check of %s", ct.Name)
		}
		rc.evidence.Step("consistency", detail+": pg_amcheck could not run its checks; consistency not verified",
			fmt.Sprintf("exit %d: %v %s", code, err, out), nil)
		return nil
	}
}

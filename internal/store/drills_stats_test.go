// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package store

import "testing"

func TestDrillRunCounts(t *testing.T) {
	st := changesTestStore(t)
	svc, _, err := st.EnsureServiceAuto("app")
	if err != nil {
		t.Fatal(err)
	}
	d, err := st.CreateDrill(svc.ID, 1, "0 3 * * *", nil, "", "", "")
	if err != nil {
		t.Fatal(err)
	}

	finish := func(status, failure string) {
		t.Helper()
		r, err := st.CreateDrillRun(d.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.FinishDrillRun(r.ID, status, failure, nil, nil, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	finish("passed", "")
	finish("passed", "")
	finish("failed", "repo_unreachable")
	if _, err := st.CreateDrillRun(d.ID); err != nil { // a still-running one
		t.Fatal(err)
	}

	counts, err := st.DrillRunCounts()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, c := range counts {
		got[c.Status+"/"+c.FailureKind] = c.Count
	}
	if got["passed/"] != 2 {
		t.Errorf("passed = %d; want 2", got["passed/"])
	}
	if got["failed/repo_unreachable"] != 1 {
		t.Errorf("failed/repo_unreachable = %d; want 1", got["failed/repo_unreachable"])
	}
	if got["running/"] != 1 {
		t.Errorf("running = %d; want 1", got["running/"])
	}
}

// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aimd54/refloat/internal/restic"
)

func TestInWindow(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 7, 18, h, m, 0, 0, time.UTC) }
	cases := []struct {
		now        time.Time
		start, end string
		want       bool
	}{
		{at(4, 0), "03:00", "06:00", true},
		{at(2, 59), "03:00", "06:00", false},
		{at(6, 0), "03:00", "06:00", false},
		{at(23, 30), "22:00", "02:00", true}, // wraps midnight
		{at(1, 30), "22:00", "02:00", true},
		{at(12, 0), "22:00", "02:00", false},
		{at(12, 0), "", "", true}, // no window: always allowed
	}
	for _, c := range cases {
		if got := inWindow(c.now, c.start, c.end); got != c.want {
			t.Errorf("inWindow(%s, %s–%s) = %v; want %v", c.now.Format("15:04"), c.start, c.end, got, c.want)
		}
	}
}

func TestClassify(t *testing.T) {
	if got := Classify(failf(FailRepoUnreachable, "x")); got != FailRepoUnreachable {
		t.Errorf("Classify(Failure) = %s", got)
	}
	wrapped := fmt.Errorf("outer: %w", failf(FailProbe, "inner"))
	if got := Classify(wrapped); got != FailProbe {
		t.Errorf("Classify(wrapped) = %s", got)
	}
	if got := Classify(context.DeadlineExceeded); got != FailBudget {
		t.Errorf("Classify(deadline) = %s", got)
	}
	if got := Classify(errors.New("mystery")); got != FailInternal {
		t.Errorf("Classify(unknown) = %s", got)
	}
}

func TestBudgetDefaults(t *testing.T) {
	b := parseBudgets(nil, 2)
	if b.MaxWallClock != "30m" || b.MaxScratchMB != 10*1024 || b.SampleFiles != 5 {
		t.Errorf("L2 defaults = %+v", b)
	}
	b = parseBudgets([]byte(`{"max_wall_clock":"2m","sample_files":9}`), 1)
	if b.MaxWallClock != "2m" || b.SampleFiles != 9 {
		t.Errorf("override = %+v", b)
	}
	if b.wallClock() != 2*time.Minute {
		t.Errorf("wallClock = %s", b.wallClock())
	}
}

func TestEvidenceRedactionAndBundle(t *testing.T) {
	dir := t.TempDir()
	rec, err := newRecorder(dir, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	rec.AddSecret("hunter2-repo-pw")
	rec.Step("check", "restic check with password hunter2-repo-pw", "output mentions hunter2-repo-pw too", nil)
	if err := rec.Artifact("notes.txt", []byte("password is hunter2-repo-pw here")); err != nil {
		t.Fatal(err)
	}
	bundle, err := rec.Close()
	if err != nil {
		t.Fatal(err)
	}

	transcript, err := ReadBundleFile(bundle, "transcript.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(transcript), "hunter2") {
		t.Fatal("transcript leaks a drill-time secret")
	}
	if !strings.Contains(string(transcript), "[REDACTED]") {
		t.Error("transcript should carry redaction markers")
	}
	artifact, err := ReadBundleFile(bundle, "notes.txt")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(artifact), "hunter2") {
		t.Fatal("artifact leaks a drill-time secret")
	}
	if _, err := ReadBundleFile(bundle, "missing.bin"); err == nil {
		t.Error("expected error for missing bundle member")
	}
}

func TestEvidenceTranscriptWriteErrorFailsClose(t *testing.T) {
	rec, err := newRecorder(t.TempDir(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	rec.Step("restore", "first entry", "", nil)
	// A read-only handle makes the next write fail; closing it succeeds.
	writable := rec.steps
	readOnly, err := os.Open(writable.Name())
	if err != nil {
		t.Fatal(err)
	}
	rec.steps = readOnly
	rec.Step("probe", "lost entry", "", nil)
	rec.steps = writable
	readOnly.Close()
	rec.Step("cleanup", "last entry", "", nil)

	if bundle, err := rec.Close(); err == nil || bundle != "" {
		t.Fatalf("Close() = %q, %v; want no bundle and the write error", bundle, err)
	}
}

func TestEvidenceTranscriptCloseErrorFailsClose(t *testing.T) {
	rec, err := newRecorder(t.TempDir(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	rec.Step("restore", "entry", "", nil)
	// Closed early, so the recorder's own close fails.
	if err := rec.steps.Close(); err != nil {
		t.Fatal(err)
	}

	if bundle, err := rec.Close(); !errors.Is(err, os.ErrClosed) || bundle != "" {
		t.Fatalf("Close() = %q, %v; want no bundle and the close error", bundle, err)
	}
}

func TestPickSample(t *testing.T) {
	var entries []restic.LsEntry
	for i := range 100 {
		entries = append(entries, restic.LsEntry{
			Path:  fmt.Sprintf("/data/file-%03d", i),
			MTime: time.Now().Add(-time.Duration(i) * time.Hour),
		})
	}
	sample := pickSample(entries, 5)
	if len(sample) != 5 {
		t.Fatalf("sample size = %d", len(sample))
	}
	// The newest file must always be sampled (recency catches dead backups).
	if sample[0].Path != "/data/file-000" {
		t.Errorf("newest file not first in sample: %s", sample[0].Path)
	}
	small := pickSample(entries[:3], 5)
	if len(small) != 3 {
		t.Errorf("small sample = %d; want all 3", len(small))
	}
}

func TestValidateSchedule(t *testing.T) {
	if err := ValidateSchedule("0 3 * * *"); err != nil {
		t.Errorf("valid cron rejected: %v", err)
	}
	if err := ValidateSchedule("not a cron"); err == nil {
		t.Error("garbage cron accepted")
	}
}

func TestDefaultSchedules(t *testing.T) {
	for level := 0; level <= 4; level++ {
		if err := ValidateSchedule(DefaultSchedule(level)); err != nil {
			t.Errorf("default schedule for L%d invalid: %v", level, err)
		}
	}
}

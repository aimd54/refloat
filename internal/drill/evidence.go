// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Recorder builds the evidence bundle for one drill run: a transcript
// of every step plus captured artifacts, packed into a tar.zst at the
// end. Every write passes the run's redaction set: drill-time secrets
// exist only in memory (design doc, "Drill engine").
type Recorder struct {
	dir      string
	redact   []string
	steps    *os.File
	stepsErr error // first failed transcript write, returned by Close
	failed   bool
	artifact map[string]bool
	onStep   func(step, detail, errText string) // live progress; nil = none
}

type transcriptStep struct {
	TS     string `json:"ts"`
	Step   string `json:"step"`
	Detail string `json:"detail,omitempty"`
	Output string `json:"output,omitempty"`
	Err    string `json:"error,omitempty"`
}

func newRecorder(baseDir, runID string) (*Recorder, error) {
	dir := filepath.Join(baseDir, runID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "transcript.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &Recorder{dir: dir, steps: f, artifact: map[string]bool{}}, nil
}

// AddSecret registers a value to be redacted from everything recorded
// after this call.
func (r *Recorder) AddSecret(value string) { r.AddSecrets([]string{value}) }

// AddSecrets is AddSecret for several values.
func (r *Recorder) AddSecrets(values []string) {
	r.redact = append(r.redact, values...)
	// Longest first, so that a value is not left half redacted by another
	// one that it contains.
	slices.SortFunc(r.redact, func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) })
	r.redact = slices.DeleteFunc(slices.Compact(r.redact), func(s string) bool { return s == "" })
}

func (r *Recorder) scrub(s string) string {
	for _, secret := range r.redact {
		s = strings.ReplaceAll(s, secret, "[REDACTED]")
	}
	return s
}

// scrubCut is scrub for a text that may end in the middle of a secret: the
// start of one at its end goes too.
func (r *Recorder) scrubCut(s string) string {
	s = r.scrub(s)
	longest := 0
	for _, secret := range r.redact {
		for n := min(len(secret)-1, len(s)); n >= minScrubbed && n > longest; n-- {
			if strings.HasSuffix(s, secret[:n]) {
				longest = n
			}
		}
	}
	if longest > 0 {
		return s[:len(s)-longest] + "[REDACTED]"
	}
	return s
}

// maxStepOutput is how much of a step's output the transcript keeps.
const maxStepOutput = 4000

// Step records one transcript entry.
func (r *Recorder) Step(step, detail, output string, err error) {
	entry := transcriptStep{
		TS:     time.Now().UTC().Format(time.RFC3339),
		Step:   step,
		Detail: r.scrub(detail),
		Output: truncate(r.scrub(output), maxStepOutput),
	}
	if err != nil {
		entry.Err = r.scrub(err.Error())
		r.failed = true
	}
	raw, _ := json.Marshal(entry)
	if _, err := fmt.Fprintf(r.steps, "%s\n", raw); err != nil && r.stepsErr == nil {
		r.stepsErr = err
	}
	if r.onStep != nil {
		r.onStep(entry.Step, entry.Detail, entry.Err)
	}
}

// Artifact stores a named file (generated compose.yaml, log tails…)
// in the bundle.
func (r *Recorder) Artifact(name string, content []byte) error {
	name = filepath.Base(name)
	r.artifact[name] = true
	return os.WriteFile(filepath.Join(r.dir, name), []byte(r.scrub(string(content))), 0o600)
}

// Close packs the bundle into <dir>.tar.zst, removes the working dir,
// and returns the bundle path. An incomplete transcript is an error, and
// leaves the working dir unpacked.
func (r *Recorder) Close() (string, error) {
	closeErr := r.steps.Close()
	if r.stepsErr != nil {
		return "", fmt.Errorf("write transcript: %w", r.stepsErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("close transcript: %w", closeErr)
	}

	bundlePath := r.dir + ".tar.zst"
	out, err := os.Create(bundlePath)
	if err != nil {
		return "", err
	}
	defer out.Close()
	zw, err := zstd.NewWriter(out)
	if err != nil {
		return "", err
	}
	tw := tar.NewWriter(zw)

	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		f, err := os.Open(filepath.Join(r.dir, entry.Name()))
		if err != nil {
			continue
		}
		hdr := &tar.Header{Name: entry.Name(), Mode: 0o600, Size: info.Size(), ModTime: info.ModTime()}
		if err := tw.WriteHeader(hdr); err != nil {
			f.Close()
			return "", err
		}
		if _, err := io.Copy(tw, f); err != nil {
			f.Close()
			return "", err
		}
		f.Close()
	}
	if err := tw.Close(); err != nil {
		return "", err
	}
	if err := zw.Close(); err != nil {
		return "", err
	}
	// The bundle is legal evidence of a drill; a swallowed write error
	// here would mean a stamp pointing at a corrupt file.
	if err := out.Close(); err != nil {
		return "", err
	}
	_ = os.RemoveAll(r.dir)
	return bundlePath, nil
}

// ReadBundleFile extracts one file from an evidence bundle.
func ReadBundleFile(bundlePath, name string) ([]byte, error) {
	f, err := os.Open(bundlePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Name == name {
			return io.ReadAll(io.LimitReader(tr, 10<<20))
		}
	}
	return nil, fmt.Errorf("%s not found in bundle", name)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

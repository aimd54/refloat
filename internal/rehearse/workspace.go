// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/aimd54/refloat/internal/graph"
	"github.com/aimd54/refloat/internal/secret"
	"github.com/aimd54/refloat/internal/store"
)

// workspace is the throwaway data dir of one rehearsal: the SQLite
// store and age key the server would keep in REFLOAT_DATA_DIR, plus
// the backup tools' caches, drill scratch and evidence bundles the
// engine writes under it.
type workspace struct {
	dir string
	st  *store.Store
	box *secret.Box
	g   *graph.Service
}

func openWorkspace(log *slog.Logger) (*workspace, error) {
	dir, err := os.MkdirTemp("", "refloat-rehearse-")
	if err != nil {
		return nil, fmt.Errorf("create workspace: %w", err)
	}
	st, err := store.Open(filepath.Join(dir, "refloat.db"))
	if err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("open workspace store: %w", err)
	}
	box, _, err := secret.LoadOrCreate(filepath.Join(dir, "age.key"))
	if err != nil {
		st.Close()
		os.RemoveAll(dir)
		return nil, fmt.Errorf("create workspace key: %w", err)
	}
	g := graph.New(st)
	g.SetLogger(log)
	return &workspace{dir: dir, st: st, box: box, g: g}, nil
}

// putSecret stores a value age-encrypted, as the API does.
func (w *workspace) putSecret(key, value string) error {
	ct, err := w.box.Encrypt([]byte(value))
	if err != nil {
		return err
	}
	return w.st.PutSecret(key, ct)
}

// close deletes the workspace. With keep, the store and the evidence
// stay on disk for inspection, minus every credential: the stored
// secrets, the age key that decrypts them, and the tools' caches and
// connection state.
func (w *workspace) close(keep bool) error {
	if !keep {
		return errors.Join(w.st.Close(), os.RemoveAll(w.dir))
	}
	err := w.st.DeleteSecretsByPrefix("")
	return errors.Join(err, w.st.Close(),
		os.Remove(filepath.Join(w.dir, "age.key")),
		os.RemoveAll(filepath.Join(w.dir, "restic-cache")),
		os.RemoveAll(filepath.Join(w.dir, "borg")),
		os.RemoveAll(filepath.Join(w.dir, "kopia")))
}

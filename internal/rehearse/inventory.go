// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package rehearse

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"github.com/aimd54/refloat/internal/backup/tools"
	"github.com/aimd54/refloat/internal/collect/resticcol"
)

// backendEnvPrefixes name the environment variables backup tools read
// for remote storage: S3, B2, Azure, GCS, Swift and rclone credentials,
// restic's REST server and TLS settings, borg's ssh command, and the
// SSH agent. Each tool's runner passes only PATH, HOME, its own
// settings and the repository's stored env to the binary, so these are
// stored as repo env, like the server's per-repo env.
var backendEnvPrefixes = []string{
	"AWS_", "B2_", "AZURE_", "GOOGLE_", "OS_", "ST_", "RCLONE_",
	"RESTIC_REST_", "RESTIC_CACERT", "RESTIC_TLS_CLIENT_CERT", "BORG_RSH", "SSH_AUTH_SOCK",
}

// backendEnv keeps the backend credential variables of env.
func backendEnv(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || v == "" {
			continue
		}
		for _, prefix := range backendEnvPrefixes {
			if strings.HasPrefix(k, prefix) {
				out[k] = v
				break
			}
		}
	}
	return out
}

// registerRepos stores each repository as kind, with its password and
// backend env age-encrypted, exactly as POST /api/v1/repos does.
func registerRepos(ws *workspace, kind string, uris []string, password string, env map[string]string) error {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, uri := range uris {
		repo, err := ws.st.CreateBackupRepo(kind, uri, keys)
		if err != nil {
			return err
		}
		if err := ws.putSecret(repo.PasswordSecret, password); err != nil {
			return err
		}
		for _, k := range keys {
			if err := ws.putSecret(repo.SecretKeyPrefix()+"env."+k, env[k]); err != nil {
				return err
			}
		}
	}
	return nil
}

// inventory registers the repositories as kind and runs the repository
// collector once: the newest snapshots of each repository, and of each set
// of backed-up paths, become graph nodes that mapping and L4 read. tools.New on the workspace
// keeps each tool's cache inside it.
func inventory(ctx context.Context, ws *workspace, kind string, uris []string, password string, env map[string]string, log *slog.Logger) error {
	if err := registerRepos(ws, kind, uris, password, env); err != nil {
		return fmt.Errorf("register repositories: %w", err)
	}
	opener := tools.New(ws.st, ws.dir)
	if _, err := resticcol.New(ws.st, ws.g, ws.box, opener.Lister, log).Run(ctx); err != nil {
		return fmt.Errorf("inventory the %s repositories: %w", kind, err)
	}
	return nil
}

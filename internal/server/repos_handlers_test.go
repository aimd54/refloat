// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"net/http"
	"testing"
)

func TestCreateRepoKinds(t *testing.T) {
	_, ts, client := newTestEnv(t)
	resp := postJSON(t, client, ts.URL+"/api/v1/auth/setup", map[string]string{"username": "admin", "password": "a-long-password"})
	resp.Body.Close()

	cases := []struct {
		name string
		body map[string]string
		want int
	}{
		{"restic by default", map[string]string{"uri": "/backups/restic", "password": "p"}, http.StatusCreated},
		{"borg", map[string]string{"kind": "borg", "uri": "/backups/borg", "password": "p"}, http.StatusCreated},
		{"unencrypted borg", map[string]string{"kind": "borg", "uri": "/backups/borg-plain"}, http.StatusCreated},
		{"kopia on s3", map[string]string{"kind": "kopia", "uri": "s3:s3.example.com/lab/kopia", "password": "p"}, http.StatusCreated},
		{"kopia with an unknown storage", map[string]string{"kind": "kopia", "uri": "sftp:host:/x", "password": "p"}, http.StatusBadRequest},
		{"restic without a password", map[string]string{"uri": "/backups/r2"}, http.StatusBadRequest},
		{"unknown kind", map[string]string{"kind": "duplicati", "uri": "/x", "password": "p"}, http.StatusBadRequest},
	}
	for _, c := range cases {
		resp := postJSON(t, client, ts.URL+"/api/v1/repos", c.body)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: status %d; want %d", c.name, resp.StatusCode, c.want)
		}
	}
}

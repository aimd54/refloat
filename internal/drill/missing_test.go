// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"strings"
	"testing"
)

func TestMissingFile(t *testing.T) {
	ct := l4Container{Name: "app", Env: []string{
		"API_TOKEN_FILE=" + l4Placeholder, "CONFIG_FILE=/etc/app/conf", "PLAIN=/etc/app/plain",
	}, Mounts: []l4Mount{{Dest: "/run/secrets/token"}, {Dest: "/etc/app/conf"}, {Dest: "/data"}, {Dest: "/kept"}}}
	plan := &l4Plan{
		Volumes: []*l4Volume{{Name: "v0", dropped: true}, {Name: "v1"}},
		mounts:  map[string]map[string]string{"app": {"/etc/app/conf": "v0", "/kept": "v1"}},
	}
	for _, tc := range []struct{ name, log, want string }{
		{"shell", "entrypoint.sh: line 21: /etc/app/conf: No such file or directory\n", "CONFIG_FILE points to /etc/app/conf,"},
		{"go", "open /etc/app/conf: no such file or directory", "CONFIG_FILE points to /etc/app/conf,"},
		{"hidden", "line 21: " + l4Placeholder + ": No such file or directory",
			"API_TOKEN_FILE points to a file that is not in the sandbox (not restored: /run/secrets/token, /etc/app/conf)"},
		{"another file", "open /etc/app/conf.d: no such file or directory", ""},
		{"another variable", "open /etc/app/plain: no such file or directory", ""},
		{"another error", "open /etc/app/conf: permission denied", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := plan.missingFile(ct, tc.log)
			if tc.want == "" && got != "" || !strings.HasPrefix(got, tc.want) {
				t.Errorf("missingFile = %q; want %q", got, tc.want)
			}
		})
	}
}

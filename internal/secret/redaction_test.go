// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package secret

import "testing"

func TestRedaction(t *testing.T) {
	cases := []struct {
		name, value, want string
	}{
		{"DATABASE_PASSWORD", "hunter2", Redacted},
		{"db_password", "hunter2", Redacted},
		{"RESTIC_PASSWORD", "pw", Redacted},
		{"API_TOKEN", "t", Redacted},
		{"AWS_SECRET_ACCESS_KEY", "k", Redacted},
		{"JWT_SIGNING_KEY", "k", Redacted},
		{"OAUTH_CLIENT_SECRET", "s", Redacted},
		{"BASIC_AUTH", "u:p", Redacted},
		// Short "PASS" spellings are as common as PASSWORD in compose files:
		{"DB_PASS", "hunter2", Redacted},
		{"PAPERLESS_DBPASS", "hunter2", Redacted},
		{"SMTP_PASS", "hunter2", Redacted},
		// Greedy false positives are accepted by design (safe direction):
		{"KEYCLOAK_URL", "http://keycloak:8080", Redacted},
		{"FTP_PASSIVE_PORTS", "30000-30009", Redacted},
		// Non-sensitive values survive:
		{"DATABASE_URL", "postgres://db:5432/app", "postgres://db:5432/app"},
		{"PUID", "1000", "1000"},
		{"TZ", "Etc/UTC", "Etc/UTC"},
		{"VIRTUAL_HOST", "photos.lan", "photos.lan"},
		// Empty values stay empty rather than becoming a marker:
		{"EMPTY_PASSWORD", "", ""},
	}
	for _, c := range cases {
		if got := RedactEnvValue(c.name, c.value); got != c.want {
			t.Errorf("RedactEnvValue(%s) = %q; want %q", c.name, got, c.want)
		}
	}
}

func TestSanitizeText(t *testing.T) {
	cases := []struct{ in, want string }{
		// Inline assignments with sensitive names lose their values.
		{"export PGPASSWORD=hunter2; pg_dump -h db", "export PGPASSWORD=" + Redacted + "; pg_dump -h db"},
		{"--admin-password=x --port=5432", "--admin-password=" + Redacted + " --port=5432"},
		{"ACCESS_TOKEN=abc123 ./run.sh", "ACCESS_TOKEN=" + Redacted + " ./run.sh"},
		// Quoted values are values too.
		{"PGPASSWORD='hunter2' psql -h db", "PGPASSWORD=" + Redacted + " psql -h db"},
		// A sensitive flag followed by its value as the next word.
		{"redis-server --requirepass hunter2 --port 6379", "redis-server --requirepass " + Redacted + " --port 6379"},
		{"mysqldump --password \"hunter2\" app", "mysqldump --password " + Redacted + " app"},
		{"--requirepass=hunter2", "--requirepass=" + Redacted},
		// The next word is a flag, not a value: nothing to hide.
		{"pg_dump --no-password -h db app", "pg_dump --no-password -h db app"},
		// Client tools whose password flag has no sensitive name.
		{"redis-cli -h cache -a hunter2 ping", "redis-cli -h cache -a " + Redacted + " ping"},
		{"mysqladmin ping -uroot -phunter2", "mysqladmin ping -uroot -p" + Redacted},
		{"mysqladmin ping -h localhost -P 3306", "mysqladmin ping -h localhost -P 3306"},
		// URL userinfo credentials are masked, hostname survives.
		{"psql postgres://demo:pw@db:5432/app", "psql postgres://demo:" + Redacted + "@db:5432/app"},
		// Harmless assignments and plain text survive untouched.
		{"LOG_LEVEL=debug nginx -g 'daemon off;'", "LOG_LEVEL=debug nginx -g 'daemon off;'"},
		{"while true; do sleep 300; done", "while true; do sleep 300; done"},
	}
	for _, c := range cases {
		if got := SanitizeText(c.in); got != c.want {
			t.Errorf("SanitizeText(%q) = %q; want %q", c.in, got, c.want)
		}
	}
}

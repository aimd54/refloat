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

func TestURLCredentials(t *testing.T) {
	const r = Redacted
	for _, c := range []struct{ in, want string }{
		{"http://bob:pw@h/x", "http://bob:" + r + "@h/x"},
		{"http://bob:p@TAIL@h/x", "http://bob:" + r + "@h/x"},
		{"http://bob:p/TAIL@h/x", "http://bob:" + r + "@h/x"},
		{"http://bob:p?a#TAIL@h/x", "http://bob:" + r + "@h/x"},
		{"http://bob:p@a/TAIL@h/x", "http://bob:" + r + "@h/x"},
		{"redis://:PW@h:6379/0", "redis://:" + r + "@h:6379/0"},
		{"http://bob:" + r + "@h/x", "http://bob:" + r + "@h/x"},
		// The user is an e-mail address.
		{"smtp://me@example.com:PW@mail:587", "smtp://me@example.com:" + r + "@mail:587"},
		{"http://me@example.com:PW/TAIL@h/x", "http://me@example.com:" + r + "@h/x"},
		{"http://a@b@c:PW@h/x", "http://a@b@c:" + r + "@h/x"},
		{"amqp://me@h.x:PW@h1,amqp://me@h.x:PW@h2", "amqp://me@h.x:" + r + "@h1,amqp://me@h.x:" + r + "@h2"},
		// Text around the address survives.
		{"open http://bob:pw@h/x failed, mail admin@example.com", "open http://bob:" + r + "@h/x failed, mail admin@example.com"},
		{`{"url":"http://bob:pw@h/x","mail":"admin@example.com"}`, `{"url":"http://bob:` + r + `@h/x","mail":"admin@example.com"}`},
		{"amqp://a:b@h1,amqp://c:d@h2", "amqp://a:" + r + "@h1,amqp://c:" + r + "@h2"},
		{"http://h1:x,http://c:d@h2", "http://h1:x,http://c:" + r + "@h2"},
		{`{"url":"http://bob@h:8080","mail":"admin@example.com"}`, `{"url":"http://bob@h:8080","mail":"admin@example.com"}`},
		{`{"url":"http://bob@h","mail":"admin@example.com"}`, `{"url":"http://bob@h","mail":"admin@example.com"}`},
		{"http://bob@h1:80,http://bob@h2:80", "http://bob@h1:80,http://bob@h2:80"},
		{"clone git@host:group/app.git, or mail me@example.com: now", "clone git@host:group/app.git, or mail me@example.com: now"},
		{"mailto:me@example.com?cc=you@example.com", "mailto:me@example.com?cc=you@example.com"},
		{"registry:5000/team/app:1.0@sha256:abc", "registry:5000/team/app:1.0@sha256:abc"},
		// No password: a port, a tag, a user alone, an IPv6 host.
		{"docker://bob@registry:5000/app:1.0@sha256:abc", "docker://bob@registry:5000/app:1.0@sha256:abc"},
		{"ssh://git@host/group/app:1@v2", "ssh://git@host/group/app:1@v2"},
		{"http://bob@h?q=a:b@c", "http://bob@h?q=a:b@c"},
		{"ssh://bob@[::1]:22/a@b", "ssh://bob@[::1]:22/a@b"},
		{"http://registry:5000/app@sha256:abc", "http://registry:5000/app@sha256:abc"},
		{"http://h:8080?to=me@example.com", "http://h:8080?to=me@example.com"},
		{"ssh://borg@h:22/./laptop@home", "ssh://borg@h:22/./laptop@home"},
		{"http://[::1]:8080/a@b", "http://[::1]:8080/a@b"},
		{"docker://h/app:1.0@sha256:abc", "docker://h/app:1.0@sha256:abc"},
		{"http://bob:@h/x", "http://bob:@h/x"},
	} {
		if got := SanitizeValue(c.in); got != c.want {
			t.Errorf("SanitizeValue(%q) = %q; want %q", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ in, want string }{
		{"rest:http://bob:p \"TAIL@h/x", "rest:http://bob:" + r + "@h/x"},
		{"rest:http://bob:p://TAIL@h/x", "rest:http://bob:" + r + "@h/x"},
		{"rest:https://me@example.com:PW@h/", "rest:https://me@example.com:" + r + "@h/"},
		{"rest:https://me@example.com:PW/TA@IL@h/", "rest:https://me@example.com:" + r + "@h/"},
		{"rest:http://nas:8000/alice@laptop", "rest:http://nas:8000/alice@laptop"},
		{"ssh://borg@h:22/./laptop@home", "ssh://borg@h:22/./laptop@home"},
		{"ssh://borg@[::1]:22/./laptop@home", "ssh://borg@[::1]:22/./laptop@home"},
		{"borg@h:/x/a@b", "borg@h:/x/a@b"},
		{"/backups/a:b@c", "/backups/a:b@c"},
		{"sftp:bob@h:/x", "sftp:bob@h:/x"},
	} {
		if got := MaskAddress(c.in); got != c.want {
			t.Errorf("MaskAddress(%q) = %q; want %q", c.in, got, c.want)
		}
	}
}

func TestServerAddresses(t *testing.T) {
	const r = Redacted
	const refused = "refused"
	for _, c := range []struct{ in, docker, masked string }{
		{"tcp://bob:PW@h:1", "tcp://h:1", "tcp://bob:" + r + "@h:1"},
		{"tcp://bob:P@W@h:1/base", "tcp://h:1/base", "tcp://bob:" + r + "@h:1/base"},
		{"tcp://bob:%zz@[::1]:1", "tcp://[::1]:1", "tcp://bob:" + r + "@[::1]:1"},
		{"https://me@example.com:PW@h", "https://h", "https://me@example.com:" + r + "@h"},
		{"tcp://:PW@h:1", "tcp://h:1", "tcp://:" + r + "@h:1"},
		{"tcp://PW@h:1", "tcp://h:1", "tcp://" + r + "@h:1"},
		{"tcp://PW:@h:1", "tcp://h:1", "tcp://" + r + "@h:1"},
		{"https://P W[@h", "https://h", "https://" + r + "@h"},
		{"bob:PW@h:1", "h:1", "bob:" + r + "@h:1"},
		{"ssh://bob@h", "ssh://h", "ssh://bob@h"},
		{"ssh://bob:PW@h", "ssh://h", "ssh://bob:" + r + "@h"},
		// Where the host begins is not clear.
		{"tcp://bob:PW/TAIL@h:1", refused, "tcp://" + r},
		{"tcp://bo/b:PW@h:1", refused, "tcp://" + r},
		{"tcp://localhost:12/PW@h:1", refused, "tcp://" + r},
		{"tcp://localhost:12#PW@h:1", refused, "tcp://" + r},
		{"tcp://localhost:12?PW@h:1", refused, "tcp://" + r},
		{"tcp://bob:PW\\TAIL@h:1", refused, "tcp://" + r},
		{"tcp://bob%3APW%40h:1", refused, "tcp://" + r},
		{"tcp://h:1/PW%40h", refused, "tcp://" + r},
		{"tcp://h:1#PW", refused, "tcp://" + r},
		{"tcp://bob:PW", refused, "tcp://" + r},
		{"tcp://h:1/a@b", refused, "tcp://" + r},
		{"unix://bob:PW@127.0.0.1", refused, "unix://" + r},
		{"https:/bob:PW@h", refused, r},
		{"bob:PW", refused, r},
		{"P W://h", refused, r},
		// Nothing to hide.
		{"", "", ""},
		{"h:1", "h:1", "h:1"},
		{"tcp://h:1", "tcp://h:1", "tcp://h:1"},
		{"tcp://:1", "tcp://:1", "tcp://:1"},
		{"https://h.example/a%20b/~c", "https://h.example/a%20b/~c", "https://h.example/a%20b/~c"},
		{"tcp://[fe80::1%25eth0]:1/a", "tcp://[fe80::1%25eth0]:1/a", "tcp://[fe80::1%25eth0]:1/a"},
		{"unix:///run/a:b@c.sock", "unix:///run/a:b@c.sock", "unix:///run/a:b@c.sock"},
		{"unix://@abstract", "unix://@abstract", "unix://@abstract"},
		{"npipe:////./pipe/docker_engine", "npipe:////./pipe/docker_engine", "npipe:////./pipe/docker_engine"},
	} {
		got, err := DockerHost(c.in)
		if err != nil {
			got = refused
			if err != ErrDockerHost || ClearServer(c.in) {
				t.Errorf("DockerHost(%q): %v", c.in, err)
			}
		}
		if got != c.docker {
			t.Errorf("DockerHost(%q) = %q; want %q", c.in, got, c.docker)
		}
		if got := MaskServer(c.in); got != c.masked {
			t.Errorf("MaskServer(%q) = %q; want %q", c.in, got, c.masked)
		}
	}
}

func TestIsSecretFileVar(t *testing.T) {
	for name, want := range map[string]bool{
		"POSTGRES_PASSWORD_FILE": true, "MARIADB_ROOT_PASSWORD_FILE": true, "GF_SECURITY_ADMIN_PASSWORD__FILE": true,
		"POSTGRES_PASSWORD": false, "POSTGRES_USER_FILE": false, "PASSWORD_FILE_KEY": false, "PASSWORDFILE": false,
	} {
		if got := IsSecretFileVar(name); got != want {
			t.Errorf("IsSecretFileVar(%q) = %v; want %v", name, got, want)
		}
	}
}

func TestIsSecretFilePath(t *testing.T) {
	mounts := []string{"/run/secrets/db_password", "/etc/app/secrets", "/", "/data/", "/custom/3f2a9c1b7d4e4f60a1b2c3d4"}
	for _, value := range []string{
		"/run/secrets/db_password", // the mount itself
		"/run/secrets/api-token",   // a secret that the engine does not list as a mount
		"/etc/app/secrets/db_password.txt",
		"/data/keys/session.key",
		"/custom/3f2a9c1b7d4e4f60a1b2c3d4", // recorded as a mount anyway
	} {
		if !IsSecretFilePath(value, mounts) {
			t.Errorf("IsSecretFilePath(%q) = false; want true", value)
		}
	}
	for _, value := range []string{
		"", "hunter2", "/", "/hunter2", "run/secrets/db_password", "./db_password",
		"/srv/other/db_password",            // in no mount
		"/etc/app/secrets-old/db_password",  // a mount's name is only a prefix
		"/etc/app/secrets/../../../hunter2", // leaves the mount
		"/etc/app/secrets//hunter2",         // not a clean path
		"/etc/app/secrets/",                 // a folder
		"/run/secrets", "/run/secrets/",     // the folder of every secret
		"/9j4AAQSkZJRgABAQ/x7Lk2pQ",           // base64 that starts with a slash
		"/data/aB3/kq+7Yw==",                  // base64 under a mount
		"/data/9aF3kQ7LmZ2xW8vB4nT6",          // a generated part
		"/run/secrets/9aF3kQ7LmZ2xW8vB4nT6/x", // the same in a folder
		"/run/secrets/abc_9aF3kQ7LmZ2xW8vB4nT6cY1dR5sE0gH2jK4p",
		"/run/secrets/eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl",
		"/run/secrets/user:hunter2",               // credentials
		"/run/secrets/user:hunter2@db",            //
		"/run/secrets/db?password=hunter2",        //
		"/run/secrets/db password",                // a space
		"/run/secrets/db_password\nhunter2",       // a second line
		"/run/secrets/db_password\n",              //
		"file:///run/secrets/db_password",         // an address
		"postgres://u:hunter2@db/run/secrets/",    //
		"/run/secrets/a,hunter2",                  // a list
		"$(cat /run/secrets/db_password)",         //
		"/run/secrets/mot-de-passe-\u00e9t\u00e9", // not ASCII
	} {
		if IsSecretFilePath(value, mounts) {
			t.Errorf("IsSecretFilePath(%q) = true; want false", value)
		}
	}
	if IsSecretFilePath("/etc/app/secrets/db_password.txt", nil) {
		t.Error("a path in no mount is accepted")
	}
}

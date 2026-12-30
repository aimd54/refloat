// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"bytes"
	"io"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestMySQLFlavor(t *testing.T) {
	for image, want := range map[string]string{
		"mariadb:11.8":                         "mariadb",
		"docker.io/library/mariadb@sha256:abc": "mariadb",
		"registry.internal:5000/team/MariaDB":  "mariadb",
		"mysql:8.4":                            "mysql",
		"mysql/mysql-server:8.0":               "mysql",
		"percona:8.0":                          "",
		"percona/percona-server-mysql:8.0":     "",
		"postgres:16-alpine":                   "",
		"example/postgres-mysql-fdw:16":        "",
		"mysql/app:1":                          "",
		"phpmyadmin:5":                         "",
		"":                                     "",
	} {
		if got := (l4Container{Name: "db", Image: image}).mysqlFlavor(); got != want {
			t.Errorf("mysqlFlavor(%q) = %q; want %q", image, got, want)
		}
	}
}

func TestRelaxesMySQLAuth(t *testing.T) {
	official := []string{"docker-entrypoint.sh"}
	for _, c := range []struct {
		name string
		ct   l4Container
		want bool
	}{
		{"mariadb defaults", l4Container{Image: "mariadb:11.8", Entrypoint: official, Cmd: []string{"mariadbd"}}, true},
		{"mysql defaults", l4Container{Image: "mysql:8.4", Entrypoint: official, Cmd: []string{"mysqld"}}, true},
		{"mariadb under its mysqld name", l4Container{Image: "mariadb:10.11", Entrypoint: official, Cmd: []string{"mysqld", "--sql-mode="}}, true},
		{"bare server flags", l4Container{Image: "mariadb:11.8", Entrypoint: official, Cmd: []string{"--transaction-isolation=READ-COMMITTED"}}, true},
		{"empty command", l4Container{Image: "mysql:8.4", Entrypoint: official}, true},
		{"wrapper named like the entrypoint", l4Container{Image: "example/mysql:8", Entrypoint: []string{"/usr/local/bin/app-docker-entrypoint.sh"}, Cmd: []string{"mysqld"}}, true},
		{"dump sidecar", l4Container{Image: "mariadb:11.8", Entrypoint: []string{"/bin/sh", "-c"}, Cmd: []string{"sleep 300"}}, false},
		{"dump command", l4Container{Image: "mysql:8.4", Entrypoint: official, Cmd: []string{"mysqldump", "-h", "db"}}, false},
		{"exporter", l4Container{Image: "prom/mysqld-exporter:v0.17.2", Entrypoint: []string{"/bin/mysqld_exporter"}, Cmd: []string{"--log.level=debug"}}, false},
		{"flags with no entrypoint", l4Container{Image: "prom/mysqld-exporter:v0.17.2", Cmd: []string{"--log.level=debug"}}, false},
		{"server command with no entrypoint", l4Container{Image: "mariadb:11.8", Cmd: []string{"mariadbd"}}, false},
		{"Bitnami", l4Container{Image: "bitnami/mariadb:11", Entrypoint: []string{"/opt/bitnami/scripts/mariadb/entrypoint.sh"}, Cmd: []string{"/opt/bitnami/scripts/mariadb/run.sh"}}, false},
		{"LinuxServer", l4Container{Image: "lscr.io/linuxserver/mariadb:latest", Entrypoint: []string{"/init"}}, false},
		{"percona", l4Container{Image: "percona:8.0", Entrypoint: []string{"/docker-entrypoint.sh"}, Cmd: []string{"mysqld"}}, false},
		{"postgres", l4Container{Image: "postgres:16", Entrypoint: official, Cmd: []string{"postgres"}}, false},
	} {
		if got := c.ct.relaxesMySQLAuth(); got != c.want {
			t.Errorf("%s: relaxesMySQLAuth() = %v; want %v", c.name, got, c.want)
		}
	}
}

func TestMySQLServerCmd(t *testing.T) {
	maria := []string{
		"--init-file=/rf-drill/init.sql",
		"--loose-strict-password-validation=OFF",
		"--loose-simple-password-check-digits=0",
		"--loose-simple-password-check-letters-same-case=0",
		"--loose-simple-password-check-other-characters=0",
	}
	mysql := []string{
		"--init-file=/rf-drill/init.sql",
		"--loose-validate-password.policy=LOW",
		"--loose-validate-password.length=8",
		"--loose-validate-password.check-user-name=OFF",
		"--log-error-verbosity=3",
	}
	for _, c := range []struct {
		image     string
		cmd, want []string
	}{
		{"mariadb:11.8", nil, append([]string{"mariadbd"}, maria...)},
		{"mysql:8.4", nil, append([]string{"mysqld"}, mysql...)},
		{"mariadb:11.8", []string{"mysqld", "--port=3307"}, append([]string{"mysqld", "--port=3307"}, maria...)},
		{"mysql:8.4", []string{"--port=3307"}, append([]string{"--port=3307"}, mysql...)},
	} {
		// Spare capacity makes an append to the observed command visible.
		observed := append(make([]string, 0, 16), c.cmd...)
		got := l4Container{Image: c.image, Cmd: observed}.mysqlServerCmd()
		if !slices.Equal(got, c.want) {
			t.Errorf("%s %v: cmd = %v; want %v", c.image, c.cmd, got, c.want)
		}
		if spare := observed[:len(observed)+1][len(observed)]; spare != "" {
			t.Errorf("%s %v: mysqlServerCmd wrote %q into the observed command", c.image, c.cmd, spare)
		}
	}
}

func TestMySQLServerEnv(t *testing.T) {
	env := []string{"MARIADB_AUTO_UPGRADE=1", "TZ=UTC", "MARIADB_AUTO_UPGRADE=yes"}
	got := l4Container{Image: "mariadb:11.8", Env: env}.mysqlServerEnv()
	if want := []string{"TZ=UTC", "MARIADB_AUTO_UPGRADE=0"}; !slices.Equal(got, want) {
		t.Errorf("mariadb env = %v; want %v", got, want)
	}
	if want := []string{"MARIADB_AUTO_UPGRADE=1", "TZ=UTC", "MARIADB_AUTO_UPGRADE=yes"}; !slices.Equal(env, want) {
		t.Errorf("mysqlServerEnv changed the observed environment: %v", env)
	}
	env = []string{"TZ=UTC"}
	got = l4Container{Image: "mysql:8.4", Env: env}.mysqlServerEnv()
	if !slices.Equal(got, env) {
		t.Errorf("mysql env = %v; want %v", got, env)
	}
	got[0] = "TZ=changed"
	if env[0] != "TZ=UTC" {
		t.Error("mysqlServerEnv aliases the observed environment")
	}
}

func TestMySQLSocket(t *testing.T) {
	const head = "Num       RefCount Protocol Flags    Type St Inode Path\n"
	for name, c := range map[string]struct{ table, want string }{
		"no server": {head, ""},
		"client side and X Protocol": {head +
			"0000: 00000003 00000000 00000000 0001 03 11 /run/mysqld/mysqld.sock\n" +
			"0000: 00000002 00000000 00010000 0001 01 12 /var/run/mysqld/mysqlx.sock\n" +
			"0000: 00000002 00000000 00010000 0001 01 13 /srv/db.sock\n", "/srv/db.sock"},
		"unnamed": {head + "0000: 00000002 00000000 00010000 0001 01 12\n", ""},
	} {
		if got := mysqlSocket(c.table); got != c.want {
			t.Errorf("%s: mysqlSocket = %q; want %q", name, got, c.want)
		}
	}
}

func TestMySQLClientError(t *testing.T) {
	for out, want := range map[string]string{
		"--------------\nINSERT INTO t VALUES ('row')\n--------------\nERROR 1062 (23000) at line 7: Duplicate entry 'row' for key 'a'": "ERROR 1062 (23000) at line 7",
		"ERROR 1045 (28000): Access denied for user 'x'@'y'":                                                                            "ERROR 1045 (28000)",
		"row data": "the client gave no error number",
	} {
		if got := mysqlClientError(out); got != want {
			t.Errorf("mysqlClientError(%q) = %q; want %q", out, got, want)
		}
	}
}

func TestMySQLClient(t *testing.T) {
	for flavor, want := range map[string]string{"mariadb": "mariadb", "mysql": "mysql"} {
		if got := mysqlClient(flavor); got != want {
			t.Errorf("mysqlClient(%q) = %q; want %q", flavor, got, want)
		}
	}
}

// initSQLGateways covers one plain gateway and the address forms that need
// normalising before they can match what the server compares.
var initSQLGateways = []netip.Addr{
	netip.MustParseAddr("172.25.0.1"),
	netip.MustParseAddr("::ffff:172.26.0.1"),
	netip.MustParseAddr("fd00:dead::1"),
	netip.MustParseAddr("fe80::1%it's"),
}

// TestDrillInitSQLOrder pins the order of the statements: a file that
// stops early must have locked the host out before it adds a password.
func TestDrillInitSQLOrder(t *testing.T) {
	const hosts = `'172\.25\.0\.1','172\.26\.0\.1','fd00:dead::1','fe80::1'`
	anonymous := func(create string) []string {
		var want []string
		for _, host := range strings.Split(hosts, ",") {
			want = append(want, `^`+create+` ''@`+host+` IDENTIFIED BY 'lock\\\\pass\\'word' ACCOUNT LOCK;$`)
		}
		return want
	}
	want := map[string][]string{}
	want["mariadb"] = slices.Concat(
		[]string{
			`^SET SESSION sql_mode='';$`,
			`^SET SESSION sql_log_bin=0;$`,
			`^UPDATE mysql\.global_priv SET .*account_locked.* WHERE \(Host IN \(` + hosts + `\) OR Host LIKE '%/%'\) AND User<>'';$`,
			`^FLUSH PRIVILEGES;$`,
		},
		anonymous("CREATE OR REPLACE USER"),
		[]string{
			`^UPDATE mysql\.global_priv SET .*auth_or.*PASSWORD\('rf-drill-placeholder'\).*;$`,
			`^FLUSH PRIVILEGES;$`,
			`^CREATE OR REPLACE USER 'rf_drill'@'localhost' IDENTIFIED BY 'drillpass';$`,
			`^GRANT ALL ON \*\.\* TO 'rf_drill'@'localhost' WITH GRANT OPTION;$`,
		})
	want["mysql"] = slices.Concat(
		[]string{
			`^SET SESSION sql_mode='';$`,
			`^SET SESSION sql_log_bin=0;$`,
			`^SET SESSION group_concat_max_len=4194304;$`,
			`^SET @s=.*' ACCOUNT LOCK'.* WHERE host IN \(` + hosts + `\) AND user<>''.*;$`,
			`^PREPARE p FROM @s;$`,
			`^EXECUTE p;$`,
			`^DROP USER IF EXISTS ''@'172\.25\.0\.1', ''@'172\.26\.0\.1', ''@'fd00:dead::1', ''@'fe80::1';$`,
		},
		anonymous("CREATE USER"),
		[]string{
			`^SET @s=.*IDENTIFIED BY ''rf-drill-placeholder'' RETAIN CURRENT PASSWORD.*NOT EXISTS .*d\.user='rf_drill'.*;$`,
			`^SET @s=IFNULL\(@s,'DO 0'\);$`,
			`^PREPARE p FROM @s;$`,
			`^EXECUTE p;$`,
			`^DROP USER IF EXISTS 'rf_drill'@'localhost';$`,
			`^CREATE USER 'rf_drill'@'localhost' IDENTIFIED BY 'drillpass';$`,
			`^GRANT ALL ON \*\.\* TO 'rf_drill'@'localhost' WITH GRANT OPTION;$`,
		})
	for flavor, patterns := range want {
		got := strings.Split(strings.TrimSuffix(drillInitSQL(flavor, initSQLGateways, `lock\pass'word`, "drillpass"), "\n"), "\n")
		if len(got) != len(patterns) {
			t.Errorf("%s: %d statements; want %d:\n%s", flavor, len(got), len(patterns), strings.Join(got, "\n"))
			continue
		}
		for i, pattern := range patterns {
			if !regexp.MustCompile(pattern).MatchString(got[i]) {
				t.Errorf("%s statement %d = %s\nwant match for %s", flavor, i+1, got[i], pattern)
			}
		}
	}
}

func TestDrillInitArchive(t *testing.T) {
	gateways := initSQLGateways[:1]
	password := regexp.MustCompile(`IDENTIFIED BY '([0-9a-f]{32,})' ACCOUNT LOCK`)
	seen := map[string]bool{}
	for range 2 {
		raw, err := drillInitArchive("mariadb", gateways)
		if err != nil {
			t.Fatal(err)
		}
		tr := tar.NewReader(bytes.NewReader(raw))
		dir, err := tr.Next()
		if err != nil || dir.Name != "rf-drill/" || dir.Typeflag != tar.TypeDir || dir.Mode != 0o755 {
			t.Fatalf("first entry = %+v, %v; want a 0755 rf-drill/ directory", dir, err)
		}
		file, err := tr.Next()
		if err != nil || file.Name != "rf-drill/init.sql" || file.Typeflag != tar.TypeReg || file.Mode != 0o644 {
			t.Fatalf("second entry = %+v, %v; want a 0644 rf-drill/init.sql", file, err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		m := password.FindStringSubmatch(string(body))
		if m == nil {
			t.Fatalf("no random lock password in:\n%s", body)
		}
		file, err = tr.Next()
		if err != nil || file.Name != "rf-drill/client.cnf" || file.Mode != 0o644 {
			t.Fatalf("third entry = %+v, %v; want a 0644 rf-drill/client.cnf", file, err)
		}
		conf, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		c := regexp.MustCompile(`^\[client\]\nuser=rf_drill\npassword=([0-9a-f]{32,})\n$`).FindStringSubmatch(string(conf))
		if c == nil {
			t.Fatalf("client.cnf = %q", conf)
		}
		if want := drillInitSQL("mariadb", gateways, m[1], c[1]); string(body) != want {
			t.Errorf("init.sql =\n%s\nwant\n%s", body, want)
		}
		seen[m[1]], seen[c[1]] = true, true
	}
	if len(seen) != 4 {
		t.Errorf("%d different passwords in two archives; want 4", len(seen))
	}
	for name, c := range map[string]struct {
		flavor   string
		gateways []netip.Addr
	}{
		"no gateway":      {"mariadb", nil},
		"invalid gateway": {"mysql", []netip.Addr{{}}},
		"unknown flavor":  {"", gateways},
	} {
		if _, err := drillInitArchive(c.flavor, c.gateways); err == nil {
			t.Errorf("%s: drillInitArchive succeeded; the host lockout would be missing", name)
		}
	}
}

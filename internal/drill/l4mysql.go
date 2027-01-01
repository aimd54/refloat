// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// drillInitSQLPath is where L4 installs the SQL file that a MariaDB or
// MySQL server runs at every start: outside the data directory.
const drillInitSQLPath = "/rf-drill/init.sql"

// drillClientPath is the only option file the drill's own client reads. It
// holds the password of rf_drill, which is random in every drill.
const drillClientPath = "/rf-drill/client.cnf"

// drillDBUser is the administrative account the SQL file creates last. It
// logs in over the local socket only.
const drillDBUser = "rf_drill"

const (
	flavorMariaDB = "mariadb"
	flavorMySQL   = "mysql"
)

// mysqlRestartTimeout bounds the wait for a server restarted after a dump.
const mysqlRestartTimeout = 180 * time.Second

// Server flags that stop password policy plugins saved in a restored data
// directory from refusing the placeholder. MySQL logs a refused login only
// at verbosity 3.
var (
	mariaDBDrillFlags = []string{
		"--loose-strict-password-validation=OFF",
		"--loose-simple-password-check-digits=0",
		"--loose-simple-password-check-letters-same-case=0",
		"--loose-simple-password-check-other-characters=0",
	}
	mysqlDrillFlags = []string{
		"--loose-validate-password.policy=LOW",
		"--loose-validate-password.length=8",
		"--loose-validate-password.check-user-name=OFF",
		"--log-error-verbosity=3",
	}
)

// mysqlFlavor returns "mariadb" or "mysql" from the image name, or "" for
// any other image, Percona included.
func (ct l4Container) mysqlFlavor() string {
	base := imageBase(ct.Image)
	switch {
	case strings.Contains(base, "percona"), strings.Contains(base, "postgres"):
		return ""
	case strings.Contains(base, "mariadb"):
		return flavorMariaDB
	case strings.Contains(base, "mysql"):
		return flavorMySQL
	}
	return ""
}

// relaxesMySQLAuth reports whether L4 starts this container with the drill's
// SQL file: a MariaDB or MySQL server launched by docker-entrypoint.sh, or a
// wrapper named like it. The image's defaults must be filled in already, so
// a container without an entrypoint is left alone.
func (ct l4Container) relaxesMySQLAuth() bool {
	if ct.mysqlFlavor() == "" || len(ct.Entrypoint) == 0 ||
		!strings.HasSuffix(path.Base(ct.Entrypoint[0]), "docker-entrypoint.sh") {
		return false
	}
	return len(ct.Cmd) == 0 || ct.hasBareFlags() || isMySQLServer(ct.Cmd[0])
}

// isMySQLServer matches the server's program name. MariaDB images may start
// theirs as mysqld.
func isMySQLServer(name string) bool {
	return name == "mariadbd" || name == "mysqld"
}

// mysqlServerCmd returns a copy of the container's command that makes the
// server run the drill's SQL file.
func (ct l4Container) mysqlServerCmd() []string {
	server, flags := "mysqld", mysqlDrillFlags
	if ct.mysqlFlavor() == flavorMariaDB {
		server, flags = "mariadbd", mariaDBDrillFlags
	}
	cmd := slices.Clone(ct.Cmd)
	if len(cmd) == 0 {
		cmd = []string{server}
	}
	cmd = append(cmd, "--init-file="+drillInitSQLPath)
	return append(cmd, flags...)
}

// mysqlServerEnv returns a copy of the container's environment. On MariaDB
// it turns off the image's upgrade step, which fails under an init file.
func (ct l4Container) mysqlServerEnv() []string {
	env := slices.Clone(ct.Env)
	if ct.mysqlFlavor() != flavorMariaDB {
		return env
	}
	env = slices.DeleteFunc(env, func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		return name == "MARIADB_AUTO_UPGRADE"
	})
	return append(env, "MARIADB_AUTO_UPGRADE=0")
}

// drillInitSQL returns the SQL file a relaxed server runs at every start,
// one statement per line. A failing statement ends the file, so the host is
// locked out before the placeholder opens any account, and rf_drill, whose
// login proves that the whole file ran, comes last.
func drillInitSQL(flavor string, gateways []netip.Addr, lockPassword, drillPassword string) string {
	return initSQLText(
		sessionSQL(flavor),
		hostLockoutSQL(flavor, gateways, lockPassword),
		placeholderSQL(flavor),
		drillUserSQL(flavor, drillPassword),
	)
}

func initSQLText(steps ...[]string) string {
	return strings.Join(slices.Concat(steps...), "\n") + "\n"
}

// sessionSQL prepares the session: no strictness, no binary log, and on
// MySQL room for one ALTER USER that names every account.
func sessionSQL(flavor string) []string {
	stmts := []string{
		"SET SESSION sql_mode='';",
		"SET SESSION sql_log_bin=0;",
	}
	if flavor == flavorMySQL {
		stmts = append(stmts, "SET SESSION group_concat_max_len=4194304;")
	}
	return stmts
}

// hostLockoutSQL refuses the drill host, which reaches the sandbox through
// the gateway addresses. Accounts match by host first: a locked anonymous
// account on a gateway wins over 'app'@'%'. MariaDB ranks an account limited
// by a netmask level with a plain address, so those are locked as well.
func hostLockoutSQL(flavor string, gateways []netip.Addr, lockPassword string) []string {
	hosts := make([]string, len(gateways))
	anonymous := make([]string, len(gateways))
	for i, gw := range gateways {
		// The server compares the plain address, without a zone.
		hosts[i] = sqlQuote(gw.Unmap().WithZone("").String())
		anonymous[i] = "''@" + hosts[i]
	}
	hostList := strings.Join(hosts, ",")
	create := "CREATE USER "
	var stmts []string
	if flavor == flavorMariaDB {
		create = "CREATE OR REPLACE USER "
		stmts = []string{
			`UPDATE mysql.global_priv SET Priv=JSON_SET(Priv,'$.account_locked',JSON_EXTRACT('{"t":true}','$.t')) WHERE (Host IN (` + hostList + `) OR Host LIKE '%/%') AND User<>'';`,
			// The table update has no effect until the server reloads it.
			"FLUSH PRIVILEGES;",
		}
	} else {
		stmts = []string{
			`SET @s=IFNULL((SELECT CONCAT('ALTER USER ',GROUP_CONCAT(QUOTE(user),'@',QUOTE(host)),' ACCOUNT LOCK') FROM mysql.user WHERE host IN (` + hostList + `) AND user<>''),'DO 0');`,
			"PREPARE p FROM @s;",
			"EXECUTE p;",
			"DROP USER IF EXISTS " + strings.Join(anonymous, ", ") + ";",
		}
	}
	for _, account := range anonymous {
		stmts = append(stmts, create+account+" IDENTIFIED BY "+sqlQuote(lockPassword)+" ACCOUNT LOCK;")
	}
	return stmts
}

// placeholderSQL adds the placeholder as a second password to every account
// that has one. MySQL keeps a single extra password, so a run that finds
// rf_drill, hence an earlier run, changes nothing there.
func placeholderSQL(flavor string) []string {
	if flavor == flavorMariaDB {
		return []string{
			`UPDATE mysql.global_priv SET Priv=JSON_SET(Priv,'$.auth_or',JSON_ARRAY(JSON_OBJECT(),JSON_OBJECT('plugin','mysql_native_password','authentication_string',PASSWORD('` + l4Placeholder + `'))))` +
				` WHERE JSON_VALUE(Priv,'$.is_role') IS NULL AND JSON_EXTRACT(Priv,'$.auth_or') IS NULL AND User NOT IN ('mariadb.sys','') AND IFNULL(JSON_VALUE(Priv,'$.authentication_string'),'')<>'';`,
			"FLUSH PRIVILEGES;",
		}
	}
	return []string{
		`SET @s=(SELECT CONCAT('ALTER USER ',GROUP_CONCAT(QUOTE(user),'@',QUOTE(host),' IDENTIFIED BY ''` + l4Placeholder + `'' RETAIN CURRENT PASSWORD')) FROM mysql.user` +
			` WHERE user NOT IN ('','` + drillDBUser + `','mysql.sys','mysql.session','mysql.infoschema') AND authentication_string<>''` +
			` AND NOT EXISTS (SELECT 1 FROM mysql.user d WHERE d.user='` + drillDBUser + `')` +
			` AND plugin IN (SELECT plugin_name FROM information_schema.plugins WHERE plugin_type='AUTHENTICATION' AND plugin_status='ACTIVE' AND plugin_name IN ('caching_sha2_password','mysql_native_password','sha256_password')));`,
		"SET @s=IFNULL(@s,'DO 0');",
		"PREPARE p FROM @s;",
		"EXECUTE p;",
	}
}

// drillUserSQL creates rf_drill.
func drillUserSQL(flavor, password string) []string {
	account := "'" + drillDBUser + "'@'localhost'"
	identified := account + " IDENTIFIED BY " + sqlQuote(password) + ";"
	grant := "GRANT ALL ON *.* TO " + account + " WITH GRANT OPTION;"
	if flavor == flavorMariaDB {
		return []string{"CREATE OR REPLACE USER " + identified, grant}
	}
	return []string{"DROP USER IF EXISTS " + account + ";", "CREATE USER " + identified, grant}
}

// sqlQuote returns s as a string literal for a session with an empty
// sql_mode, where a backslash escapes.
func sqlQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// drillInitArchive packs drillInitSQL and the client's option file for CopyTarTo at "/". Without a usable
// gateway address it refuses, since the host could then log in.
func drillInitArchive(flavor string, gateways []netip.Addr) ([]byte, error) {
	if flavor != flavorMariaDB && flavor != flavorMySQL {
		return nil, fmt.Errorf("no drill SQL for database flavor %q", flavor)
	}
	if len(gateways) == 0 {
		return nil, fmt.Errorf("drill network has no gateway address to lock out")
	}
	for _, gw := range gateways {
		if !gw.IsValid() {
			return nil, fmt.Errorf("drill network has an invalid gateway address")
		}
	}
	drillPassword := randomHex(16)
	return initSQLArchive(drillInitSQL(flavor, gateways, randomHex(16), drillPassword), drillPassword)
}

// initSQLArchive packs the rf-drill directory with the SQL file and the
// client's option file, root-owned and world-readable.
func initSQLArchive(sql, drillPassword string) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dir := strings.TrimPrefix(path.Dir(drillInitSQLPath), "/") + "/"
	if err := tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		return nil, err
	}
	for _, file := range []struct{ path, body string }{
		{drillInitSQLPath, sql},
		{drillClientPath, "[client]\nuser=" + drillDBUser + "\npassword=" + drillPassword + "\n"},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: strings.TrimPrefix(file.path, "/"), Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(file.body))}); err != nil {
			return nil, err
		}
		if _, err := tw.Write([]byte(file.body)); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// mysqlClient names the image's command-line client. Current MariaDB images
// have no "mysql" program.
func mysqlClient(flavor string) string {
	if flavor == flavorMariaDB {
		return "mariadb"
	}
	return "mysql"
}

// execMySQLClient runs the image's client inside a database container as
// rf_drill, over the socket the server listens on. It reads no option file
// but the drill's: a restored one could change how the client treats errors.
func execMySQLClient(ctx context.Context, docker *DockerRunner, ctID, flavor string, args []string, stdin io.Reader) (string, int, error) {
	table, code, err := docker.Exec(ctx, ctID, []string{"cat", "/proc/net/unix"}, nil, nil)
	if err != nil {
		return "", -1, err
	}
	socket := mysqlSocket(table)
	if code != 0 || socket == "" {
		return "the server listens on no socket", 1, nil
	}
	cmd := append([]string{mysqlClient(flavor), "--defaults-file=" + drillClientPath,
		"--host=localhost", "--protocol=socket", "--socket=" + socket}, args...)
	return docker.Exec(ctx, ctID, cmd, stdin, nil)
}

// mysqlSocket finds the socket of the MariaDB or MySQL server in the content
// of /proc/net/unix, "" when there is none. MySQL's X Protocol has its own.
func mysqlSocket(table string) string {
	const listening = "00010000"
	for line := range strings.Lines(table) {
		fields := strings.Fields(line)
		if len(fields) != 8 || fields[3] != listening || !strings.HasPrefix(fields[7], "/") {
			continue
		}
		if !strings.Contains(path.Base(fields[7]), "mysqlx") {
			return fields[7]
		}
	}
	return ""
}

var mysqlErrorRe = regexp.MustCompile(`ERROR \d+ \(\w+\)( at line \d+)?`)

// mysqlClientError returns the error number, state and line from the client's
// output. The rest quotes the failing statement, with the data in it.
func mysqlClientError(out string) string {
	if m := mysqlErrorRe.FindString(out); m != "" {
		return m
	}
	return "the client gave no error number"
}

// mysqlDataDirFlag returns the data directory set on the server's command
// line, "" when there is none.
func (ct l4Container) mysqlDataDirFlag() string {
	for i, arg := range ct.Cmd {
		if dir, ok := strings.CutPrefix(arg, "--datadir="); ok {
			return path.Clean(dir)
		}
		if (arg == "--datadir" || arg == "-h") && i+1 < len(ct.Cmd) {
			return path.Clean(ct.Cmd[i+1])
		}
	}
	return ""
}

// mysqlDataDir returns where the MariaDB or MySQL server keeps its data, ""
// when it is not known.
func (ct l4Container) mysqlDataDir() string {
	if ct.MySQLData != "" {
		return ct.MySQLData
	}
	return ct.mysqlDataDirFlag()
}

// mysqlDataScript prints the data directory of the server whose command line
// it gets, and exits 3 when the directory holds no database. It asks and
// tests as the official entrypoint does. Exit 4: the server did not answer.
const mysqlDataScript = `dir=$("$@" --verbose --help --log-bin-index=/tmp/rf-drill-binlog 2>/dev/null |
  awk '$1 == "datadir" && /^[^ \t]/ { sub(/^[^ \t]+[ \t]+/, ""); print; exit }')
[ -n "$dir" ] || exit 4
printf '%s\n' "$dir"
[ -d "$dir/mysql" ] || exit 3`

// findMySQLData returns the data directory of a MariaDB or MySQL server, and
// whether it holds a database. The command line and restored option files
// decide, so it asks the image's server in a container with the same volumes.
// The directory is "" when the server does not tell.
func findMySQLData(ctx context.Context, docker *DockerRunner, sandbox, network string, ct l4Container, plan *l4Plan) (dir string, found bool, err error) {
	spec := ct.spec(sandbox, network, plan)
	spec.Name = sandbox + "-datadir-" + sanitizeName(ct.Name)
	spec.Entrypoint, spec.Cmd = []string{"sh", "-c", "sleep 2147483647"}, nil
	spec.User, spec.Aliases, spec.HealthTest = "", nil, []string{"NONE"}
	id, err := docker.CreateContainer(ctx, spec)
	if err != nil {
		return "", false, err
	}
	defer cleanup(func(c context.Context) error { return docker.RemoveContainer(c, id) })
	if err := docker.StartContainer(ctx, id); err != nil {
		return "", false, err
	}
	server := ct.Cmd
	if len(server) == 0 || ct.hasBareFlags() {
		program := "mysqld"
		if ct.mysqlFlavor() == flavorMariaDB {
			program = "mariadbd"
		}
		server = append([]string{program}, server...)
	}
	out, code, err := docker.Exec(ctx, id, append([]string{"sh", "-c", mysqlDataScript, "sh"}, server...), nil, nil)
	switch {
	case err != nil:
		return "", false, err
	case code == 4:
		return "", false, nil
	case code != 0 && code != 3:
		return "", false, fmt.Errorf("exit %d: %s", code, truncate(out, 200))
	}
	return path.Clean(strings.TrimSpace(out)), code == 0, nil
}

// mysqlServerUp reports whether the container's final server runs and has
// finished the drill's SQL file.
func mysqlServerUp(ctx context.Context, docker *DockerRunner, ctID, flavor string) bool {
	// The init phase runs the file on a temporary server too. Read process 1
	// before the login, so that the answer comes from the final server.
	comm, code, err := docker.Exec(ctx, ctID, []string{"cat", "/proc/1/comm"}, nil, nil)
	if err != nil || code != 0 || !isMySQLServer(strings.TrimSpace(comm)) {
		return false
	}
	_, code, err = execMySQLClient(ctx, docker, ctID, flavor, []string{"-Nse", "SELECT 1"}, nil)
	return err == nil && code == 0
}

// waitMySQLReady blocks until mysqlServerUp, and fails at once when the
// container has exited.
func waitMySQLReady(ctx context.Context, docker *DockerRunner, ctID, flavor string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		state, _, err := docker.ContainerState(ctx, ctID)
		if err != nil {
			return err
		}
		if state == "exited" || state == "dead" {
			return fmt.Errorf("container %s (%s)", state, docker.clip(docker.LogsTail(ctx, ctID, "10"), 400))
		}
		if mysqlServerUp(ctx, docker, ctID, flavor) {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("not ready within %s: %s could not log in to the final server", timeout, drillDBUser)
}

// relaxMySQLAfterDump applies the drill's SQL file to the accounts a dump
// brought. rf_drill is removed first, so that its next login proves that the
// file ran again.
func relaxMySQLAfterDump(ctx context.Context, docker *DockerRunner, ctID, flavor string) error {
	// A dump that reloads the account tables has removed rf_drill already:
	// only the login below tells whether it is gone.
	dropOut, _, err := execMySQLClient(ctx, docker, ctID, flavor,
		[]string{"-e", "DROP USER IF EXISTS '" + drillDBUser + "'@'localhost'"}, nil)
	if err != nil {
		return fmt.Errorf("drop %s: %w", drillDBUser, err)
	}
	out, code, err := execMySQLClient(ctx, docker, ctID, flavor, []string{"-Nse", "SELECT 1"}, nil)
	if err != nil {
		return fmt.Errorf("check that %s is refused: %w", drillDBUser, err)
	}
	if code == 0 || !strings.Contains(out, "ERROR 1045 ") {
		return fmt.Errorf("%s is not refused after its removal (exit %d: %s; drop: %s)", drillDBUser, code,
			docker.clip(strings.TrimSpace(out), 200), docker.clip(strings.TrimSpace(dropOut), 200))
	}
	if err := docker.RestartContainer(ctx, ctID); err != nil {
		return fmt.Errorf("restart after the dump: %w", err)
	}
	if err := waitMySQLReady(ctx, docker, ctID, flavor, mysqlRestartTimeout); err != nil {
		return fmt.Errorf("after the restart: %w", err)
	}
	return nil
}

// countMySQLTables counts base tables outside the server's own schemas.
func countMySQLTables(ctx context.Context, docker *DockerRunner, ctID, flavor string) (int, error) {
	out, code, err := execMySQLClient(ctx, docker, ctID, flavor, []string{"-Nse",
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_type='BASE TABLE'" +
			" AND table_schema NOT IN ('mysql','information_schema','performance_schema','sys')"}, nil)
	out = strings.TrimSpace(out)
	if err != nil || code != 0 {
		return 0, fmt.Errorf("count tables: exit %d: %v (%s)", code, err, docker.clip(out, 200))
	}
	// Exec merges stderr into out: a warning may precede the row.
	n, err := strconv.Atoi(out[strings.LastIndex(out, "\n")+1:])
	if err != nil {
		return 0, fmt.Errorf("count tables: %w", err)
	}
	return n, nil
}

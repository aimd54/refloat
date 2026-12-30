// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// mysqlTestImages pins the official images the drill's SQL file is measured
// on (multi-arch index digests, resolved 2026-12-29).
var mysqlTestImages = []struct{ name, image, digest string }{
	{"mariadb118", "mariadb:11.8", "mariadb@sha256:2b25eed044d8a905fc485627cd479a424b44561ae5f5a39b63cc3e89edbb20d8"},
	{"mariadb1011", "mariadb:10.11", "mariadb@sha256:c337adf7a93246ddfda55015e45c8c7a0c7cb04674e4fcde7f8c471dd4f1cf71"},
	{"mysql84", "mysql:8.4", "mysql@sha256:40cbe63f35f4ebcf8261d4bf3eceabce8a7d0043fef38b36315206a0c91a60ea"},
	{"mysql80", "mysql:8.0", "mysql@sha256:7dcddc01f13bab2f15cde676d44d01f61fc9f99fe7785e86196dfc07d358ae2b"},
}

// Invented production passwords of the restored data directory.
const (
	prodRootPassword = "Invented-Root-9x!"
	prodAppPassword  = "Invented-App-9x!"

	drillTestPassword = "invented-drill-pass"
)

// ghostSQL fails: no such account exists.
const ghostSQL = "ALTER USER 'rfghost'@'%' IDENTIFIED BY 'x';"

// mysqlLab is one sandbox network with servers of one image on it.
type mysqlLab struct {
	t        *testing.T
	docker   *DockerRunner
	ct       l4Container
	flavor   string
	base     string
	network  string
	gateways []netip.Addr
	objects  int
	template string            // volume initialised with the production passwords
	dumps    map[string][]byte // taken from the template's server
}

// forEachMySQLImage runs fn on every pinned image, images in parallel.
func forEachMySQLImage(t *testing.T, tag string, fn func(lab *mysqlLab)) {
	docker := dockerAvailable(t)
	t.Cleanup(func() { docker.Close() })
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker CLI not on PATH")
	}
	for _, img := range mysqlTestImages {
		t.Run(img.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			if err := docker.EnsureImage(ctx, img.digest); err != nil {
				t.Fatal(err)
			}
			entrypoint, cmd, err := docker.ImageDefaults(ctx, img.digest)
			if err != nil {
				t.Fatal(err)
			}
			ct := l4Container{Name: "db", Image: img.image, RepoDigest: img.digest, Entrypoint: entrypoint, Cmd: cmd}
			if !ct.relaxesMySQLAuth() {
				t.Fatalf("relaxesMySQLAuth() = false with the image's defaults %v %v", entrypoint, cmd)
			}
			lab := &mysqlLab{t: t, docker: docker, ct: ct, flavor: ct.mysqlFlavor(),
				base: fmt.Sprintf("%smy%s-%s-%d", DrillPrefix, tag, img.name, os.Getpid())}
			lab.network = lab.base + "-net"
			if _, err := docker.CreateNetwork(ctx, lab.network); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := docker.RemoveNetwork(ctx, lab.network); err != nil {
					t.Errorf("remove network: %v", err)
				}
			})
			if lab.gateways, err = docker.NetworkGateways(ctx, lab.network); err != nil {
				t.Fatal(err)
			}
			fn(lab)
		})
	}
}

func (lab *mysqlLab) name(kind string) string {
	lab.objects++
	return fmt.Sprintf("%s-%s%d", lab.base, kind, lab.objects)
}

// cli runs the docker CLI and returns its standard output.
func (lab *mysqlLab) cli(args ...string) []byte {
	lab.t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("docker", args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		lab.t.Fatalf("docker %s: %v\n%s", args[0], err, stderr.String())
	}
	return out
}

func (lab *mysqlLab) volume() string {
	lab.t.Helper()
	name := lab.name("vol")
	if err := lab.docker.CreateVolume(context.Background(), name); err != nil {
		lab.t.Fatal(err)
	}
	lab.t.Cleanup(func() {
		if err := lab.docker.RemoveVolume(context.Background(), name); err != nil {
			lab.t.Errorf("remove volume: %v", err)
		}
	})
	return name
}

// create makes a server container on a data volume, not started.
func (lab *mysqlLab) create(volume string, env, cmd []string) string {
	lab.t.Helper()
	id, err := lab.docker.CreateContainer(context.Background(), ContainerSpec{
		Name: lab.name("db"), Image: lab.ct.imageRef(), Network: lab.network,
		Env: env, Entrypoint: lab.ct.Entrypoint, Cmd: cmd,
		Mounts: []VolumeMount{{Volume: volume, Dest: "/var/lib/mysql"}},
	})
	if err != nil {
		lab.t.Fatal(err)
	}
	lab.t.Cleanup(func() {
		if err := lab.docker.RemoveContainer(context.Background(), id); err != nil {
			lab.t.Errorf("remove container: %v", err)
		}
	})
	return id
}

func dbEnv(rootPassword, appPassword string) []string {
	return []string{"MYSQL_ROOT_PASSWORD=" + rootPassword, "MYSQL_DATABASE=app",
		"MYSQL_USER=wordpress", "MYSQL_PASSWORD=" + appPassword}
}

// createRelaxed makes a server the way L4 does, with sql as its init file.
// Every secret in its environment is the placeholder.
func (lab *mysqlLab) createRelaxed(volume, sql string) string {
	lab.t.Helper()
	ct := lab.ct
	ct.Env = dbEnv(l4Placeholder, l4Placeholder)
	id := lab.create(volume, ct.mysqlServerEnv(), ct.mysqlServerCmd())
	archive, err := initSQLArchive(sql, drillTestPassword)
	if err != nil {
		lab.t.Fatal(err)
	}
	lab.copyTo(id, "/", archive)
	return id
}

func (lab *mysqlLab) copyTo(id, dest string, archive []byte) {
	lab.t.Helper()
	if err := lab.docker.CopyTarTo(context.Background(), id, dest, bytes.NewReader(archive)); err != nil {
		lab.t.Fatal(err)
	}
}

func (lab *mysqlLab) start(id string) {
	lab.t.Helper()
	if err := lab.docker.StartContainer(context.Background(), id); err != nil {
		lab.t.Fatal(err)
	}
}

func (lab *mysqlLab) startReady(id string) {
	lab.t.Helper()
	lab.start(id)
	if err := waitMySQLReady(context.Background(), lab.docker, id, lab.flavor, 120*time.Second); err != nil {
		lab.t.Fatalf("%v\n%s", err, lab.docker.LogsTail(context.Background(), id, "20"))
	}
}

func (lab *mysqlLab) initSQL() string {
	return drillInitSQL(lab.flavor, lab.gateways, "lockpass", drillTestPassword)
}

// rootExec runs SQL over the socket as the production root account.
func (lab *mysqlLab) rootExec(id, sql string) (string, bool) {
	out, code, err := lab.docker.Exec(context.Background(), id,
		[]string{mysqlClient(lab.flavor), "-uroot", "-Nse", sql}, nil, []string{"MYSQL_PWD=" + prodRootPassword})
	return out, err == nil && code == 0
}

func (lab *mysqlLab) finalServer(id string) bool {
	comm, code, err := lab.docker.Exec(context.Background(), id, []string{"cat", "/proc/1/comm"}, nil, nil)
	return err == nil && code == 0 && isMySQLServer(strings.TrimSpace(comm))
}

func (lab *mysqlLab) waitUntil(id, what string, ok func() bool) {
	lab.t.Helper()
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if ok() {
			return
		}
	}
	lab.t.Fatalf("%s: timeout\n%s", what, lab.docker.LogsTail(context.Background(), id, "20"))
}

// prepareProduction initialises the template data directory with an
// unmodified server, and takes the dumps from it.
func (lab *mysqlLab) prepareProduction() {
	lab.t.Helper()
	lab.template = lab.volume()
	id := lab.create(lab.template, dbEnv(prodRootPassword, prodAppPassword), lab.ct.Cmd)
	lab.start(id)
	lab.waitUntil(id, "production server", func() bool {
		if !lab.finalServer(id) {
			return false
		}
		_, ok := lab.rootExec(id, "SELECT 1")
		return ok
	})
	sql := "CREATE TABLE app.t(id INT PRIMARY KEY); INSERT INTO app.t VALUES (1),(2); " +
		"CREATE USER 'gwuser'@'" + lab.gateways[0].String() + "' IDENTIFIED BY '" + prodAppPassword + "';"
	for user, host := range lab.maskedHosts() {
		sql += " CREATE USER '" + user + "'@'" + host + "' IDENTIFIED BY '" + prodAppPassword + "';"
	}
	if out, ok := lab.rootExec(id, sql); !ok {
		lab.t.Fatalf("prepare production accounts: %s", out)
	}
	dump := func(args ...string) []byte {
		tool := map[string]string{"mariadb": "mariadb-dump", "mysql": "mysqldump"}[lab.flavor]
		return lab.cli(append([]string{"exec", "-e", "MYSQL_PWD=" + prodRootPassword, id, tool, "-uroot", "--single-transaction"}, args...)...)
	}
	lab.dumps = map[string][]byte{
		"all databases":          dump("--all-databases"),
		"all databases, flushed": dump("--all-databases", "--flush-privileges"),
		"own CREATE USER": append(dump("app"), []byte("CREATE USER 'dumpuser'@'%' IDENTIFIED BY '"+prodAppPassword+"';\n"+
			"GRANT ALL ON app.* TO 'dumpuser'@'%';\n")...),
	}
	lab.cli("stop", "-t", "60", id)
}

// maskedHosts names accounts limited to a range that holds the gateway.
func (lab *mysqlLab) maskedHosts() map[string]string {
	prefix := netip.PrefixFrom(lab.gateways[0], 16).Masked()
	hosts := map[string]string{"maskuser": prefix.Addr().String() + "/255.255.0.0"}
	if lab.flavor == flavorMySQL {
		hosts["cidruser"] = prefix.String()
	}
	return hosts
}

// restoredVolume copies the template data directory into a new volume.
func (lab *mysqlLab) restoredVolume() string {
	lab.t.Helper()
	volume := lab.volume()
	lab.cli("run", "--rm", "--name", lab.name("cp"), "--label", DrillLabel+"=true", "--network", "none",
		"--tmpfs", "/var/lib/mysql", "-v", lab.template+":/from:ro", "-v", volume+":/to",
		"--entrypoint", "bash", lab.ct.imageRef(), "-c", "cp -a /from/. /to/")
	return volume
}

func (lab *mysqlLab) address(id string) string {
	lab.t.Helper()
	return strings.TrimSpace(string(lab.cli("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id)))
}

var clientError = regexp.MustCompile(`ERROR (\d+)`)

// login connects over TCP from a peer container or from the drill host. It
// returns "in", or the number of the error the client printed.
func (lab *mysqlLab) login(from, ip, user, password string) string {
	lab.t.Helper()
	network := lab.network
	if from == "host" {
		network = "host"
	}
	args := []string{"run", "--rm", "--name", lab.name(from), "--label", DrillLabel + "=true", "--network", network,
		"--tmpfs", "/var/lib/mysql", "-e", "MYSQL_PWD=" + password, lab.ct.imageRef(), mysqlClient(lab.flavor)}
	if lab.flavor == flavorMariaDB {
		args = append(args, "--disable-ssl-verify-server-cert")
	}
	args = append(args, "--connect-timeout=5", "-h", ip, "-u"+user, "-Nse", "SELECT 'logged-in'")
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err == nil && strings.Contains(string(out), "logged-in") {
		return "in"
	}
	if m := clientError.FindSubmatch(out); m != nil {
		return string(m[1])
	}
	return fmt.Sprintf("no answer (%v: %s)", err, out)
}

func (lab *mysqlLab) wantIn(from, ip, user string, passwords ...string) {
	lab.t.Helper()
	for _, password := range passwords {
		if got := lab.login(from, ip, user, password); got != "in" {
			lab.t.Errorf("%s as %s with %q: %s; want in", from, user, password, got)
		}
	}
}

// wantRefused requires an answer from the server: access denied, or the
// locked-account error of MariaDB (4151) or MySQL (3118).
func (lab *mysqlLab) wantRefused(from, ip, user string, passwords ...string) {
	lab.t.Helper()
	for _, password := range passwords {
		if got := lab.login(from, ip, user, password); !slices.Contains([]string{"1045", "3118", "4151"}, got) {
			lab.t.Errorf("%s as %s with %q: %s; want a refusal by the server", from, user, password, got)
		}
	}
}

// TestMySQLRestoredDirectory: the stack logs in with the placeholder and with
// production's passwords, and the drill host with neither.
func TestMySQLRestoredDirectory(t *testing.T) {
	forEachMySQLImage(t, "rest", func(lab *mysqlLab) {
		lab.prepareProduction()
		id := lab.createRelaxed(lab.restoredVolume(), lab.initSQL())
		lab.startReady(id)
		for _, round := range []string{"first start", "restart"} {
			lab.t.Log(round)
			ip := lab.address(id)
			lab.wantIn("peer", ip, "wordpress", l4Placeholder, prodAppPassword)
			lab.wantIn("peer", ip, "root", l4Placeholder, prodRootPassword)
			lab.wantRefused("peer", ip, "wordpress", "wrong")
			lab.wantRefused("host", ip, "wordpress", l4Placeholder, prodAppPassword)
			lab.wantRefused("host", ip, "root", l4Placeholder, prodRootPassword)
			lab.wantRefused("host", ip, "gwuser", l4Placeholder, prodAppPassword)
			for user := range lab.maskedHosts() {
				lab.wantRefused("host", ip, user, l4Placeholder, prodAppPassword)
			}
			lab.wantRefused("host", ip, drillDBUser, l4Placeholder, drillTestPassword)
			if round == "first start" {
				if err := lab.docker.RestartContainer(context.Background(), id); err != nil {
					t.Fatal(err)
				}
				if err := waitMySQLReady(context.Background(), lab.docker, id, lab.flavor, 120*time.Second); err != nil {
					lab.t.Fatal(err)
				}
			}
		}
		if n, err := countMySQLTables(context.Background(), lab.docker, id, lab.flavor); err != nil || n != 1 {
			lab.t.Errorf("countMySQLTables = %d, %v; want 1", n, err)
		}
	})
}

// TestMySQLFreshDirectory: a server initialised with the public placeholder
// refuses the host, and is not up while its image's init phase lasts.
func TestMySQLFreshDirectory(t *testing.T) {
	forEachMySQLImage(t, "fresh", func(lab *mysqlLab) {
		ctx := context.Background()
		id := lab.createRelaxed(lab.volume(), lab.initSQL())
		lab.copyTo(id, "/docker-entrypoint-initdb.d", initGateArchive(lab.t))
		lab.start(id)
		lab.waitUntil(id, "rf_drill on the temporary server", func() bool {
			_, code, err := execMySQLClient(ctx, lab.docker, id, lab.flavor, []string{"-Nse", "SELECT 1"}, nil)
			return err == nil && code == 0
		})
		if mysqlServerUp(ctx, lab.docker, id, lab.flavor) {
			lab.t.Error("mysqlServerUp is true during the init phase")
		}
		if out, code, err := lab.docker.Exec(ctx, id, []string{"touch", "/tmp/release"}, nil, nil); err != nil || code != 0 {
			lab.t.Fatalf("release the init phase: %v %s", err, out)
		}
		if err := waitMySQLReady(ctx, lab.docker, id, lab.flavor, 120*time.Second); err != nil {
			lab.t.Fatal(err)
		}
		ip := lab.address(id)
		lab.wantIn("peer", ip, "wordpress", l4Placeholder)
		lab.wantIn("peer", ip, "root", l4Placeholder)
		lab.wantRefused("host", ip, "wordpress", l4Placeholder)
		lab.wantRefused("host", ip, "root", l4Placeholder)
	})
}

// TestMySQLRelaxAfterDump: the accounts a dump brings take the placeholder,
// and the host stays out.
func TestMySQLRelaxAfterDump(t *testing.T) {
	forEachMySQLImage(t, "dump", func(lab *mysqlLab) {
		ctx := context.Background()
		lab.prepareProduction()
		for _, name := range []string{"all databases", "all databases, flushed", "own CREATE USER"} {
			lab.t.Log(name)
			id := lab.createRelaxed(lab.volume(), lab.initSQL())
			lab.startReady(id)
			out, code, err := execMySQLClient(ctx, lab.docker, id, lab.flavor, []string{"--binary-mode", "app"}, bytes.NewReader(lab.dumps[name]))
			if err != nil || code != 0 {
				lab.t.Fatalf("%s: import: exit %d, %v: %s", name, code, err, out)
			}
			if err := relaxMySQLAfterDump(ctx, lab.docker, id, lab.flavor); err != nil {
				lab.t.Errorf("%s: %v", name, err)
				continue
			}
			ip := lab.address(id)
			if name == "own CREATE USER" {
				lab.wantIn("peer", ip, "dumpuser", l4Placeholder, prodAppPassword)
				lab.wantIn("peer", ip, "wordpress", l4Placeholder)
				lab.wantRefused("host", ip, "dumpuser", l4Placeholder, prodAppPassword)
			} else {
				lab.wantIn("peer", ip, "wordpress", l4Placeholder, prodAppPassword)
				lab.wantIn("peer", ip, "root", l4Placeholder, prodRootPassword)
			}
			lab.wantRefused("host", ip, "wordpress", l4Placeholder, prodAppPassword)
			lab.wantRefused("host", ip, "root", l4Placeholder, prodRootPassword)
			if !mysqlServerUp(ctx, lab.docker, id, lab.flavor) {
				lab.t.Errorf("%s: %s cannot log in after the restart", name, drillDBUser)
			}
			if n, err := countMySQLTables(ctx, lab.docker, id, lab.flavor); err != nil || n != 1 {
				lab.t.Errorf("%s: countMySQLTables = %d, %v; want 1", name, n, err)
			}
			lab.cli("stop", "-t", "60", id)
		}
	})
}

// TestMySQLFailingInitFile stops the file at each point of the host lockout.
// rf_drill must never exist, and a completed lockout must hold. How far the
// host gets after an earlier stop is logged.
func TestMySQLFailingInitFile(t *testing.T) {
	forEachMySQLImage(t, "fail", func(lab *mysqlLab) {
		ctx := context.Background()
		lab.prepareProduction()
		lockout := hostLockoutSQL(lab.flavor, lab.gateways, "lockpass")
		type failure struct {
			name  string
			after int // statements of the lockout that run
		}
		points := []failure{{"before the lockout", 0}, {"after the account locks, before FLUSH", 1}, {"after FLUSH, before the anonymous account", 2}}
		if lab.flavor == flavorMySQL {
			points = []failure{{"before the lockout", 0}, {"after the account locks, before the anonymous account", 3}}
		}
		points = append(points, failure{"after the lockout", len(lockout)})
		for _, dir := range []string{"restored", "fresh"} {
			for _, point := range points {
				volume, rootPassword, appPassword := "", l4Placeholder, l4Placeholder
				if dir == "restored" {
					volume, rootPassword, appPassword = lab.restoredVolume(), prodRootPassword, prodAppPassword
				} else {
					volume = lab.volume()
				}
				id := lab.createRelaxed(volume, initSQLText(sessionSQL(lab.flavor), lockout[:point.after], []string{ghostSQL},
					lockout[point.after:], placeholderSQL(lab.flavor), drillUserSQL(lab.flavor, drillTestPassword)))
				lab.start(id)
				if dir == "fresh" && lab.flavor == flavorMySQL {
					// MySQL runs the file while it initialises the directory, and
					// aborts on the error: there is no server to log in to.
					err := waitMySQLReady(ctx, lab.docker, id, lab.flavor, 120*time.Second)
					logs := lab.docker.LogsTail(ctx, id, "40")
					if err == nil || !strings.Contains(err.Error(), "container exited") || !strings.Contains(logs, "data directory /var/lib/mysql/ is unusable") {
						lab.t.Errorf("%s, %s: waitMySQLReady = %v; want an exit during initialisation\n%s", dir, point.name, err, logs)
					}
					lab.t.Logf("RECORD %s | %s | container exited, no server", dir, point.name)
					continue
				}
				var ip string
				lab.waitUntil(id, "final server", func() bool {
					if !lab.finalServer(id) {
						return false
					}
					ip = lab.address(id)
					return lab.login("peer", ip, "wordpress", appPassword) == "in"
				})
				out, code, err := execMySQLClient(ctx, lab.docker, id, lab.flavor, []string{"-Nse", "SELECT 1"}, nil)
				if err != nil || code == 0 || !strings.Contains(out, "ERROR 1045 ") {
					lab.t.Errorf("%s, %s: rf_drill login: exit %d, %v: %s; want access denied", dir, point.name, code, err, out)
				}
				if mysqlServerUp(ctx, lab.docker, id, lab.flavor) {
					lab.t.Errorf("%s, %s: mysqlServerUp is true", dir, point.name)
				}
				results := []string{
					"root+own=" + lab.login("host", ip, "root", rootPassword),
					"wordpress+own=" + lab.login("host", ip, "wordpress", appPassword),
				}
				if dir == "restored" {
					results = append(results, "root+placeholder="+lab.login("host", ip, "root", l4Placeholder),
						"gwuser+own="+lab.login("host", ip, "gwuser", prodAppPassword))
				}
				lab.t.Logf("RECORD %s | %s | host: %s", dir, point.name, strings.Join(results, " "))
				if point.after == len(lockout) {
					lab.wantRefused("host", ip, "root", rootPassword, l4Placeholder)
					lab.wantRefused("host", ip, "wordpress", appPassword, l4Placeholder)
				}
				lab.cli("stop", "-t", "60", id)
			}
		}
	})
}

// TestMySQLHostGetsInWithoutLockout is the control for the refusals above:
// the same file without the lockout statements lets the host in.
func TestMySQLHostGetsInWithoutLockout(t *testing.T) {
	forEachMySQLImage(t, "open", func(lab *mysqlLab) {
		lab.prepareProduction()
		sql := initSQLText(sessionSQL(lab.flavor), placeholderSQL(lab.flavor), drillUserSQL(lab.flavor, drillTestPassword))
		id := lab.createRelaxed(lab.restoredVolume(), sql)
		lab.startReady(id)
		ip := lab.address(id)
		lab.wantIn("host", ip, "wordpress", l4Placeholder, prodAppPassword)
		lab.wantIn("host", ip, "root", l4Placeholder, prodRootPassword)

		id = lab.createRelaxed(lab.volume(), sql)
		lab.startReady(id)
		lab.wantIn("host", lab.address(id), "root", l4Placeholder)
	})
}

// TestWaitMySQLReadyFailsFast: a container that exits ends the wait.
func TestWaitMySQLReadyFailsFast(t *testing.T) {
	forEachMySQLImage(t, "exit", func(lab *mysqlLab) {
		id := lab.create(lab.volume(), dbEnv(l4Placeholder, l4Placeholder), []string{"--no-such-flag=1"})
		lab.start(id)
		began := time.Now()
		err := waitMySQLReady(context.Background(), lab.docker, id, lab.flavor, 120*time.Second)
		if err == nil || !strings.Contains(err.Error(), "container exited") {
			lab.t.Errorf("waitMySQLReady = %v; want an error for the exited container", err)
		}
		if took := time.Since(began); took > 60*time.Second {
			lab.t.Errorf("waitMySQLReady took %s on an exited container", took)
		}
	})
}

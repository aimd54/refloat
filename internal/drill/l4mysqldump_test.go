// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

const (
	testSandboxLine = `/*M!999999\- enable the sandbox mode */`
	testDumpHeader  = "-- MariaDB dump 10.19-11.8.10-MariaDB, for debian-linux-gnu (x86_64)\n--\n\n"
	testDumpBody    = "CREATE TABLE `a` (id int);\nINSERT INTO `a` VALUES (1);\nCREATE TABLE `b` (id int);\n\n"
	testDumpEnd     = "-- Dump completed on 2026-01-02  3:04:05\n"
	testDump        = testDumpHeader + testDumpBody + testDumpEnd
)

func gzipped(t *testing.T, parts ...string) string {
	t.Helper()
	var buf bytes.Buffer
	for _, part := range parts {
		w := gzip.NewWriter(&buf)
		if _, err := w.Write([]byte(part)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return buf.String()
}

func TestSniffDumpEngine(t *testing.T) {
	filler := strings.Repeat("INSERT INTO t VALUES (1);\n", 20000)
	compressed := gzipped(t, testDumpHeader+filler)
	for _, c := range []struct{ name, head, want string }{
		{"empty", "", ""},
		{"pg custom", "PGDMP\x01\x0e", "postgres"},
		{"pg_dump", "--\n-- PostgreSQL database dump\n--\n\n\\restrict abc\n", "postgres"},
		{"pg_dump CRLF", "--\r\n-- PostgreSQL database dump\r\n", "postgres"},
		{"pg_dumpall", "--\n-- PostgreSQL database cluster dump\n--\n", "postgres"},
		{"pg_dump gzip", gzipped(t, "--\n-- PostgreSQL database dump\n--\n"), "postgres"},
		{"pg tar", string(pgTarHead(t, "toc.dat")), "postgres"},
		{"pg custom gzip", gzipped(t, "PGDMP\x01\x0e"), "postgres"},
		{"another tar", string(pgTarHead(t, "etc/app.conf")), ""},
		{"sqlite", sqliteBak, ""},
		{"sql server", sqlServerBak, ""},
		{"mariadb", testDumpHeader, "mariadb"},
		{"mariadb after sandbox line", testSandboxLine + "\n" + testDumpHeader, "mariadb"},
		{"sandbox line alone", testSandboxLine + "\nCREATE TABLE a (id int);\n", "mariadb"},
		{"mysqldump from MariaDB", "-- MySQL dump 10.19  Distrib 10.3.39-MariaDB, for debian-linux-gnu (x86_64)\n", "mariadb"},
		{"mysql", "-- MySQL dump 10.13  Distrib 8.4.13, for Linux (x86_64)\n--\n-- Host: localhost    Database: app\n", "mysql"},
		{"mysql with a database named after MariaDB", "-- MySQL dump 10.13  Distrib 8.4.13, for Linux (x86_64)\n--\n-- Host: localhost    Database: MariaDB\n", "mysql"},
		{"byte order mark", "\ufeff-- MySQL dump 10.13  Distrib 8.4.13, for Linux (x86_64)\n", "mysql"},
		{"header after a statement", "SET foreign_key_checks=0;\n-- MySQL dump 10.13  Distrib 8.4.13, for Linux\n", "mysql"},
		{"gzip cut mid-stream", compressed[:len(compressed)/2], "mariadb"},
		{"gzip header only", compressed[:5], ""},
		{"header text inside a statement", "INSERT INTO a VALUES ('-- MySQL dump');\n", ""},
		{"no comments", "CREATE TABLE a (id int);\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := sniffDumpEngine([]byte(c.head)); got != c.want {
				t.Errorf("sniffDumpEngine() = %q; want %q", got, c.want)
			}
		})
	}
}

func TestMySQLDumpReader(t *testing.T) {
	compressed := gzipped(t, testDump)
	giant := "INSERT INTO `a` VALUES ('" + strings.Repeat("x", 5<<20) + "');\n"
	crlf := strings.ReplaceAll(testDump, "\n", "\r\n")
	for _, c := range []struct {
		name    string
		src     string
		want    string // SQL the client receives; "-" when a failure makes it irrelevant
		wantErr string // "" when Verify must accept the dump
		unknown bool
	}{
		{name: "complete", src: testDump, want: testDump},
		{name: "mysql header", src: "-- MySQL dump 10.13  Distrib 8.4.13\n" + testDumpBody + testDumpEnd, want: "-- MySQL dump 10.13  Distrib 8.4.13\n" + testDumpBody + testDumpEnd},
		{name: "skip-dump-date", src: testDumpHeader + testDumpBody + "-- Dump completed\n", want: testDumpHeader + testDumpBody + "-- Dump completed\n"},
		{name: "no final newline", src: strings.TrimSuffix(testDump, "\n"), want: strings.TrimSuffix(testDump, "\n")},
		{name: "blank lines after the marker", src: testDump + "\n \t\r\n\n", want: testDump + "\n \t\r\n\n"},
		{name: "CRLF", src: crlf, want: crlf},
		{name: "CRLF cut", src: strings.ReplaceAll(testDumpHeader+testDumpBody, "\n", "\r\n"), want: "-", wantErr: "Dump completed"},
		{name: "cut between statements", src: testDumpHeader + testDumpBody, want: testDumpHeader + testDumpBody, wantErr: "Dump completed"},
		{name: "cut inside the marker", src: testDumpHeader + testDumpBody + "-- Dump comp", want: "-", wantErr: "Dump completed"},
		{name: "header only", src: testDumpHeader, want: testDumpHeader, wantErr: "Dump completed"},
		{name: "empty", wantErr: "empty"},
		{name: "blank lines only", src: "\n \r\n", want: "\n \r\n", wantErr: "empty"},
		{name: "sandbox line only", src: testSandboxLine + "\n", wantErr: "empty"},
		{name: "empty gzip", src: gzipped(t, ""), wantErr: "empty"},
		{name: "skip-comments", src: testDumpBody, want: testDumpBody, unknown: true},
		{name: "marker without header", src: testDumpBody + testDumpEnd, want: testDumpBody + testDumpEnd},
		{name: "marker in the middle", src: testDump + testDumpBody, want: "-", wantErr: "Dump completed"},
		{name: "marker inside a string", src: testDumpHeader + "INSERT INTO `a` VALUES ('\n-- Dump completed\n');\n", want: "-", wantErr: "Dump completed"},
		{name: "marker later in the last line", src: testDumpHeader + "INSERT INTO `a` VALUES ('-- Dump completed');\n", want: "-", wantErr: "Dump completed"},
		{name: "marker after a giant line", src: testDumpHeader + giant + testDumpEnd, want: testDumpHeader + giant + testDumpEnd},
		{name: "giant line last", src: testDumpHeader + giant, want: testDumpHeader + giant, wantErr: "Dump completed"},
		{name: "sandbox line", src: testSandboxLine + "\n" + testDump, want: testDump},
		{name: "sandbox line as mariadb-dump writes it", src: testSandboxLine + " \n" + testDump, want: testDump},
		{name: "sandbox line with a space, CRLF", src: testSandboxLine + " \r\n" + crlf, want: crlf},
		{name: "sandbox line without a newline", src: testSandboxLine + " ", wantErr: "empty"},
		{name: "sandbox line CRLF", src: testSandboxLine + "\r\n" + crlf, want: crlf},
		{name: "sandbox line in gzip", src: gzipped(t, testSandboxLine+"\n"+testDump), want: testDump},
		{name: "sandbox line second", src: "\n" + testSandboxLine + "\n" + testDump, want: "\n" + testSandboxLine + "\n" + testDump},
		{name: "sandbox line with more text", src: testSandboxLine + " SELECT 1;\n" + testDump, want: testSandboxLine + " SELECT 1;\n" + testDump},
		{name: "gzip", src: compressed, want: testDump},
		{name: "gzip with several members", src: gzipped(t, testSandboxLine+"\n"+testDumpHeader, testDumpBody, testDumpEnd), want: testDump},
		{name: "gzip missing a member", src: gzipped(t, testDumpHeader, testDumpBody), want: "-", wantErr: "Dump completed"},
		{name: "gzip cut in the middle", src: compressed[:len(compressed)/2], want: "-", wantErr: "unexpected EOF"},
		{name: "gzip missing its last bytes", src: compressed[:len(compressed)-4], want: testDump, wantErr: "unexpected EOF"},
		{name: "gzip cut in its second member", src: compressed + compressed[:15], want: "-", wantErr: "unexpected EOF"},
		{name: "gzip with a wrong checksum", src: compressed[:len(compressed)-8] + "\x00\x00\x00\x00" + compressed[len(compressed)-4:], want: "-", wantErr: "checksum"},
		{name: "gzip followed by other bytes", src: compressed + "trailing bytes", want: "-", wantErr: "invalid header"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, feed := range []struct {
				name string
				wrap func(io.Reader) io.Reader
			}{
				{"whole", func(r io.Reader) io.Reader { return r }},
				{"data with EOF", iotest.DataErrReader},
				{"byte by byte", iotest.OneByteReader},
			} {
				r, err := newMySQLDumpReader(feed.wrap(strings.NewReader(c.src)))
				if err != nil {
					t.Fatalf("%s: newMySQLDumpReader() = %v", feed.name, err)
				}
				var got bytes.Buffer
				_, _ = io.Copy(&got, r) // the client sees a plain EOF whatever happened
				if c.want != "-" && got.String() != c.want {
					t.Errorf("%s: client received %d bytes %.200q; want %d bytes", feed.name, got.Len(), got.String(), len(c.want))
				}
				checkVerify(t, feed.name, r, c.wantErr)
				if c.wantErr == "" && r.CompletenessKnown() == c.unknown {
					t.Errorf("%s: CompletenessKnown() = %v", feed.name, !c.unknown)
				}
			}
		})
	}
}

func checkVerify(t *testing.T, name string, r *mysqlDumpReader, want string) {
	t.Helper()
	err := r.Verify()
	switch {
	case want == "" && err != nil:
		t.Errorf("%s: Verify() = %v; want nil", name, err)
	case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
		t.Errorf("%s: Verify() = %v; want an error with %q", name, err, want)
	}
}

// onceReader returns its data, then its error a single time, then EOF.
type onceReader struct {
	data io.Reader
	err  error
}

func (r *onceReader) Read(p []byte) (int, error) {
	n, err := r.data.Read(p)
	if errors.Is(err, io.EOF) && r.err != nil {
		err, r.err = r.err, nil
	}
	return n, err
}

// TestMySQLDumpReaderSourceError: a source error fails the dump wherever it
// happens, even when the bytes before it look like a whole dump.
func TestMySQLDumpReaderSourceError(t *testing.T) {
	broken := errors.New("repository went away")
	compressed := gzipped(t, testDump)
	for _, c := range []struct{ name, data string }{
		{"at once", ""},
		{"after one byte", "-"},
		{"after the sandbox line", testSandboxLine + "\n"},
		{"in the middle", testDumpHeader + strings.Repeat(testDumpBody, 5000)},
		{"after the marker", testDump},
		{"in gzip", compressed[:len(compressed)/2]},
		{"after gzip", compressed},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := newMySQLDumpReader(&onceReader{strings.NewReader(c.data), broken})
			if err == nil {
				_, _ = io.Copy(io.Discard, r)
				err = r.Verify()
			}
			if !errors.Is(err, broken) {
				t.Errorf("error = %v; want %v", err, broken)
			}
		})
	}
	t.Run("gzip with a broken header", func(t *testing.T) {
		if _, err := newMySQLDumpReader(strings.NewReader("\x1f\x8b\x08")); err == nil {
			t.Error("newMySQLDumpReader() accepted a cut gzip header")
		}
	})
}

// limitedWriter accepts n bytes, then refuses like a closed connection.
type limitedWriter struct{ n int }

func (w *limitedWriter) Write(p []byte) (int, error) {
	if len(p) > w.n {
		return w.n, io.ErrClosedPipe
	}
	w.n -= len(p)
	return len(p), nil
}

// TestMySQLDumpReaderClientStops: a client that leaves before the end of
// the input never makes a verified dump, even when only the write of the
// last bytes failed.
func TestMySQLDumpReaderClientStops(t *testing.T) {
	long := testDumpHeader + strings.Repeat(testDumpBody, 5000) + testDumpEnd
	for _, c := range []struct {
		name, src string
		accepts   int
	}{
		{"nothing read", testDump, 0},
		{"last bytes refused", testDump, len(testDump) - 1},
		{"in the middle", long, 100 << 10},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := newMySQLDumpReader(iotest.DataErrReader(strings.NewReader(c.src)))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.Copy(&limitedWriter{c.accepts}, r); err == nil {
				t.Fatal("the writer accepted everything")
			}
			checkVerify(t, c.name, r, "before the end")
		})
	}

	t.Run("source still blocked", func(t *testing.T) {
		pr, pw := io.Pipe()
		go func() { _, _ = io.WriteString(pw, testDump) }()
		r, err := newMySQLDumpReader(pr)
		if err != nil {
			t.Fatal(err)
		}
		copied := make(chan struct{})
		go func() {
			defer close(copied)
			_, _ = io.Copy(io.Discard, r)
		}()
		verified := make(chan error, 1)
		go func() { verified <- r.Verify() }()
		select {
		case err := <-verified:
			if err == nil {
				t.Error("Verify() = nil while the source is still open")
			}
		case <-time.After(10 * time.Second):
			t.Error("Verify() waits for the source")
		}
		pw.Close()
		<-copied
		checkVerify(t, "after the end", r, "")
	})
}

// repeatReader yields n bytes of one endless line.
type repeatReader struct{ n int }

func (r *repeatReader) Read(p []byte) (int, error) {
	if r.n == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.n)
	for i := range p[:n] {
		p[i] = 'x'
	}
	r.n -= n
	return n, nil
}

// TestMySQLDumpReaderMemory: one 256 MiB line passes without being held.
func TestMySQLDumpReaderMemory(t *testing.T) {
	const size = 256 << 20
	src := io.MultiReader(strings.NewReader(testDumpHeader), &repeatReader{size}, strings.NewReader("\n"+testDumpEnd))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	r, err := newMySQLDumpReader(src)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, r)
	if err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if n < size {
		t.Errorf("client received %d bytes; want more than %d", n, size)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 4<<20 {
		t.Errorf("allocated %d bytes for a %d byte line", used, size)
	}
	checkVerify(t, "giant line", r, "")
}

func TestMySQLImportArgs(t *testing.T) {
	for _, c := range []struct {
		db   string
		want []string
	}{
		{"", []string{"--binary-mode"}},
		{"app", []string{"--binary-mode", "--database=app"}},
		{"--force", []string{"--binary-mode", "--database=--force"}},
	} {
		if got := mysqlImportArgs(c.db); !slices.Equal(got, c.want) {
			t.Errorf("mysqlImportArgs(%q) = %q; want %q", c.db, got, c.want)
		}
	}
}

func TestMySQLDatabase(t *testing.T) {
	files := map[string]string{"/run/name": "app\n", "/run/old": "old\n", "/run/bare": "app", "/run/blank": "\n\n", "/run/crlf": "app\r\n"}
	for _, c := range []struct {
		name, image string
		env         []string
		want        string
	}{
		{"unset", "mariadb:11.8", nil, ""},
		{"mariadb name", "mariadb:11.8", []string{"MARIADB_DATABASE=app"}, "app"},
		{"mysql name on mariadb", "mariadb:11.8", []string{"MYSQL_DATABASE=app"}, "app"},
		{"mariadb name wins", "mariadb:11.8", []string{"MYSQL_DATABASE=old", "MARIADB_DATABASE=app"}, "app"},
		{"empty mariadb name", "mariadb:11.8", []string{"MARIADB_DATABASE=", "MYSQL_DATABASE=app"}, "app"},
		{"redacted mariadb name still wins", "mariadb:11.8", []string{"MARIADB_DATABASE=" + l4Placeholder, "MYSQL_DATABASE=app"}, ""},
		{"mysql", "mysql:8.4", []string{"MYSQL_DATABASE=app"}, "app"},
		{"mysql ignores mariadb name", "docker.io/library/mysql:8.4", []string{"MARIADB_DATABASE=other", "MYSQL_DATABASE=app"}, "app"},
		{"mysql with mariadb name only", "mysql:8.4", []string{"MARIADB_DATABASE=other"}, ""},
		{"percona ignores mariadb name", "percona:8.0", []string{"MARIADB_DATABASE=other"}, ""},
		{"redacted", "mysql:8.4", []string{"MYSQL_DATABASE=" + l4Placeholder}, ""},
		{"registry path is not the image", "registry.internal/mysql/mariadb:11.8", []string{"MARIADB_DATABASE=app"}, "app"},
		{"mariadb file", "mariadb:11.8", []string{"MARIADB_DATABASE_FILE=/run/name"}, "app"},
		{"mysql file on mariadb", "mariadb:11.8", []string{"MYSQL_DATABASE_FILE=/run/name"}, "app"},
		{"mariadb file wins over the mysql name", "mariadb:11.8", []string{"MYSQL_DATABASE=old", "MARIADB_DATABASE_FILE=/run/name"}, "app"},
		{"mariadb name wins over the mysql file", "mariadb:11.8", []string{"MYSQL_DATABASE_FILE=/run/old", "MARIADB_DATABASE=app"}, "app"},
		{"mariadb file wins over the mysql file", "mariadb:11.8", []string{"MYSQL_DATABASE_FILE=/run/old", "MARIADB_DATABASE_FILE=/run/name"}, "app"},
		{"blank mariadb file", "mariadb:11.8", []string{"MARIADB_DATABASE_FILE=/run/blank", "MYSQL_DATABASE=app"}, "app"},
		{"empty name beside a file", "mariadb:11.8", []string{"MARIADB_DATABASE=", "MARIADB_DATABASE_FILE=/run/name"}, "app"},
		{"mysql file", "mysql:8.4", []string{"MYSQL_DATABASE_FILE=/run/name"}, "app"},
		{"file without a newline", "mysql:8.4", []string{"MYSQL_DATABASE_FILE=/run/bare"}, "app"},
		{"only newlines are dropped", "mariadb:11.8", []string{"MARIADB_DATABASE_FILE=/run/crlf"}, "app\r"},
		{"mysql ignores the mariadb file", "mysql:8.4", []string{"MARIADB_DATABASE_FILE=/run/missing", "MYSQL_DATABASE=app"}, "app"},
		{"unset file", "mysql:8.4", []string{"MYSQL_DATABASE_FILE="}, ""},
	} {
		got, err := (l4Container{Image: c.image, Env: c.env}).mysqlDatabase(func(file string) (string, error) {
			if content, ok := files[file]; ok {
				return content, nil
			}
			return "", os.ErrNotExist
		})
		if err != nil || got != c.want {
			t.Errorf("%s: mysqlDatabase() = %q, %v; want %q", c.name, got, err, c.want)
		}
	}

	ct := l4Container{Image: "mysql:8.4", Env: []string{"MYSQL_DATABASE_FILE=/run/missing"}}
	_, err := ct.mysqlDatabase(func(string) (string, error) { return "", os.ErrNotExist })
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "MYSQL_DATABASE_FILE") {
		t.Errorf("unreadable file: error = %v; want one that names the variable", err)
	}
}

func TestMissingDatabaseName(t *testing.T) {
	const log = "[Note] [Entrypoint]: started.\n/usr/local/bin/docker-entrypoint.sh: line 36: /run/secrets/name: No such file or directory\n"
	for _, c := range []struct {
		name, image, env, log string
		want                  string // the variable to set, "" for no message
	}{
		{"mariadb", "mariadb:11.8", "MARIADB_DATABASE_FILE=/run/secrets/name", log, "MARIADB_DATABASE"},
		{"mysql variable on mariadb", "mariadb:11.8", "MYSQL_DATABASE_FILE=/run/secrets/name", log, "MYSQL_DATABASE"},
		{"mysql", "mysql:8.4", "MYSQL_DATABASE_FILE=/run/secrets/name", log, "MYSQL_DATABASE"},
		{"another file is missing", "mysql:8.4", "MYSQL_DATABASE_FILE=/run/name", log, ""},
		{"password file", "mysql:8.4", "MYSQL_PASSWORD_FILE=/run/secrets/name", log, ""},
		{"another failure", "mysql:8.4", "MYSQL_DATABASE_FILE=/run/secrets/name", "[ERROR] [Entrypoint]: no password", ""},
		{"another engine", "postgres:16", "MYSQL_DATABASE_FILE=/run/secrets/name", log, ""},
	} {
		got := l4Container{Image: c.image, Env: []string{c.env}}.missingDatabaseName(c.log)
		if c.want == "" && got != "" {
			t.Errorf("%s: missingDatabaseName() = %q; want none", c.name, got)
		}
		if c.want != "" && (!strings.Contains(got, "/run/secrets/name") || !strings.Contains(got, "Set "+c.want+" ")) {
			t.Errorf("%s: missingDatabaseName() = %q; want the file and how to set %s", c.name, got, c.want)
		}
	}
}

// TestMySQLDumpImport runs real dumps through the reader into the image's
// own client.
func TestMySQLDumpImport(t *testing.T) {
	docker := dockerAvailable(t)
	defer docker.Close()
	const password = "invented-root-password"
	for i, c := range []struct {
		name, image, client, dump, comm string
	}{
		{"mariadb", "mariadb@sha256:2b25eed044d8a905fc485627cd479a424b44561ae5f5a39b63cc3e89edbb20d8", "mariadb", "mariadb-dump", "mariadbd"},
		{"mysql", "mysql@sha256:40cbe63f35f4ebcf8261d4bf3eceabce8a7d0043fef38b36315206a0c91a60ea", "mysql", "mysqldump", "mysqld"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
			defer cancel()
			if err := docker.EnsureImage(ctx, c.image); err != nil {
				t.Fatal(err)
			}
			id, err := docker.CreateContainer(ctx, ContainerSpec{
				Name:  DrillPrefix + "l4dump-" + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(i),
				Image: c.image, Env: []string{"MYSQL_ROOT_PASSWORD=" + password},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := docker.RemoveContainer(context.Background(), id); err != nil {
					t.Errorf("remove container: %v", err)
				}
			}()
			if err := docker.StartContainer(ctx, id); err != nil {
				t.Fatal(err)
			}
			env := []string{"MYSQL_PWD=" + password}
			query := func(sql string) (string, int) {
				t.Helper()
				out, code, err := docker.Exec(ctx, id, []string{c.client, "-uroot", "-Nse", sql}, nil, env)
				if err != nil {
					t.Fatal(err)
				}
				return strings.TrimSpace(out), code
			}
			mustQuery := func(sql string) string {
				t.Helper()
				out, code := query(sql)
				if code != 0 {
					t.Fatalf("%s: exit %d: %s", sql, code, out)
				}
				return out
			}
			// feed imports src into db and returns the client's exit code.
			feed := func(src, db string) (*mysqlDumpReader, string, int) {
				t.Helper()
				r, err := newMySQLDumpReader(strings.NewReader(src))
				if err != nil {
					t.Fatal(err)
				}
				out, code, err := docker.Exec(ctx, id, append([]string{c.client, "-uroot"}, mysqlImportArgs(db)...), r, env)
				if err != nil {
					t.Fatal(err)
				}
				return r, out, code
			}

			ready := false
			for deadline := time.Now().Add(3 * time.Minute); !ready && time.Now().Before(deadline); time.Sleep(time.Second) {
				comm, code, err := docker.Exec(ctx, id, []string{"cat", "/proc/1/comm"}, nil, nil)
				if err == nil && code == 0 && strings.TrimSpace(comm) == c.comm {
					_, code = query("SELECT 1")
					ready = code == 0
				}
			}
			if !ready {
				t.Fatalf("server not ready:\n%s", docker.LogsTail(ctx, id, "40"))
			}

			mustQuery("CREATE DATABASE src; USE src;" +
				"CREATE TABLE anchor (id INT PRIMARY KEY, label TEXT);" +
				"INSERT INTO anchor VALUES (1,'bow'),(2,'it''s; \\\\! touch /tmp/pwned\\n-- Dump completed\\nstern');" +
				"CREATE TABLE keel (id INT PRIMARY KEY); INSERT INTO keel VALUES (7),(8),(9)")
			dump, code, err := docker.Exec(ctx, id, []string{"sh", "-c", c.dump + " -uroot src 2>/dev/null"}, nil, env)
			if err != nil || code != 0 {
				t.Fatalf("%s: exit %d, %v: %s", c.dump, code, err, dump)
			}
			if got := sniffDumpEngine([]byte(dump[:min(len(dump), 4096)])); got != c.name {
				t.Errorf("sniffDumpEngine() = %q; want %q", got, c.name)
			}
			if c.name == "mariadb" {
				r, err := newMySQLDumpReader(strings.NewReader(dump))
				if err != nil {
					t.Fatal(err)
				}
				first := make([]byte, len(mariadbDumpHeader))
				if _, err := io.ReadFull(r, first); err != nil || string(first) != mariadbDumpHeader {
					t.Errorf("client input starts %q, %v; want the sandbox line removed from %.60q", first, err, dump)
				}
			}
			const rows = "SELECT CONCAT((SELECT COUNT(*) FROM anchor),'/',(SELECT SUM(id) FROM keel),'/',(SELECT MD5(label) FROM anchor WHERE id=2))"
			want := mustQuery("USE src; " + rows)

			for db, src := range map[string]string{"plain": dump, "zipped": gzipped(t, dump), "-dashed": dump} {
				mustQuery("CREATE DATABASE `" + db + "`")
				r, out, code := feed(src, db)
				if code != 0 {
					t.Fatalf("%s: import exit %d: %s", db, code, out)
				}
				checkVerify(t, db, r, "")
				if !r.CompletenessKnown() {
					t.Errorf("%s: CompletenessKnown() = false for a default dump", db)
				}
				if got := mustQuery("USE `" + db + "`; " + rows); got != want {
					t.Errorf("%s: rows = %q; want %q", db, got, want)
				}
			}

			cut := strings.Index(dump, "DROP TABLE IF EXISTS `keel`")
			if cut < 0 {
				t.Fatalf("no second table in the dump:\n%s", dump)
			}
			mustQuery("CREATE DATABASE cut")
			r, out, code := feed(dump[:cut], "cut")
			if code != 0 {
				t.Errorf("cut dump: client exit %d (%s); the case needs a client that accepts it", code, out)
			}
			checkVerify(t, "cut dump", r, "Dump completed")
			if got := mustQuery("SELECT GROUP_CONCAT(table_name) FROM information_schema.tables WHERE table_schema='cut'"); got != "anchor" {
				t.Errorf("cut dump left tables %q; want only anchor", got)
			}

			mustQuery("CREATE DATABASE pwned")
			_, out, code = feed("-- MySQL dump\n\\! touch /tmp/pwned\n"+testDumpEnd, "pwned")
			if code == 0 {
				t.Errorf("a dump with a shell command passed: %s", out)
			}
			if out, code, err := docker.Exec(ctx, id, []string{"test", "!", "-e", "/tmp/pwned"}, nil, nil); err != nil || code != 0 {
				t.Errorf("the shell command ran: exit %d, %v %s", code, err, out)
			}
		})
	}
}

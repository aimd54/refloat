// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

package drill

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

const (
	// mariadbSandboxLine opens the dumps of current MariaDB tools. Older
	// clients refuse it.
	mariadbSandboxLine = `/*M!999999\- enable the sandbox mode */`

	mysqlDumpHeader   = "-- MySQL dump"
	mariadbDumpHeader = "-- MariaDB dump"
	mysqlDumpMarker   = "-- Dump completed"

	utf8BOM = "\ufeff"

	// dumpHeadBytes bounds how far into a dump its header is looked for.
	dumpHeadBytes = 4 << 10
	// sandboxPeekBytes holds the sandbox line and its line ending.
	sandboxPeekBytes = 64
	// dumpLineHead is how much of each line is kept to recognise it.
	dumpLineHead = 32
)

// sniffDumpEngine names the engine that wrote a dump, "postgres", "mariadb"
// or "mysql", from its first bytes, gzipped or not. It returns "" when they
// do not tell.
func sniffDumpEngine(head []byte) string {
	if isGzip(head) {
		zr, err := gzip.NewReader(bytes.NewReader(head))
		if err != nil {
			return ""
		}
		// The head ends mid-stream: what comes out before the error is enough.
		head, _ = io.ReadAll(io.LimitReader(zr, 64<<10))
	}
	if bytes.HasPrefix(head, []byte("PGDMP")) {
		return "postgres"
	}
	head = bytes.TrimPrefix(head, []byte(utf8BOM))
	if bytes.HasPrefix(head, []byte(mariadbSandboxLine)) {
		return "mariadb"
	}
	for line := range bytes.Lines(head) {
		switch {
		case bytes.HasPrefix(line, []byte("-- PostgreSQL database dump")),
			bytes.HasPrefix(line, []byte("-- PostgreSQL database cluster dump")):
			return "postgres"
		case bytes.HasPrefix(line, []byte(mariadbDumpHeader)):
			return "mariadb"
		case bytes.HasPrefix(line, []byte(mysqlDumpHeader)):
			// MariaDB's mysqldump names its server version on this line.
			if bytes.Contains(line, []byte("MariaDB")) {
				return "mariadb"
			}
			return "mysql"
		}
	}
	return ""
}

func isGzip(head []byte) bool {
	return len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b
}

// mysqlDumpReader yields the plain SQL of a MariaDB or MySQL dump for the
// client's stdin, and records whether the dump was read whole. Verify and
// CompletenessKnown may run while another goroutine is still reading.
type mysqlDumpReader struct {
	body *bufio.Reader

	mu   sync.Mutex
	scan dumpScan
	done bool  // the reader returned a clean EOF
	err  error // first read or decompression error
}

// newMySQLDumpReader decompresses gzip input and drops MariaDB's sandbox
// line when the dump starts with it.
func newMySQLDumpReader(src io.Reader) (*mysqlDumpReader, error) {
	raw := bufio.NewReaderSize(&stickyReader{r: src}, 64<<10)
	magic, err := raw.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read dump: %w", err)
	}
	body := raw
	if isGzip(magic) {
		zr, err := gzip.NewReader(raw)
		if err != nil {
			return nil, fmt.Errorf("read dump: gzip: %w", err)
		}
		body = bufio.NewReaderSize(&stickyReader{r: zr}, 64<<10)
	}

	// A read error here comes back on the next Read.
	head, _ := body.Peek(sandboxPeekBytes)
	if _, err := body.Discard(sandboxLineLen(head)); err != nil {
		return nil, fmt.Errorf("read dump: %w", err)
	}
	return &mysqlDumpReader{body: body}, nil
}

// sandboxLineLen is the length of the sandbox line that opens head, with its
// line ending, or 0. mariadb-dump writes a space after the comment.
func sandboxLineLen(head []byte) int {
	line, _, ended := bytes.Cut(head, []byte("\n"))
	if string(bytes.TrimRight(line, " \t\r")) != mariadbSandboxLine {
		return 0
	}
	switch {
	case ended:
		return len(line) + 1
	case len(head) < sandboxPeekBytes:
		return len(line) // the input ends here
	}
	return 0
}

// Read never returns data together with io.EOF, so a caller that could not
// pass the last bytes on does not reach the end.
func (r *mysqlDumpReader) Read(p []byte) (int, error) {
	n, err := r.body.Read(p)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scan.write(p[:n])
	switch {
	case errors.Is(err, io.EOF):
		if !r.done {
			r.done = true
			r.scan.endLine()
		}
	case err != nil && r.err == nil:
		r.err = err
	}
	return n, err
}

// Verify reports why the dump cannot be trusted to have been applied whole.
// Call it once the client has exited: the client's own exit code does not
// show a dump cut between two statements, nor a read error on its stdin.
func (r *mysqlDumpReader) Verify() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.err != nil:
		return fmt.Errorf("read dump: %w", r.err)
	case !r.done:
		return errors.New("the client stopped before the end of the dump")
	case !r.scan.text:
		return errors.New("the dump is empty")
	case r.scan.header && !r.scan.marker:
		return fmt.Errorf("the dump is cut short: its last line is not %q", mysqlDumpMarker)
	}
	return nil
}

// CompletenessKnown reports whether the dump carries the comments that show
// if it is whole. Dumps made with --skip-comments or --compact do not.
func (r *mysqlDumpReader) CompletenessKnown() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.scan.header || r.scan.marker
}

// dumpScan follows a dump line by line, keeping only the start of each line.
type dumpScan struct {
	line    []byte // first bytes of the current line
	offset  int64  // bytes seen before the current segment
	inHead  bool   // the current line starts within dumpHeadBytes
	started bool   // the current line has been entered
	filled  bool   // the current line is not blank

	text   bool // the dump has a line that is not blank
	header bool // a dump tool's header was found
	marker bool // the last line that is not blank is the closing marker
}

func (s *dumpScan) write(p []byte) {
	for len(p) > 0 {
		if !s.started {
			s.started = true
			s.inHead = s.offset < dumpHeadBytes
		}
		segment, _, ended := bytes.Cut(p, []byte("\n"))
		if room := dumpLineHead - len(s.line); room > 0 {
			s.line = append(s.line, segment[:min(room, len(segment))]...)
		}
		if !s.filled {
			s.filled = len(bytes.TrimLeft(segment, " \t\r")) > 0
		}
		consumed := len(segment)
		if ended {
			consumed++
			s.endLine()
		}
		s.offset += int64(consumed)
		p = p[consumed:]
	}
}

// endLine classifies the current line and starts the next one.
func (s *dumpScan) endLine() {
	if s.filled {
		s.text = true
		s.marker = bytes.HasPrefix(s.line, []byte(mysqlDumpMarker))
		if s.inHead {
			line := bytes.TrimPrefix(s.line, []byte(utf8BOM))
			s.header = s.header || bytes.HasPrefix(line, []byte(mysqlDumpHeader)) ||
				bytes.HasPrefix(line, []byte(mariadbDumpHeader))
		}
	}
	s.line, s.started, s.filled = s.line[:0], false, false
}

// stickyReader repeats the first error of r, which bufio.Reader.Peek
// would otherwise consume.
type stickyReader struct {
	r   io.Reader
	err error
}

func (s *stickyReader) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.r.Read(p)
	s.err = err
	return n, err
}

// mysqlImportArgs are the client arguments that import a dump into db, or
// into the databases the dump names when db is empty. --binary-mode keeps
// the client from running commands such as \! found in the dump.
func mysqlImportArgs(db string) []string {
	args := []string{"--binary-mode"}
	if db != "" {
		args = append(args, "--database="+db)
	}
	return args
}

// mysqlDatabase is the database the official image creates: MARIADB_DATABASE
// before MYSQL_DATABASE, and only the latter on MySQL images. It is empty
// when none is set or when the name was redacted.
func (ct l4Container) mysqlDatabase() string {
	base := imageBase(ct.Image)
	mysqlOnly := !strings.Contains(base, "mariadb") &&
		(strings.Contains(base, "mysql") || strings.Contains(base, "percona"))
	db := ct.envValue("MYSQL_DATABASE")
	if v := ct.envValue("MARIADB_DATABASE"); v != "" && !mysqlOnly {
		db = v
	}
	if db == l4Placeholder {
		return ""
	}
	return db
}

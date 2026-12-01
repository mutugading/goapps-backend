package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Names written by scripts/oracle/archive_spool.sql.
const (
	doneFile     = "DONE.LST"
	tablesFile   = "TABLES.lst"
	manifestFile = "MANIFEST.json"
	psvSuffix    = ".psv"
	maxProblems  = 20
)

// identRe matches an Oracle table or column name as it appears in DBA_TABLES / the PSV header.
var identRe = regexp.MustCompile(`^[A-Z][A-Z0-9_$#]*$`)

// Rejections of a spool folder. Wrapped with the table name where one applies.
var (
	ErrNoDone     = errors.New("DONE.LST tidak ada: spool terputus atau belum selesai")
	ErrNoTables   = errors.New("TABLES.lst tidak ada atau kosong")
	ErrMissing    = errors.New("tabel ada di TABLES.lst tetapi berkasnya tidak ada")
	ErrUnlisted   = errors.New("berkas .psv tidak ada di TABLES.lst")
	ErrEmptyFile  = errors.New("berkas kosong tanpa baris judul kolom")
	ErrBadHeader  = errors.New("baris judul kolom tidak valid")
	ErrBadColumns = errors.New("jumlah kolom baris tidak sama dengan judul")
	ErrBadName    = errors.New("nama tabel di TABLES.lst tidak valid")
	ErrDuplicate  = errors.New("nama tabel dobel di TABLES.lst")
)

// FileEntry is one spooled table in MANIFEST.json. Rows exclude the header line; a header-only file is a legitimate
// empty table (rows = 0), a zero-byte file is not.
type FileEntry struct {
	Table  string `json:"table"`
	File   string `json:"file"`
	Rows   int64  `json:"rows"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Manifest is the content of MANIFEST.json. It holds counts and hashes only, no row data.
type Manifest struct {
	Version         int            `json:"version"`
	Tables          int            `json:"tables"`
	Rows            int64          `json:"rows"`
	Bytes           int64          `json:"bytes"`
	TablesListSHA   string         `json:"tables_lst_sha256"`
	Files           []FileEntry    `json:"files"`
	ColumnsPerTable map[string]int `json:"columns"`
}

// manifestCmd implements `archive manifest`.
func manifestCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("manifest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "folder hasil archive_spool.sql (wajib)")
	out := fs.String("out", "", "berkas keluaran (default <dir>/MANIFEST.json)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dir == "" || fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "manifest: -dir wajib") //nolint:errcheck // nothing to do if stderr fails
		return exitUsage
	}
	m, err := BuildManifest(*dir)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "manifest: DITOLAK:", err) //nolint:errcheck // nothing to do if stderr fails
		return exitReject
	}
	dest := *out
	if dest == "" {
		dest = filepath.Join(*dir, manifestFile)
	}
	if err := writeManifest(dest, m); err != nil {
		_, _ = fmt.Fprintln(stderr, "manifest:", err) //nolint:errcheck // nothing to do if stderr fails
		return exitUsage
	}
	_, _ = fmt.Fprintf(stdout, "manifest tabel=%d baris=%d byte=%d -> %s\n", m.Tables, m.Rows, m.Bytes, dest) //nolint:errcheck // nothing to do if stdout fails
	return exitOK
}

// BuildManifest validates dir and returns its manifest. It returns an error listing every problem found (up to
// maxProblems) so the operator can fix a spool in one pass; nothing is written.
func BuildManifest(dir string) (*Manifest, error) {
	if !isRegular(filepath.Join(dir, doneFile)) {
		return nil, ErrNoDone
	}
	listRaw, err := os.ReadFile(filepath.Join(dir, tablesFile)) //nolint:gosec // operator-supplied folder
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNoTables, err) //nolint:errorlint // underlying cause is informational
	}
	tables, probs := parseTables(listRaw)
	if len(tables) == 0 && len(probs) == 0 {
		return nil, ErrNoTables
	}
	sum := sha256.Sum256(listRaw)
	m := &Manifest{Version: 1, TablesListSHA: hex.EncodeToString(sum[:]), ColumnsPerTable: map[string]int{}}
	listed := map[string]bool{}
	for _, t := range tables {
		listed[t] = true
	}
	for _, t := range tables {
		e, cols, err := scanTable(dir, t)
		if err != nil {
			probs = append(probs, fmt.Errorf("%s: %w", t, err))
			continue
		}
		m.Files = append(m.Files, e)
		m.ColumnsPerTable[t] = cols
		m.Rows += e.Rows
		m.Bytes += e.Bytes
	}
	probs = append(probs, unlisted(dir, listed)...)
	if len(probs) > 0 {
		return nil, joinProblems(probs)
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Table < m.Files[j].Table })
	m.Tables = len(m.Files)
	return m, nil
}

func isRegular(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// parseTables reads TABLES.lst: one name per line, blank lines and CR ignored.
func parseTables(raw []byte) ([]string, []error) {
	var tables []string
	var probs []error
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		if !identRe.MatchString(name) {
			probs = append(probs, fmt.Errorf("%w: %q", ErrBadName, name))
			continue
		}
		if seen[name] {
			probs = append(probs, fmt.Errorf("%w: %s", ErrDuplicate, name))
			continue
		}
		seen[name] = true
		tables = append(tables, name)
	}
	return tables, probs
}

// unlisted reports *.psv files that TABLES.lst does not name: the archive must be exactly the listed set.
func unlisted(dir string, listed map[string]bool) []error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return []error{err}
	}
	var probs []error
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, psvSuffix) {
			continue
		}
		if !listed[strings.TrimSuffix(n, psvSuffix)] {
			probs = append(probs, fmt.Errorf("%w: %s", ErrUnlisted, n))
		}
	}
	return probs
}

func joinProblems(probs []error) error {
	if len(probs) > maxProblems {
		more := len(probs) - maxProblems
		probs = append(probs[:maxProblems:maxProblems], fmt.Errorf("... dan %d masalah lain", more))
	}
	return errors.Join(probs...)
}

// scanTable streams <table>.psv once, computing sha256, bytes and rows, and checking that every line has as many
// '|' separated columns as the header (CRLF from a Windows sqlplus is tolerated). Lines may be arbitrarily long.
func scanTable(dir, table string) (FileEntry, int, error) {
	name := table + psvSuffix
	e := FileEntry{Table: table, File: name}
	path := filepath.Join(dir, name)
	if !isRegular(path) {
		return e, 0, ErrMissing
	}
	f, err := os.Open(path) //nolint:gosec // operator-supplied folder
	if err != nil {
		return e, 0, err
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only handle
	h := sha256.New()
	st := &lineScan{}
	buf := bufio.NewReaderSize(io.TeeReader(f, h), 1<<20)
	chunk := make([]byte, 1<<16)
	for {
		n, rerr := buf.Read(chunk)
		e.Bytes += int64(n)
		st.feed(chunk[:n])
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return e, 0, rerr
		}
	}
	st.finish()
	if e.Bytes == 0 || st.lines == 0 {
		return e, 0, ErrEmptyFile
	}
	if st.headerErr != nil {
		return e, 0, st.headerErr
	}
	if st.badLines > 0 {
		return e, 0, fmt.Errorf("%w: %d baris (pertama baris %d)", ErrBadColumns, st.badLines, st.firstBad)
	}
	e.Rows = st.lines - 1
	e.SHA256 = hex.EncodeToString(h.Sum(nil))
	return e, st.cols, nil
}

// lineScan counts lines and '|' per line without holding a line in memory.
type lineScan struct {
	lines     int64 // completed or final partial lines, header included
	cols      int   // columns in the header
	cur       int   // columns so far in the current line
	curLen    int64 // bytes in the current line (CR excluded)
	header    []byte
	inHeader  bool
	started   bool
	headerErr error
	badLines  int64
	firstBad  int64
}

func (s *lineScan) feed(p []byte) {
	for _, b := range p {
		if !s.started {
			s.started, s.inHeader, s.cur = true, true, 1
		}
		switch b {
		case '\n':
			s.endLine()
		case '\r':
			// CRLF line ending: not part of the data
		default:
			s.curLen++
			if s.inHeader {
				s.header = append(s.header, b)
			}
			if b == '|' {
				s.cur++
			}
		}
	}
}

func (s *lineScan) endLine() {
	s.lines++
	if s.lines == 1 {
		s.cols = s.cur
		s.checkHeader()
		s.inHeader = false
	} else if s.cur != s.cols {
		s.badLines++
		if s.firstBad == 0 {
			s.firstBad = s.lines
		}
	}
	s.cur, s.curLen = 1, 0
}

// finish closes a last line that has no trailing newline.
func (s *lineScan) finish() {
	if s.started && s.curLen > 0 {
		s.endLine()
	}
}

func (s *lineScan) checkHeader() {
	seen := map[string]bool{}
	for _, c := range strings.Split(string(s.header), "|") {
		if !identRe.MatchString(c) || seen[c] {
			s.headerErr = fmt.Errorf("%w: kolom %q", ErrBadHeader, c)
			return
		}
		seen[c] = true
	}
}

// writeManifest writes the manifest through a temporary file so a failure never leaves a half manifest.
func writeManifest(dest string, m *Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp) //nolint:errcheck // best effort cleanup
		return err
	}
	return nil
}

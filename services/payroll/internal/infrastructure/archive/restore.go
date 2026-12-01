package archive

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// RestorePrefix is the prefix of every restored table: the archive is loaded as text tables arc_<tabel> into a
// throwaway database, only to prove that it can be read back (08§7 syarat 3), never into payroll.
const RestorePrefix = "arc_"

// pgMaxIdent is PostgreSQL's identifier limit (NAMEDATALEN-1).
const pgMaxIdent = 63

// productionMarkers are substrings of a DSN (lower case) that point at the payroll production database: the payroll
// DB name (ADR 0001, D-66) and the in-cluster production endpoints (goapps-infra payroll-service overlays). They are a
// second line behind the allowlist (loopback or -allow-host, database arc_*), not the guard itself.
var productionMarkers = []string{"payroll_db", "pgbouncer-vps", "goapps-production"}

// Rejections of the restore guard.
var (
	ErrRestoreRefused = errors.New("restore ditolak")
	ErrRowCount       = errors.New("jumlah baris hasil restore tidak cocok dengan manifest")
)

// TableResult is one line of the restore report.
type TableResult struct {
	Table    string
	Target   string
	Manifest int64
	Loaded   int64
	OK       bool
}

// RestoreReport is the restore outcome: counts only.
type RestoreReport struct {
	Database string
	Tables   []TableResult
	OK       bool
	Lossy    int64 // lines that were not valid UTF-8 and were loaded as Latin-1 (same rule as the ETL source)
}

// CheckRestoreDSN accepts a DSN only when every host is loopback (localhost, 127.0.0.0/8, ::1, a unix socket path) or
// listed in allowHosts (exact, case-insensitive), and the database name starts with RestorePrefix; anything else is
// refused before a connection is made. Production markers are refused even when allow-listed. RestoreDB repeats the
// database checks on the live connection.
func CheckRestoreDSN(dsn string, allowHosts []string) error {
	low := strings.ToLower(dsn)
	for _, m := range productionMarkers {
		if strings.Contains(low, m) {
			return fmt.Errorf("%w: DSN menunjuk %q (production); restore hanya ke DB sementara", ErrRestoreRefused, m)
		}
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("%w: DSN tidak valid", ErrRestoreRefused)
	}
	if !strings.HasPrefix(cfg.Database, RestorePrefix) {
		return fmt.Errorf("%w: nama database harus berawalan %q (DB sementara khusus restore), bukan %q", ErrRestoreRefused, RestorePrefix, cfg.Database)
	}
	hosts := []string{cfg.Host}
	for _, fb := range cfg.Fallbacks {
		hosts = append(hosts, fb.Host)
	}
	for _, h := range hosts {
		if !hostAllowed(h, allowHosts) {
			return fmt.Errorf("%w: host %q bukan loopback dan tidak ada di -allow-host", ErrRestoreRefused, h)
		}
	}
	return nil
}

// hostAllowed is the host allowlist of CheckRestoreDSN.
func hostAllowed(h string, allow []string) bool {
	if strings.HasPrefix(h, "/") || strings.EqualFold(h, "localhost") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil && ip.IsLoopback() {
		return true
	}
	for _, a := range allow {
		if a = strings.TrimSpace(a); a != "" && strings.EqualFold(a, h) {
			return true
		}
	}
	return false
}

// RestoreDB loads every table of an opened archive into arc_<tabel> (all columns text, empty field = NULL) in one
// transaction and compares the loaded row counts with the manifest. The live database is checked first: its name must
// start with RestorePrefix (not payroll_db), must not hold a payroll schema (a copy of payroll is not a throwaway DB) and must not already hold
// one of the target tables.
func RestoreDB(ctx context.Context, dsn string, allowHosts []string, o *Opened) (*RestoreReport, error) {
	if err := CheckRestoreDSN(dsn, allowHosts); err != nil {
		return nil, err
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }() //nolint:errcheck // best effort on exit
	rep := &RestoreReport{OK: true}
	if err := guardLiveDB(ctx, conn, &rep.Database); err != nil {
		return nil, err
	}
	targets, err := restoreTargets(o.Manifest)
	if err != nil {
		return nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }() //nolint:errcheck // no-op after commit
	for _, f := range o.Manifest.Files {
		res, lossy, err := restoreTable(ctx, tx, o.Dir, f, targets[f.Table])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Table, err)
		}
		rep.Lossy += lossy
		rep.Tables = append(rep.Tables, res)
		rep.OK = rep.OK && res.OK
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if !rep.OK {
		return rep, ErrRowCount
	}
	return rep, nil
}

func guardLiveDB(ctx context.Context, conn *pgx.Conn, name *string) error {
	if err := conn.QueryRow(ctx, `SELECT current_database()`).Scan(name); err != nil {
		return fmt.Errorf("%w: current_database(): %w", ErrRestoreRefused, err)
	}
	if !strings.HasPrefix(*name, RestorePrefix) || strings.Contains(strings.ToLower(*name), "payroll_db") {
		return fmt.Errorf("%w: database %q bukan DB sementara %s*", ErrRestoreRefused, *name, RestorePrefix)
	}
	var payroll bool
	if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = 'payroll')`).Scan(&payroll); err != nil {
		return err
	}
	if payroll {
		return fmt.Errorf("%w: database %q memuat schema payroll (bukan DB sementara)", ErrRestoreRefused, *name)
	}
	return nil
}

// restoreTargets maps each table to arc_<tabel> (lower case) and refuses names that do not fit PostgreSQL.
func restoreTargets(m *Manifest) (map[string]string, error) {
	out := map[string]string{}
	for _, f := range m.Files {
		t := RestorePrefix + strings.ToLower(f.Table)
		if len(t) > pgMaxIdent {
			return nil, fmt.Errorf("%w: nama %s lebih dari %d karakter", ErrRestoreRefused, t, pgMaxIdent)
		}
		out[f.Table] = t
	}
	return out, nil
}

func restoreTable(ctx context.Context, tx pgx.Tx, dir string, f FileEntry, target string) (TableResult, int64, error) {
	res := TableResult{Table: f.Table, Target: target, Manifest: f.Rows}
	fh, err := os.Open(filepath.Join(dir, f.File)) //nolint:gosec // validated name inside our temp dir
	if err != nil {
		return res, 0, err
	}
	defer func() { _ = fh.Close() }() //nolint:errcheck // read-only handle
	src := newPSVSource(fh)
	cols, err := src.header()
	if err != nil {
		return res, 0, err
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, pgx.Identifier{target}.Sanitize()).Scan(&exists); err != nil {
		return res, 0, err
	}
	if exists {
		return res, 0, fmt.Errorf("%w: tabel %s sudah ada (pakai DB sementara yang kosong)", ErrRestoreRefused, target)
	}
	defs := make([]string, len(cols))
	for i, c := range cols {
		defs[i] = pgx.Identifier{c}.Sanitize() + " text"
	}
	if _, err := tx.Exec(ctx, "CREATE TABLE "+pgx.Identifier{target}.Sanitize()+" ("+strings.Join(defs, ", ")+")"); err != nil {
		return res, 0, err
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{target}, cols, src); err != nil {
		return res, 0, err
	}
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM "+pgx.Identifier{target}.Sanitize()).Scan(&res.Loaded); err != nil {
		return res, 0, err
	}
	res.OK = res.Loaded == f.Rows && src.rows == f.Rows
	return res, src.lossy, nil
}

// psvSource feeds PSV data lines to CopyFrom one at a time (no table is held in memory).
type psvSource struct {
	r     *bufio.Reader
	ncol  int
	cur   []any
	err   error
	rows  int64
	lossy int64
}

func newPSVSource(r io.Reader) *psvSource { return &psvSource{r: bufio.NewReaderSize(r, 1<<20)} }

func (s *psvSource) readLine() (string, bool, error) {
	b, err := s.r.ReadBytes('\n')
	if len(b) == 0 && err != nil {
		if errors.Is(err, io.EOF) {
			return "", false, nil
		}
		return "", false, err
	}
	b = []byte(strings.TrimRight(string(b), "\r\n"))
	line, lossy := decodeLatin1(b)
	if lossy {
		s.lossy++
	}
	return line, true, nil
}

// header reads the column line and returns lower-case column names.
func (s *psvSource) header() ([]string, error) {
	line, ok, err := s.readLine()
	if err != nil || !ok {
		return nil, fmt.Errorf("%w: judul kolom tidak terbaca", ErrBadHeader)
	}
	cols := strings.Split(line, "|")
	for i, c := range cols {
		if !identRe.MatchString(c) || len(c) > pgMaxIdent {
			return nil, fmt.Errorf("%w: kolom %q", ErrBadHeader, c)
		}
		cols[i] = strings.ToLower(c)
	}
	s.ncol = len(cols)
	return cols, nil
}

// Next implements pgx.CopyFromSource. A blank final line (trailing newline) is not a row; the manifest counts the
// same way.
func (s *psvSource) Next() bool {
	line, ok, err := s.readLine()
	if err != nil {
		s.err = err
		return false
	}
	if !ok {
		return false
	}
	f := strings.Split(line, "|")
	if len(f) != s.ncol {
		s.err = fmt.Errorf("%w: baris data %d", ErrBadColumns, s.rows+1)
		return false
	}
	s.cur = make([]any, s.ncol)
	for i, v := range f {
		if v != "" {
			s.cur[i] = v
		}
	}
	s.rows++
	return true
}

// Values implements pgx.CopyFromSource.
func (s *psvSource) Values() ([]any, error) { return s.cur, nil }

// Err implements pgx.CopyFromSource.
func (s *psvSource) Err() error { return s.err }

// decodeLatin1 returns b as UTF-8; bytes that are not valid UTF-8 (legacy Oracle spools) become Latin-1 runes, the
// rule of etl.decodeLine, so a restore never fails on sqlstate 22021.
func decodeLatin1(b []byte) (string, bool) {
	if utf8.Valid(b) {
		return string(b), false
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if r == utf8.RuneError && n == 1 {
			r = rune(b[0])
		}
		sb.WriteRune(r)
		b = b[n:]
	}
	return sb.String(), true
}

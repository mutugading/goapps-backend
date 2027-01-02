// Package archive tests `archive restore` (T083, 08§7 syarat 3) against a real PostgreSQL 18 (testcontainers): a
// synthetic spool is manifested, encrypted to two throwaway GPG keys, decrypted with each key and loaded into
// arc_<tabel> of a throwaway database; row counts must match the manifest.
//
// Gated by INTEGRATION_TEST=true (needs Docker and gpg).
package archive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/archive"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/archive/archivetest"
)

var baseDSN string // superuser DSN of the container's "postgres" database, used to create per-test databases

// allow is the container host when it is not loopback (Docker-in-Docker CI), so the allowlist accepts it.
var allow []string

func TestMain(m *testing.M) {
	if os.Getenv("INTEGRATION_TEST") != "true" {
		fmt.Println("skip archive tests: INTEGRATION_TEST != true")
		os.Exit(0)
	}
	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, "postgres:18-alpine",
		tcpostgres.WithDatabase("postgres"), tcpostgres.WithUsername("postgres"), tcpostgres.WithPassword("postgres"),
		testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).WithStartupTimeout(60*time.Second)))
	if err != nil {
		fmt.Fprintln(os.Stderr, "postgres:", err)
		os.Exit(1)
	}
	baseDSN, err = ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		fmt.Fprintln(os.Stderr, "dsn:", err)
		os.Exit(1)
	}
	if cfg, err := pgx.ParseConfig(baseDSN); err == nil {
		allow = []string{cfg.Host}
	}
	code := m.Run()
	_ = testcontainers.TerminateContainer(ctr) //nolint:errcheck // test teardown
	os.Exit(code)
}

// newDB creates an empty database and returns its DSN.
func newDB(t *testing.T, name string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }() //nolint:errcheck // test
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgx.ParseConfig(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("postgres://postgres:postgres@%s:%d/%s?sslmode=disable", cfg.Host, cfg.Port, name)
}

// spool writes a synthetic spool: an empty junk table, CRLF without a final newline, a non-UTF-8 byte (Latin-1
// legacy text) and empty fields (NULL).
func spool(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"DONE.LST":                 "DONE 3 tabel\n",
		"TABLES.lst":               "MGT_PAYROLL_MAIN\nMGT_PAYROLL_EMP_TEMP\nMGT_THR_DETAIL_DUMMY\n",
		"MGT_PAYROLL_MAIN.psv":     "PM_NIK|PM_AMT|PM_NOTE\n0001|1000.50|caf\xe9\n0002|2000|\n0003||x\n",
		"MGT_PAYROLL_EMP_TEMP.psv": "PE_NIK|PE_NAMA\n",
		"MGT_THR_DETAIL_DUMMY.psv": "TD_NIK|TD_AMT\r\n9|1\r\n8|2",
	}
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m, err := archive.BuildManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := archive.WriteManifest(filepath.Join(dir, archive.ManifestFile), m); err != nil {
		t.Fatal(err)
	}
	return dir
}

type sealed struct {
	file     string
	manifest []byte
	a, b     archivetest.Key
}

func seal(t *testing.T) sealed {
	t.Helper()
	if !archivetest.Available() {
		t.Skip("gpg tidak terpasang")
	}
	dir := spool(t)
	a, b := archivetest.NewKey(t, "HolderA"), archivetest.NewKey(t, "HolderB")
	out := filepath.Join(t.TempDir(), "arsip.tar.gpg")
	if _, err := archive.Encrypt(context.Background(), archive.GPG{Home: archivetest.PublicRing(t, a, b)}, dir, out, []string{a.FPR, b.FPR}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, archive.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	return sealed{file: out, manifest: raw, a: a, b: b}
}

func TestRestore_EachKeyRowCountsMatch(t *testing.T) {
	s := seal(t)
	ctx := context.Background()
	for i, k := range []archivetest.Key{s.a, s.b} {
		dsn := newDB(t, fmt.Sprintf("arc_tmp_%d", i))
		o, err := archive.Open(ctx, k.GPG(), s.file, t.TempDir(), s.manifest)
		if err != nil {
			t.Fatalf("open with key %d: %v", i, err)
		}
		rep, err := archive.RestoreDB(ctx, dsn, allow, o)
		if cerr := o.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		if err != nil || !rep.OK || len(rep.Tables) != 3 || rep.Lossy != 1 {
			t.Fatalf("key %d: err=%v rep=%+v", i, err, rep)
		}
		want := map[string]int64{"arc_mgt_payroll_main": 3, "arc_mgt_payroll_emp_temp": 0, "arc_mgt_thr_detail_dummy": 2}
		for _, r := range rep.Tables {
			if r.Loaded != want[r.Target] || r.Manifest != want[r.Target] {
				t.Errorf("key %d %s loaded=%d manifest=%d", i, r.Target, r.Loaded, r.Manifest)
			}
		}
		checkContent(t, dsn)
	}
}

func checkContent(t *testing.T, dsn string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }() //nolint:errcheck // test
	var note string
	var nulls int
	if err := conn.QueryRow(ctx, `SELECT pm_note FROM arc_mgt_payroll_main WHERE pm_nik = '0001'`).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if note != "café" {
		t.Errorf("latin-1 note = %q", note)
	}
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM arc_mgt_payroll_main WHERE pm_amt IS NULL OR pm_note IS NULL`).Scan(&nulls); err != nil {
		t.Fatal(err)
	}
	if nulls != 2 {
		t.Errorf("NULL rows = %d", nulls)
	}
}

func TestRestore_RefusesUnsafeTargets(t *testing.T) {
	s := seal(t)
	ctx := context.Background()
	open := func() *archive.Opened {
		o, err := archive.Open(ctx, s.a.GPG(), s.file, t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = o.Close() }) //nolint:errcheck // test
		return o
	}

	t.Run("DB berschema payroll", func(t *testing.T) {
		dsn := newDB(t, "arc_copy_of_prod")
		exec(t, dsn, `CREATE SCHEMA payroll`)
		if _, err := archive.RestoreDB(ctx, dsn, allow, open()); !errors.Is(err, archive.ErrRestoreRefused) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("tabel tujuan sudah ada", func(t *testing.T) {
		dsn := newDB(t, "arc_used")
		exec(t, dsn, `CREATE TABLE arc_mgt_thr_detail_dummy (x text)`)
		if _, err := archive.RestoreDB(ctx, dsn, allow, open()); !errors.Is(err, archive.ErrRestoreRefused) {
			t.Fatalf("err = %v", err)
		}
		// One transaction: nothing of the earlier tables stays behind.
		var n int
		queryInt(t, dsn, `SELECT count(*) FROM pg_tables WHERE tablename LIKE 'arc_mgt_payroll%'`, &n)
		if n != 0 {
			t.Errorf("%d tables left after refused restore", n)
		}
	})
	t.Run("jumlah baris beda", func(t *testing.T) {
		dsn := newDB(t, "arc_count")
		o := open()
		o.Manifest.Files[0].Rows++ // as if the manifest promised one more row than the archive holds
		rep, err := archive.RestoreDB(ctx, dsn, allow, o)
		if !errors.Is(err, archive.ErrRowCount) || rep == nil || rep.OK {
			t.Fatalf("err = %v rep = %+v", err, rep)
		}
	})
	t.Run("DB bukan arc_", func(t *testing.T) {
		dsn := newDB(t, "scratch")
		if _, err := archive.RestoreDB(ctx, dsn, allow, open()); !errors.Is(err, archive.ErrRestoreRefused) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("host bukan loopback tanpa allow", func(t *testing.T) {
		if _, err := archive.RestoreDB(ctx, "postgres://postgres:postgres@10.20.30.40:5432/arc_x?connect_timeout=1", nil, open()); !errors.Is(err, archive.ErrRestoreRefused) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("DSN payroll_db", func(t *testing.T) {
		if _, err := archive.RestoreDB(ctx, "postgres://postgres:postgres@127.0.0.1:1/payroll_db", nil, open()); !errors.Is(err, archive.ErrRestoreRefused) {
			t.Fatalf("err = %v", err)
		}
	})
}

func exec(t *testing.T, dsn, sql string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }() //nolint:errcheck // test
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func queryInt(t *testing.T, dsn, sql string, v *int) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }() //nolint:errcheck // test
	if err := conn.QueryRow(ctx, sql).Scan(v); err != nil {
		t.Fatal(err)
	}
}

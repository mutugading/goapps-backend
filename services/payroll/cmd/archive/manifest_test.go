package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/archive"
)

// synth writes a synthetic spool folder: files maps name -> content ("" skips the file).
func synth(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func complete() map[string]string {
	return map[string]string{
		"DONE.LST":                 "DONE 3 tabel 2026-12-01 10:00:00\n",
		"TABLES.lst":               "MGT_PAYROLL_MAIN\nMGT_PAYROLL_EMP_TEMP\nMGT_THR_DETAIL_DUMMY\n",
		"MGT_PAYROLL_MAIN.psv":     "PM_NIK|PM_AMT\n1|10\n2|20\n",
		"MGT_PAYROLL_EMP_TEMP.psv": "PE_NIK|PE_NAMA\n",                   // junk table, header only = 0 rows
		"MGT_THR_DETAIL_DUMMY.psv": "TD_NIK|TD_AMT\r\n9|1\r\n8|2\r\n7|3", // CRLF and no final newline
	}
}

func TestManifest_Complete(t *testing.T) {
	dir := synth(t, complete())
	var out, errb bytes.Buffer
	if code := manifestCmd([]string{"-dir", dir}, &out, &errb); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	raw, err := os.ReadFile(filepath.Join(dir, archive.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var m archive.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if m.Tables != 3 || m.Rows != 5 || len(m.Files) != 3 {
		t.Fatalf("tables=%d rows=%d files=%d", m.Tables, m.Rows, len(m.Files))
	}
	want := map[string]int64{"MGT_PAYROLL_MAIN": 2, "MGT_PAYROLL_EMP_TEMP": 0, "MGT_THR_DETAIL_DUMMY": 3}
	for _, f := range m.Files {
		if f.Rows != want[f.Table] {
			t.Errorf("%s rows %d want %d", f.Table, f.Rows, want[f.Table])
		}
		body, _ := os.ReadFile(filepath.Join(dir, f.File)) //nolint:errcheck // test
		sum := sha256.Sum256(body)
		if f.SHA256 != hex.EncodeToString(sum[:]) || f.Bytes != int64(len(body)) {
			t.Errorf("%s hash/bytes mismatch", f.Table)
		}
	}
	if m.Files[0].Table != "MGT_PAYROLL_EMP_TEMP" {
		t.Errorf("files not sorted: %s first", m.Files[0].Table)
	}
	// Idempotent: a second run (MANIFEST.json now in the folder) gives the same result, and the manifest is not a table.
	if code := manifestCmd([]string{"-dir", dir}, &out, &errb); code != exitOK {
		t.Fatalf("second run exit %d: %s", code, errb.String())
	}
	raw2, _ := os.ReadFile(filepath.Join(dir, archive.ManifestFile)) //nolint:errcheck // test
	if !bytes.Equal(raw, raw2) {
		t.Error("manifest changed between runs")
	}
}

func TestManifest_Rejections(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]string)
		want   error
	}{
		{"kurang satu tabel", func(f map[string]string) { delete(f, "MGT_THR_DETAIL_DUMMY.psv") }, archive.ErrMissing},
		{"tanpa DONE", func(f map[string]string) { delete(f, "DONE.LST") }, archive.ErrNoDone},
		{"tanpa TABLES.lst", func(f map[string]string) { delete(f, "TABLES.lst") }, archive.ErrNoTables},
		{"TABLES.lst kosong", func(f map[string]string) { f["TABLES.lst"] = "\n" }, archive.ErrNoTables},
		{"berkas nol byte", func(f map[string]string) { f["MGT_PAYROLL_EMP_TEMP.psv"] = "" }, archive.ErrEmptyFile},
		{"kolom rusak", func(f map[string]string) { f["MGT_PAYROLL_MAIN.psv"] = "PM_NIK|PM_AMT\n1|10\n2|20|x\n" }, archive.ErrBadColumns},
		{"kolom kurang", func(f map[string]string) { f["MGT_PAYROLL_MAIN.psv"] = "PM_NIK|PM_AMT\n1\n" }, archive.ErrBadColumns},
		{"judul bukan nama kolom", func(f map[string]string) { f["MGT_PAYROLL_MAIN.psv"] = "1|10\n2|20\n" }, archive.ErrBadHeader},
		{"judul kolom dobel", func(f map[string]string) { f["MGT_PAYROLL_MAIN.psv"] = "A|A\n1|2\n" }, archive.ErrBadHeader},
		{"psv tak terdaftar", func(f map[string]string) { f["MGT_PAYROLL_X.psv"] = "A\n1\n" }, archive.ErrUnlisted},
		{"nama tabel tak valid", func(f map[string]string) { f["TABLES.lst"] += "../etc/passwd\n" }, archive.ErrBadName},
		{"nama dobel", func(f map[string]string) { f["TABLES.lst"] += "MGT_PAYROLL_MAIN\n" }, archive.ErrDuplicate},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := complete()
			c.mutate(files)
			dir := synth(t, files)
			if _, err := archive.BuildManifest(dir); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			var out, errb bytes.Buffer
			if code := manifestCmd([]string{"-dir", dir}, &out, &errb); code != exitReject || out.Len() != 0 {
				t.Fatalf("exit %d out %q", code, out.String())
			}
			if _, err := os.Stat(filepath.Join(dir, archive.ManifestFile)); err == nil {
				t.Error("MANIFEST.json written for a rejected folder")
			}
		})
	}
}

func TestManifest_AllProblemsListed(t *testing.T) {
	files := complete()
	delete(files, "MGT_THR_DETAIL_DUMMY.psv")
	files["MGT_PAYROLL_MAIN.psv"] = "PM_NIK|PM_AMT\n1\n"
	_, err := archive.BuildManifest(synth(t, files))
	if !errors.Is(err, archive.ErrMissing) || !errors.Is(err, archive.ErrBadColumns) {
		t.Fatalf("want both problems, got %v", err)
	}
}

func TestManifest_UsageAndLeak(t *testing.T) {
	for _, args := range [][]string{{}, {"-bogus"}, {"-dir", "x", "extra"}} {
		var out, errb bytes.Buffer
		if code := manifestCmd(args, &out, &errb); code != exitUsage {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	// Row data never appears in messages or in the manifest: only names, counts, hashes.
	files := complete()
	files["MGT_PAYROLL_MAIN.psv"] = "PM_NIK|PM_AMT\nSECRETNIK|1|2\n"
	dir := synth(t, files)
	var out, errb bytes.Buffer
	if code := manifestCmd([]string{"-dir", dir}, &out, &errb); code != exitReject || strings.Contains(errb.String(), "SECRETNIK") {
		t.Fatalf("exit %d msg %q", code, errb.String())
	}
}

func TestManifest_ColumnsRecorded(t *testing.T) {
	m, err := archive.BuildManifest(synth(t, complete()))
	if err != nil {
		t.Fatal(err)
	}
	if m.ColumnsPerTable["MGT_PAYROLL_MAIN"] != 2 {
		t.Errorf("columns = %v", m.ColumnsPerTable)
	}
}

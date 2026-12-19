package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigrationLogArgs(t *testing.T) {
	if err := migrationLog([]string{"-dsn", ""}); err == nil || !strings.Contains(err.Error(), "wajib") {
		t.Fatalf("want required-flag error, got %v", err)
	}
}

// A report from `recon validate` without -dump is refused before any DB connection is made (not 08§6 evidence).
func TestMigrationLogRejectsReportWithoutDump(t *testing.T) {
	p := filepath.Join(t.TempDir(), "validate.json")
	if err := os.WriteFile(p, []byte(`{"company_id":1,"yymm_from":202601,"yymm_to":202601,"periods":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	err := migrationLog([]string{"-report", p, "-dsn", "postgres://invalid.invalid/none"})
	if err == nil || !strings.Contains(err.Error(), "dump_compare") {
		t.Fatalf("want dump_compare rejection, got %v", err)
	}
}

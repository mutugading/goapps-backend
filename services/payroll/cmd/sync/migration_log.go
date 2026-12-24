package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"os"

	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
)

// migrationLog records a `recon validate -dump -out` report in pyr_migration_log (T081, D-88 (6a), 08§6): one row per
// (yymm, division, check) plus the report-wide UNMAPPED and PII checks. Exit is non-zero when any check failed, so the
// evidence of a failing validation is stored but never looks like a pass.
func migrationLog(args []string) error {
	fs := flag.NewFlagSet("migration-log", flag.ExitOnError)
	report := fs.String("report", "", "laporan JSON recon validate (-out) yang dijalankan dengan -dump")
	dsn := cliutil.SecretString(fs, "dsn", "DSN role payroll_etl", "PAYROLL_ETL_DSN")
	company := fs.Int("company", 0, "pyr_company.pco_company_id (0 = company_id di laporan)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *report == "" || *dsn == "" {
		return fmt.Errorf("-report dan -dsn (atau PAYROLL_ETL_DSN) wajib")
	}
	f, err := os.Open(*report) //nolint:gosec // path is an operator flag
	if err != nil {
		return err
	}
	rep, rows, perr := etl.ParseValidateReport(f)
	if cerr := f.Close(); cerr != nil {
		fmt.Fprintln(os.Stderr, "close:", cerr)
	}
	if perr != nil {
		return perr
	}
	id := *company
	if id == 0 {
		id = int(rep.CompanyID)
	}
	if id <= 0 || id > 32767 {
		return fmt.Errorf("company %d di luar rentang", id)
	}
	db, err := sql.Open("pgx", *dsn)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			fmt.Fprintln(os.Stderr, "close:", cerr)
		}
	}()
	res, err := etl.WriteMigrationLog(context.Background(), db, int16(id), rows) //nolint:gosec // range checked above
	if err != nil {
		return err
	}
	fmt.Printf("migration-log company=%d %d..%d baris=%d ditulis=%d dilewati=%d gagal=%d\n",
		id, rep.YYMMFrom, rep.YYMMTo, len(rows), res.Inserted, res.Skipped, res.Failed)
	if res.Failed > 0 {
		return fmt.Errorf("%d cek validasi gagal (tercatat pml_ok=false)", res.Failed)
	}
	return nil
}

package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"math"

	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
)

const pruneSlipPDFUsage = "       sync prune-slip-pdf -dsn <payroll_etl dsn> -company N [-apply]  (hapus salinan PDF slip yang sudah kedaluwarsa lewat fn_purge_slip_pdf; default dry-run: hanya hitung; D-116 (6); T212)"

// pruneSlipPDF removes expired pyr_slip_pdf copies of one company. payroll_etl has no DELETE on the table, so the delete
// goes through the SECURITY DEFINER function (migration 20261218084926), which also writes one audit row (no NIK).
// Without -apply it only counts. Copies that went stale through a different fingerprint (D-118) stay until they expire.
func pruneSlipPDF(args []string) error {
	fs := flag.NewFlagSet("prune-slip-pdf", flag.ExitOnError)
	dsn := cliutil.SecretString(fs, "dsn", "DSN role payroll_etl", "PAYROLL_ETL_DSN")
	company := fs.Int("company", 0, "pyr_company.pco_company_id (wajib)")
	apply := fs.Bool("apply", false, "hapus (default: dry-run, hanya hitung)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" {
		return errors.New("-dsn (atau PAYROLL_ETL_DSN) wajib")
	}
	if *company < 1 || *company > math.MaxInt16 {
		return fmt.Errorf("-company wajib diisi 1..%d (didapat %d)", math.MaxInt16, *company)
	}
	db, err := sql.Open("pgx", *dsn)
	if err != nil {
		return err
	}
	defer closeDB(db)
	n, err := pruneSlipPDFExpired(context.Background(), db, int16(*company), *apply) //nolint:gosec // -company checked to 1..MaxInt16 above
	if err != nil {
		return err
	}
	verb := "akan dihapus (dry-run; tambah -apply)"
	if *apply {
		verb = "dihapus"
	}
	fmt.Printf("salinan PDF slip kedaluwarsa company=%d: %d salinan %s\n", *company, n, verb)
	return nil
}

// pruneSlipPDFExpired counts (apply=false) or deletes (apply=true) the company's copies whose psf_expires_at has passed.
func pruneSlipPDFExpired(ctx context.Context, db *sql.DB, company int16, apply bool) (n int, err error) {
	err = db.QueryRowContext(ctx, `SELECT payroll.fn_purge_slip_pdf($1::smallint, now(), $2::boolean)`, company, apply).Scan(&n)
	return n, err
}

package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"

	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
)

const (
	defaultEmpSyncKeepMonths = 24 // D-112 (1) default; T191
	minEmpSyncKeepMonths     = 1  // fn_purge_emp_sync_run menolak < 30 hari
)

const pruneEmpSyncUsage = "       sync prune-emp-sync -dsn <payroll_etl dsn> [-keep-months 24] [-apply]  (hapus riwayat run hris-emp lebih tua dari N bulan + itemnya lewat fn_purge_emp_sync_run; default dry-run; T191)"

// pruneEmpSync removes old pyr_emp_sync_run rows (items cascade). payroll_etl has no DELETE on the tables, so the
// delete goes through the SECURITY DEFINER function (migration 20261218011154). Without -apply it only counts.
func pruneEmpSync(args []string) error {
	fs := flag.NewFlagSet("prune-emp-sync", flag.ExitOnError)
	dsn := cliutil.SecretString(fs, "dsn", "DSN role payroll_etl", "PAYROLL_ETL_DSN")
	keep := fs.Int("keep-months", defaultEmpSyncKeepMonths, "simpan riwayat run N bulan terakhir (minimal 1)")
	apply := fs.Bool("apply", false, "hapus (default: dry-run, hanya hitung)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" {
		return errors.New("-dsn (atau PAYROLL_ETL_DSN) wajib")
	}
	if *keep < minEmpSyncKeepMonths {
		return fmt.Errorf("-keep-months %d < %d", *keep, minEmpSyncKeepMonths)
	}
	db, err := sql.Open("pgx", *dsn)
	if err != nil {
		return err
	}
	defer closeDB(db)
	runs, items, err := pruneEmpSyncRuns(context.Background(), db, *keep, *apply)
	if err != nil {
		return err
	}
	verb := "akan dihapus (dry-run; tambah -apply)"
	if *apply {
		verb = "dihapus"
	}
	fmt.Printf("riwayat sync hris-emp lebih tua dari %d bulan: %d run %s", *keep, runs, verb)
	if !*apply {
		fmt.Printf(", %d item", items)
	}
	fmt.Println()
	return nil
}

// pruneEmpSyncRuns counts (dry-run) or deletes (apply) runs older than keepMonths. Items are counted only in dry-run
// (they cascade on apply).
func pruneEmpSyncRuns(ctx context.Context, db *sql.DB, keepMonths int, apply bool) (runs, items int64, err error) {
	if apply {
		err = db.QueryRowContext(ctx, `SELECT payroll.fn_purge_emp_sync_run(make_interval(months => $1))`, keepMonths).Scan(&runs)
		return runs, 0, err
	}
	err = db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM payroll.pyr_emp_sync_run WHERE pesr_run_at < now() - make_interval(months => $1)),
		(SELECT count(*) FROM payroll.pyr_emp_sync_item i JOIN payroll.pyr_emp_sync_run r
		   ON r.pesr_id = i.pesi_run_id AND r.pesr_company_id = i.pesi_company_id
		 WHERE r.pesr_run_at < now() - make_interval(months => $1))`, keepMonths).Scan(&runs, &items)
	return runs, items, err
}

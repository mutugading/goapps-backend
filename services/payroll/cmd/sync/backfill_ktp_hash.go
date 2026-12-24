package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"

	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
)

const backfillKTPHashUsage = "       sync backfill-ktp-hash -dsn <payroll_etl dsn> -company N [-batch 500] [-apply]  (isi pe_ktp_hash dari pe_ktp_enc, D-108 (2)(a); default dry-run: hanya hitung; kunci PAYROLL_PII_KEY/PAYROLL_PII_HMAC_KEY; T193)"

// backfillKTPHash fills pe_ktp_hash for rows that predate migration 20261218011155. Without -apply it only counts. Output is
// counts only: no KTP, hash or key is printed.
func backfillKTPHash(args []string) error {
	fs := flag.NewFlagSet("backfill-ktp-hash", flag.ExitOnError)
	dsn := cliutil.SecretString(fs, "dsn", "DSN role payroll_etl", "PAYROLL_ETL_DSN")
	company := fs.Int("company", 0, "pyr_company.pco_company_id (wajib)")
	batch := fs.Int("batch", 500, "baris per transaksi tulis")
	apply := fs.Bool("apply", false, "tulis hash (default: dry-run, hanya hitung)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" {
		return errors.New("-dsn (atau PAYROLL_ETL_DSN) wajib")
	}
	if *company < 1 || *company > math.MaxInt16 {
		return fmt.Errorf("-company wajib diisi 1..%d (didapat %d)", math.MaxInt16, *company)
	}
	if *batch < 1 {
		return fmt.Errorf("-batch %d < 1", *batch)
	}
	encKey, hmacKey := os.Getenv("PAYROLL_PII_KEY"), os.Getenv("PAYROLL_PII_HMAC_KEY")
	if err := config.ValidatePIIKeys(config.EnvFromOS(), encKey, hmacKey); err != nil {
		return err
	}
	db, err := sql.Open("pgx", *dsn)
	if err != nil {
		return errors.New("DSN tidak valid")
	}
	defer closeDB(db)
	rep, err := etl.BackfillKTPHash(context.Background(), db, etl.BackfillKTPOptions{
		CompanyID: int16(*company), //nolint:gosec // -company checked to 1..MaxInt16 above
		Apply:     *apply, BatchSize: *batch, EncKey: encKey, HMACKey: hmacKey,
	})
	printBackfillKTP(rep, *company, *apply)
	return err
}

func printBackfillKTP(rep etl.BackfillKTPReport, company int, apply bool) {
	mode := "DRY-RUN (tambah -apply untuk menulis)"
	if apply {
		mode = "APPLY"
	}
	fmt.Printf("backfill-ktp-hash %s company=%d\n", mode, company)
	fmt.Printf("  karyawan dengan KTP=%d | akan diisi=%d | sudah terisi (sama)=%d | KTP tidak valid=%d\n",
		rep.Total, rep.ToFill, rep.AlreadySet, rep.Invalid)
	fmt.Printf("  tidak terbaca=%d | hash tidak cocok=%d | hash tanpa KTP=%d | diisi=%d | berubah saat tulis (lewati)=%d\n",
		rep.Unreadable, rep.Mismatch, rep.OrphanHash, rep.Filled, rep.Changed)
}

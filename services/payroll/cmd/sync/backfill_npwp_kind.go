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

const backfillNPWPKindUsage = "       sync backfill-npwp-kind -dsn <payroll_etl dsn> -company N [-apply [-skip-bad]]  (isi pe_npwp_kind 15/16 dari pe_npwp_enc, D-134 (1); default dry-run: hanya hitung; kunci PAYROLL_PII_KEY/PAYROLL_PII_HMAC_KEY; -skip-bad: tulis yang valid, lewati tidak terbaca/tidak cocok, exit ≠ 0; T248, T248a)"

// backfillNPWPKind fills pe_npwp_kind for rows that predate migration 20270101044646 (the migration itself fills only
// NPWP hash = KTP hash, it cannot decrypt). Without -apply it only counts. Output is counts only: no NPWP, hash or key.
func backfillNPWPKind(args []string) error {
	fs := flag.NewFlagSet("backfill-npwp-kind", flag.ExitOnError)
	dsn := cliutil.SecretString(fs, "dsn", "DSN role payroll_etl", "PAYROLL_ETL_DSN")
	company := fs.Int("company", 0, "pyr_company.pco_company_id (wajib)")
	apply := fs.Bool("apply", false, "tulis jenis NPWP (default: dry-run, hanya hitung)")
	skipBad := fs.Bool("skip-bad", false, "dengan -apply: tulis baris valid walau ada yang tidak terbaca/tidak cocok (exit tetap ≠ 0)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" {
		return errors.New("-dsn (atau PAYROLL_ETL_DSN) wajib")
	}
	if *company < 1 || *company > math.MaxInt16 {
		return fmt.Errorf("-company wajib diisi 1..%d (didapat %d)", math.MaxInt16, *company)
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
	rep, err := etl.BackfillNPWPKind(context.Background(), db, etl.BackfillNPWPKindOptions{
		CompanyID: int16(*company), //nolint:gosec // -company checked to 1..MaxInt16 above
		Apply:     *apply, SkipBad: *skipBad, EncKey: encKey, HMACKey: hmacKey,
	})
	fmt.Printf("backfill-npwp-kind %s company=%d\n", backfillMode(*apply), *company)
	fmt.Printf("  karyawan ber-hash NPWP=%d | akan diisi 15 digit=%d | 16 digit=%d | sudah terisi=%d | bukan 15/16 digit=%d\n",
		rep.Total, rep.ToFill15, rep.ToFill16, rep.AlreadySet, rep.Unknown)
	fmt.Printf("  tidak terbaca=%d | tidak cocok=%d | diisi=%d | berubah saat tulis (lewati)=%d\n",
		rep.Unreadable, rep.Mismatch, rep.Filled, rep.Changed)
	return err
}

// backfillMode is the mode label of a backfill printout.
func backfillMode(apply bool) string {
	if apply {
		return "APPLY"
	}
	return "DRY-RUN (tambah -apply untuk menulis)"
}

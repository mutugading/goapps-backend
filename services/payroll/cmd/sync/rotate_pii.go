package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
)

// rotatePIIArgs are the parsed `sync rotate-pii` flags. The keys are secrets: never print this struct.
type rotatePIIArgs struct {
	ownerDSN         string
	oldKey, newKey   string
	oldHMAC, newHMAC string
	apply            bool
	actor            string
}

// parseRotatePII reads the flags (keys default from env and are never echoed, see cliutil.SecretString) and checks the
// required ones. Messages name the flag, never a value. Key strength and pairing are checked again by etl.RotatePII.
func parseRotatePII(args []string, out io.Writer) (rotatePIIArgs, error) {
	fs := flag.NewFlagSet("rotate-pii", flag.ContinueOnError)
	fs.SetOutput(out)
	dsn := cliutil.SecretString(fs, "owner-dsn", "DSN pemilik tabel (payroll_migrator); rotasi menyentuh pyr_company dan pyr_idempotency_key", "PAYROLL_OWNER_DSN")
	oldKey := cliutil.SecretString(fs, "old-key", "kunci enkripsi PII lama", "PAYROLL_PII_KEY_OLD")
	newKey := cliutil.SecretString(fs, "new-key", "kunci enkripsi PII baru (>=32 byte di luar development)", "PAYROLL_PII_KEY_NEW")
	oldHMAC := cliutil.SecretString(fs, "old-hmac-key", "kunci HMAC NPWP lama (berpasangan dengan -new-hmac-key; kosong keduanya = hash tidak diubah)", "PAYROLL_PII_HMAC_KEY_OLD")
	newHMAC := cliutil.SecretString(fs, "new-hmac-key", "kunci HMAC NPWP baru", "PAYROLL_PII_HMAC_KEY_NEW")
	apply := fs.Bool("apply", false, "rotasi sungguhan (default: dry-run, semua dijalankan dan diverifikasi lalu rollback)")
	actor := fs.String("actor", "", "pelaku untuk audit PII_KEY_ROTATE (maks 64 karakter; default rotate-pii)")
	if err := fs.Parse(args); err != nil {
		return rotatePIIArgs{}, err
	}
	var missing []string
	for _, r := range []struct {
		name, val string
	}{{"-owner-dsn (PAYROLL_OWNER_DSN)", *dsn}, {"-old-key (PAYROLL_PII_KEY_OLD)", *oldKey}, {"-new-key (PAYROLL_PII_KEY_NEW)", *newKey}} {
		if r.val == "" {
			missing = append(missing, r.name)
		}
	}
	if len(missing) > 0 {
		fs.Usage()
		return rotatePIIArgs{}, fmt.Errorf("flag wajib belum diisi: %v", missing)
	}
	return rotatePIIArgs{ownerDSN: *dsn, oldKey: *oldKey, newKey: *newKey, oldHMAC: *oldHMAC, newHMAC: *newHMAC, apply: *apply, actor: *actor}, nil
}

// rotatePII re-encrypts the PII columns under a new key in one transaction (T094a, D-75). Default is a dry run. Output is
// counts per column only; no key, NIK or value is printed.
func rotatePII(args []string) error {
	a, err := parseRotatePII(args, os.Stderr)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", a.ownerDSN)
	if err != nil {
		return errors.New("DSN tidak valid")
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			fmt.Fprintln(os.Stderr, "close:", cerr)
		}
	}()
	rep, err := etl.RotatePII(context.Background(), db, etl.RotatePIIOptions{
		OldKey: a.oldKey, NewKey: a.newKey, OldHMAC: a.oldHMAC, NewHMAC: a.newHMAC,
		Env: config.EnvFromOS(), Apply: a.apply, Actor: a.actor,
	})
	if err != nil {
		return err
	}
	for _, c := range rep.Columns {
		fmt.Printf("  %-18s dienkripsi ulang=%-6d terbaca kunci baru=%-6d gagal=%d\n", c.Column, c.Total, c.Readable, c.Failed)
	}
	fmt.Printf("  kunci lama masih terbaca=%d (harus 0) | hash NPWP dihitung ulang=%d | hash KTP dihitung ulang=%d (HMAC dirotasi=%t) | idempotency dihapus (global)=%d\n",
		rep.OldKeyReadable, rep.HashRows, rep.KTPHashRows, rep.HMACRotated, rep.IdempotencyDeleted)
	if rep.Applied {
		fmt.Println("rotate-pii: DITERAPKAN. Jalankan verify-pii dengan kunci baru sebelum mengganti secret dan menyalakan service.")
	} else {
		fmt.Println("rotate-pii: DRY-RUN, tidak ada yang diubah (tambahkan -apply untuk merotasi).")
	}
	return nil
}

// verifyPIIArgs are the parsed `sync verify-pii` flags.
type verifyPIIArgs struct {
	dsn, key, hmacKey string
}

// parseVerifyPII reads -owner-dsn (or -dsn), -key and optional -hmac-key.
func parseVerifyPII(args []string, out io.Writer) (verifyPIIArgs, error) {
	fs := flag.NewFlagSet("verify-pii", flag.ContinueOnError)
	fs.SetOutput(out)
	owner := cliutil.SecretString(fs, "owner-dsn", "DSN pemilik tabel (payroll_migrator); non-owner = hasil Partial dan exit != 0", "PAYROLL_OWNER_DSN")
	dsn := cliutil.SecretString(fs, "dsn", "alias -owner-dsn (harus tetap koneksi pemilik tabel)", "PAYROLL_OWNER_DSN")
	key := cliutil.SecretString(fs, "key", "kunci enkripsi PII yang diverifikasi", "PAYROLL_PII_KEY")
	hmacKey := cliutil.SecretString(fs, "hmac-key", "kunci HMAC NPWP yang diverifikasi (opsional; kosong = hash tidak dicek)", "PAYROLL_PII_HMAC_KEY")
	if err := fs.Parse(args); err != nil {
		return verifyPIIArgs{}, err
	}
	d := *owner
	if d == "" {
		d = *dsn
	}
	var missing []string
	if d == "" {
		missing = append(missing, "-owner-dsn (PAYROLL_OWNER_DSN)")
	}
	if *key == "" {
		missing = append(missing, "-key (PAYROLL_PII_KEY)")
	}
	if len(missing) > 0 {
		fs.Usage()
		return verifyPIIArgs{}, fmt.Errorf("flag wajib belum diisi: %v", missing)
	}
	return verifyPIIArgs{dsn: d, key: *key, hmacKey: *hmacKey}, nil
}

// verifyPII is the read-only check after a rotation: every ciphertext must decrypt with the key (and the NPWP hash must
// match when -hmac-key is given). Exit is non-zero on any failed row or a non-owner connection (Partial view).
func verifyPII(args []string) error {
	a, err := parseVerifyPII(args, os.Stderr)
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", a.dsn)
	if err != nil {
		return errors.New("DSN tidak valid")
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			fmt.Fprintln(os.Stderr, "close:", cerr)
		}
	}()
	rep, err := etl.VerifyPII(context.Background(), db, a.key, a.hmacKey)
	if err != nil {
		return err
	}
	for _, c := range rep.Columns {
		if c.Skipped {
			fmt.Printf("  %-18s DILEWATI (koneksi tidak berhak membaca tabelnya)\n", c.Column)
			continue
		}
		fmt.Printf("  %-18s total=%-6d terbaca=%-6d gagal=%d\n", c.Column, c.Total, c.Readable, c.Failed)
	}
	if rep.HashChecked {
		fmt.Printf("  pe_npwp_hash       tidak cocok=%d\n", rep.HashMismatch)
		fmt.Printf("  pe_ktp_hash        tidak cocok=%d\n", rep.KTPHashMismatch)
	}
	if rep.Partial {
		return errors.New("koneksi bukan pemilik tabel: RLS menyembunyikan baris, hasil tidak membuktikan apa pun (pakai -owner-dsn)")
	}
	if !rep.OK() {
		return errors.New("verify-pii GAGAL: ada ciphertext tidak terbaca atau hash NPWP tidak cocok")
	}
	fmt.Println("verify-pii: OK")
	return nil
}

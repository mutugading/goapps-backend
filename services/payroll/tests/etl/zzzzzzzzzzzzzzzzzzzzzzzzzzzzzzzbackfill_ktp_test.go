package etl

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T193: BackfillKTPHash dengan data sintetis di company sendiri (BKF), supaya baris tes lain tidak tersentuh.
const (
	bkEnc  = etagEncKey
	bkHMAC = "test-hmac-key-0123456789abcdef012"
)

func bkCleanup(t *testing.T) {
	t.Helper()
	for _, q := range []string{
		`DELETE FROM payroll.pyr_audit_log WHERE pal_action='ETL_BACKFILL_KTP_HASH'`,
		`DELETE FROM payroll.pyr_employee WHERE pe_company_id IN (SELECT pco_company_id FROM payroll.pyr_company WHERE pco_code='BKF')`,
		`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id IN (SELECT pco_company_id FROM payroll.pyr_company WHERE pco_code='BKF')`,
		`DELETE FROM payroll.pyr_company WHERE pco_code='BKF'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Errorf("cleanup backfill: %s: %v", q, err)
		}
	}
}

// bkSeed membuat company BKF dengan: B1 valid, B2 15 digit, B3 tanpa KTP, B4 valid dan KTP sama dengan B1 (berulang),
// B5 valid sudah berhash, B6 satu digit berulang.
func bkSeed(t *testing.T) int16 {
	t.Helper()
	bkCleanup(t)
	t.Cleanup(func() { bkCleanup(t) })
	var co int16
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('BKF','Backfill KTP') RETURNING pco_company_id`).Scan(&co); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, co); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_ktp_enc, pe_ktp_hash)
VALUES ($1,$2,'SOLO',$2,$2, CASE WHEN $3::text='' THEN NULL ELSE payroll.pgp_sym_encrypt($3::text,$4::text) END, $5)`
	for _, e := range []struct {
		nik, ktp string
		hash     []byte
	}{
		{"BK-1", "3372010101900001", nil},
		{"BK-2", "337201010190002", nil},
		{"BK-3", "", nil},
		{"BK-4", "3372-0101-0190-0001", nil},
		{"BK-5", "3372010101900005", postgres.KTPHash([]byte(bkHMAC), "3372010101900005")},
		{"BK-6", "1111111111111111", nil},
	} {
		if _, err := ownDB.Exec(ins, co, e.nik, e.ktp, bkEnc, e.hash); err != nil {
			t.Fatalf("seed %s: %v", e.nik, err)
		}
	}
	return co
}

func bkOpts(co int16, apply bool) etl.BackfillKTPOptions {
	return etl.BackfillKTPOptions{CompanyID: co, Apply: apply, BatchSize: 2, EncKey: bkEnc, HMACKey: bkHMAC}
}

func bkState(t *testing.T, co int16) string {
	t.Helper()
	return scalar(t, `SELECT md5(coalesce(string_agg(pe_nik||coalesce(encode(pe_ktp_hash,'hex'),'-')||pe_version::text||coalesce(updated_by,'-'), ',' ORDER BY pe_nik),''))
FROM payroll.pyr_employee WHERE pe_company_id=`+itoa16(co))
}

func itoa16(c int16) string { return strconv.Itoa(int(c)) }

func bkHash(t *testing.T, nik string) []byte {
	t.Helper()
	var h []byte
	if err := ownDB.QueryRow(`SELECT pe_ktp_hash FROM payroll.pyr_employee WHERE pe_nik=$1`, nik).Scan(&h); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestBackfillKTP_DryRunWritesNothing(t *testing.T) {
	co := bkSeed(t)
	before := bkState(t, co)
	rep, err := etl.BackfillKTPHash(context.Background(), etlDB, bkOpts(co, false))
	if err != nil {
		t.Fatal(err)
	}
	// total 5 (B3 tanpa KTP tidak dihitung); isi: B1, B4; sudah ada: B5; tidak valid: B2, B6.
	if rep.Total != 5 || rep.ToFill != 2 || rep.AlreadySet != 1 || rep.Invalid != 2 || rep.Filled != 0 || rep.Applied {
		t.Fatalf("dry-run: %+v", rep)
	}
	if bkState(t, co) != before {
		t.Fatal("dry-run mengubah DB")
	}
	if n := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='ETL_BACKFILL_KTP_HASH'`); n != "0" {
		t.Fatalf("dry-run menulis audit: %s", n)
	}
}

func TestBackfillKTP_ApplyAndIdempotent(t *testing.T) {
	co := bkSeed(t)
	ctx := context.Background()
	verBefore := scalar(t, `SELECT string_agg(pe_nik||':'||pe_version, ',' ORDER BY pe_nik) FROM payroll.pyr_employee WHERE pe_company_id=`+itoa16(co))
	rep, err := etl.BackfillKTPHash(ctx, etlDB, bkOpts(co, true))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Filled != 2 || rep.AlreadySet != 1 || rep.Invalid != 2 || rep.Changed != 0 || !rep.Applied {
		t.Fatalf("apply: %+v", rep)
	}
	want := postgres.KTPHash([]byte(bkHMAC), "3372010101900001")
	for _, nik := range []string{"BK-1", "BK-4"} {
		if !bytes.Equal(bkHash(t, nik), want) {
			t.Fatalf("%s: hash salah (BK-1 dan BK-4 satu KTP, hash harus sama)", nik)
		}
	}
	for _, nik := range []string{"BK-2", "BK-3", "BK-6"} {
		if bkHash(t, nik) != nil {
			t.Fatalf("%s: harus tetap NULL", nik)
		}
	}
	if verAfter := scalar(t, `SELECT string_agg(pe_nik||':'||pe_version, ',' ORDER BY pe_nik) FROM payroll.pyr_employee WHERE pe_company_id=`+itoa16(co)); verAfter != verBefore {
		t.Fatalf("pe_version berubah: %s -> %s", verBefore, verAfter)
	}
	// audit: satu baris, hanya hitungan.
	if n := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='ETL_BACKFILL_KTP_HASH' AND pal_company_id=`+itoa16(co)); n != "1" {
		t.Fatalf("audit %s baris, harus 1", n)
	}
	audit := scalar(t, `SELECT pal_after::text FROM payroll.pyr_audit_log WHERE pal_action='ETL_BACKFILL_KTP_HASH'`)
	for _, secret := range []string{bkEnc, bkHMAC, "3372010101900001", "337201010190002"} {
		if strings.Contains(audit, secret) {
			t.Fatal("audit memuat nilai rahasia/KTP")
		}
	}
	// ulang: tidak ada yang diisi lagi, hasil sama.
	state := bkState(t, co)
	rep2, err := etl.BackfillKTPHash(ctx, etlDB, bkOpts(co, true))
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Filled != 0 || rep2.ToFill != 0 || rep2.AlreadySet != 3 || rep2.Invalid != 2 {
		t.Fatalf("ulang: %+v", rep2)
	}
	if bkState(t, co) != state {
		t.Fatal("run kedua mengubah data")
	}
}

func TestBackfillKTP_RefusesWrongKeysWithoutWriting(t *testing.T) {
	co := bkSeed(t)
	before := bkState(t, co)
	// kunci enkripsi salah: ciphertext tidak terbaca.
	o := bkOpts(co, true)
	o.EncKey = "wrong-enc-key-0123456789abcdef0123"
	rep, err := etl.BackfillKTPHash(context.Background(), etlDB, o)
	if err == nil || rep.Unreadable != 5 || rep.Applied {
		t.Fatalf("kunci enkripsi salah: err=%v rep=%+v", err, rep)
	}
	assertNoSecret(t, "error kunci salah", err.Error())
	// HMAC salah: hash BK-5 yang ada tidak cocok, tidak boleh menimpa apa pun.
	o = bkOpts(co, true)
	o.HMACKey = "wrong-hmac-key-0123456789abcdef012"
	rep, err = etl.BackfillKTPHash(context.Background(), etlDB, o)
	if err == nil || rep.Mismatch != 1 || rep.Applied {
		t.Fatalf("HMAC salah: err=%v rep=%+v", err, rep)
	}
	if bkState(t, co) != before {
		t.Fatal("penolakan tetap menulis")
	}
}

func TestBackfillKTP_SkipsRowChangedDuringRun(t *testing.T) {
	co := bkSeed(t)
	// Perubahan di antara scan dan tulis tidak bisa disimulasikan tanpa hook; uji bahwa hash yang sudah diisi
	// pihak lain sebelum run tidak dihitung ulang.
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_ktp_hash=$1 WHERE pe_nik='BK-1'`, postgres.KTPHash([]byte(bkHMAC), "3372010101900001")); err != nil {
		t.Fatal(err)
	}
	rep, err := etl.BackfillKTPHash(context.Background(), etlDB, bkOpts(co, true))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Filled != 1 || rep.AlreadySet != 2 {
		t.Fatalf("%+v", rep)
	}
}

func TestBackfillKTP_OrphanHashReported(t *testing.T) {
	co := bkSeed(t)
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_ktp_hash='\x01'::bytea WHERE pe_nik='BK-3'`); err != nil {
		t.Fatal(err)
	}
	rep, err := etl.BackfillKTPHash(context.Background(), etlDB, bkOpts(co, false))
	if err != nil || rep.OrphanHash != 1 {
		t.Fatalf("err=%v rep=%+v", err, rep)
	}
}

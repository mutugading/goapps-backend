package etl

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T094: tes RotatePII/VerifyPII dengan data sintetis (kunci hanya konstanta di sini). Baris karyawan lain di DB uji
// (hasil tes ETL sebelumnya) ikut dirotasi dengan kunci yang sama, jadi tiap tes yang meng-Apply memutar balik di cleanup.
const (
	rotOldHMAC = "test-hmac-key-0123456789abcdef012" // sama dengan HMACKey etagOpts(): baris ETL ikut cocok
	rotNewEnc  = "rotated-enc-key-0123456789abcdef01"
	rotNewHMAC = "rotated-hmac-key-0123456789abcdef0"
	rotNPWP1   = "01.234.567.8-901.000"
	rotNPWP2   = "012345678901000" // NPWP yang sama dengan rotNPWP1 tanpa tanda baca
	rotNPWP3   = "99.888.777.6-555.000"
	rotCoNPWP  = "11.111.111.1-111.000"
)

func rotOpts() etl.RotatePIIOptions {
	return etl.RotatePIIOptions{OldKey: etagEncKey, NewKey: rotNewEnc, OldHMAC: rotOldHMAC, NewHMAC: rotNewHMAC, Apply: true, Actor: "rot-test"}
}

func dropRotate(t *testing.T) {
	t.Helper()
	for _, q := range []string{
		`DELETE FROM payroll.pyr_audit_log WHERE pal_action='PII_KEY_ROTATE'`,
		`DELETE FROM payroll.pyr_idempotency_key WHERE pik_user_id='rot-test'`,
		`DELETE FROM payroll.pyr_employee WHERE pe_nik LIKE 'ROT-%'`,
		`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id IN (SELECT pco_company_id FROM payroll.pyr_company WHERE pco_code='ROT')`,
		`DELETE FROM payroll.pyr_company WHERE pco_code='ROT'`,
		`UPDATE payroll.pyr_company SET pco_npwp_enc=NULL WHERE pco_code='MGT'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Errorf("cleanup rotate-pii: %s: %v", q, err)
		}
	}
}

// seedRotate: 2 company, 2 divisi; NPWP/KTP/rekening sintetis; company 1 punya NPWP; 1 baris idempotency.
func seedRotate(t *testing.T) {
	t.Helper()
	dropRotate(t)
	t.Cleanup(func() { dropRotate(t) })
	h := func(npwp string) []byte { return postgres.NPWPHash([]byte(rotOldHMAC), npwp) }
	kh := func(ktp string) []byte { return postgres.KTPHash([]byte(rotOldHMAC), ktp) }
	execAll(t,
		`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('ROT','Rot Co')`,
		`INSERT INTO payroll.pyr_division_ref SELECT pco_company_id,'SOLO','Solo' FROM payroll.pyr_company WHERE pco_code='ROT'`,
		`INSERT INTO payroll.pyr_division_ref SELECT pco_company_id,'JAKARTA','Jakarta' FROM payroll.pyr_company WHERE pco_code='ROT'`,
	)
	co2 := scalar(t, `SELECT pco_company_id::text FROM payroll.pyr_company WHERE pco_code='ROT'`)
	ins := `INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_enc, pe_ktp_enc, pe_bank_acnt_enc, pe_npwp_hash, pe_ktp_hash)
VALUES ($1::smallint,$2,$3,$4,$2, CASE WHEN $5::text='' THEN NULL ELSE payroll.pgp_sym_encrypt($5::text,$8::text) END,
 CASE WHEN $6::text='' THEN NULL ELSE payroll.pgp_sym_encrypt($6::text,$8::text) END,
 CASE WHEN $7::text='' THEN NULL ELSE payroll.pgp_sym_encrypt($7::text,$8::text) END, $9, $10)`
	for _, e := range []struct {
		co              string
		nik, div, name  string
		npwp, ktp, bank string
		hash, ktpHash   []byte
	}{
		{"1", "ROT-1", "SOLO", "Rot Satu", rotNPWP1, "3372010101900001", "111222333", h(rotNPWP1), kh("3372010101900001")},
		{"1", "ROT-2", "JAKARTA", "Rot Dua", rotNPWP2, "", "", h(rotNPWP2), nil},
		{co2, "ROT-3", "SOLO", "Rot Tiga", rotNPWP3, "3372010101900003", "444555666", h(rotNPWP3), kh("3372010101900003")},
		{co2, "ROT-4", "JAKARTA", "Rot Empat", "", "", "", nil, nil},
		// KTP valid tetapi pe_ktp_hash belum diisi (belum di-backfill, T193): rotasi harus mengisinya.
		{co2, "ROT-5", "SOLO", "Rot Lima", "", "3372010101900005", "", nil, nil},
		// KTP tidak valid (15 digit): tidak pernah punya hash.
		{co2, "ROT-6", "SOLO", "Rot Enam", "", "337201010190006", "", nil, nil},
	} {
		if _, err := ownDB.Exec(ins, e.co, e.nik, e.div, e.name, e.npwp, e.ktp, e.bank, etagEncKey, e.hash, e.ktpHash); err != nil {
			t.Fatalf("seed %s: %v", e.nik, err)
		}
	}
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_company SET pco_npwp_enc = payroll.pgp_sym_encrypt($1::text,$2::text) WHERE pco_code='MGT'`, rotCoNPWP, etagEncKey); err != nil {
		t.Fatal(err)
	}
	execAll(t, `INSERT INTO payroll.pyr_idempotency_key (pik_user_id, pik_method, pik_key, pik_request_hash, pik_scope_hash, pik_status, pik_response)
VALUES ('rot-test','/m','k1',repeat('a',64),repeat('b',64),'DONE', payroll.pgp_sym_encrypt_bytea('\x7265'::bytea, '`+etagEncKey+`'))`)
}

// applyRotate menjalankan rotasi (Apply) dan mendaftarkan putar balik ke kunci awal supaya tes lain tidak terpengaruh.
func applyRotate(t *testing.T, o etl.RotatePIIOptions) etl.RotatePIIReport {
	t.Helper()
	rep, err := etl.RotatePII(context.Background(), ownDB, o)
	if err != nil {
		t.Fatalf("RotatePII: %v", err)
	}
	t.Cleanup(func() {
		back := etl.RotatePIIOptions{OldKey: o.NewKey, NewKey: o.OldKey, OldHMAC: o.NewHMAC, NewHMAC: o.OldHMAC, Apply: true, Actor: "rot-test"}
		if _, err := etl.RotatePII(context.Background(), ownDB, back); err != nil {
			t.Errorf("putar balik rotasi: %v", err)
		}
	})
	return rep
}

// rotSnap = md5 atas semua ciphertext, hash, version PII dan jumlah baris idempotency/audit.
func rotSnap(t *testing.T) string {
	t.Helper()
	return scalar(t, `SELECT md5(
 coalesce((SELECT string_agg(pe_id::text||coalesce(encode(pe_npwp_enc,'hex'),'-')||coalesce(encode(pe_ktp_enc,'hex'),'-')||coalesce(encode(pe_bank_acnt_enc,'hex'),'-')||
   coalesce(encode(pe_npwp_hash,'hex'),'-')||coalesce(encode(pe_ktp_hash,'hex'),'-')||pe_version::text, ',' ORDER BY pe_id) FROM payroll.pyr_employee),'') ||
 coalesce((SELECT string_agg(pco_company_id::text||coalesce(encode(pco_npwp_enc,'hex'),'-'), ',' ORDER BY pco_company_id) FROM payroll.pyr_company),'') ||
 (SELECT count(*) FROM payroll.pyr_idempotency_key)::text || (SELECT count(*) FROM payroll.pyr_audit_log)::text)`)
}

func plain(t *testing.T, nik, col, key string) string {
	t.Helper()
	var s sql.NullString
	//nolint:gosec // col is a constant from the test
	if err := ownDB.QueryRow(`SELECT payroll.pgp_sym_decrypt(`+col+`, $1::text) FROM payroll.pyr_employee WHERE pe_nik=$2`, key, nik).Scan(&s); err != nil {
		t.Fatalf("dekripsi %s.%s: %v", nik, col, err)
	}
	return s.String
}

func assertNoSecret(t *testing.T, what, s string) {
	t.Helper()
	for _, secret := range []string{etagEncKey, rotNewEnc, rotOldHMAC, rotNewHMAC, "wrong-old-key-0123456789abcdef0123"} {
		if strings.Contains(s, secret) {
			t.Errorf("%s memuat nilai kunci", what)
		}
	}
}

func TestRotatePII_ApplyRoundTrip(t *testing.T) {
	seedRotate(t)
	versions := scalar(t, `SELECT string_agg(pe_id::text||':'||pe_version::text, ',' ORDER BY pe_id) FROM payroll.pyr_employee`)
	rep := applyRotate(t, rotOpts())
	if !rep.Applied || rep.OldKeyReadable != 0 || rep.IdempotencyDeleted < 1 || !rep.HMACRotated || rep.HashRows < 3 {
		t.Errorf("laporan tidak sesuai: %+v", rep)
	}
	for _, c := range rep.Columns {
		if c.Failed != 0 || c.Readable != c.Total {
			t.Errorf("kolom %s: %+v", c.Column, c)
		}
	}
	for nik, want := range map[string][3]string{
		"ROT-1": {rotNPWP1, "3372010101900001", "111222333"},
		"ROT-2": {rotNPWP2, "", ""},
		"ROT-3": {rotNPWP3, "3372010101900003", "444555666"},
	} {
		for i, col := range []string{"pe_npwp_enc", "pe_ktp_enc", "pe_bank_acnt_enc"} {
			if got := plain(t, nik, col, rotNewEnc); got != want[i] {
				t.Errorf("%s.%s plaintext berubah setelah rotasi", nik, col)
			}
		}
	}
	if got := scalar(t, `SELECT payroll.pgp_sym_decrypt(pco_npwp_enc, '`+rotNewEnc+`') FROM payroll.pyr_company WHERE pco_code='MGT'`); got != rotCoNPWP {
		t.Error("NPWP company tidak terbaca dengan kunci baru")
	}
	if _, err := ownDB.Exec(`SELECT payroll.pgp_sym_decrypt(pe_npwp_enc, $1::text) FROM payroll.pyr_employee WHERE pe_nik='ROT-1'`, etagEncKey); err == nil {
		t.Error("kunci lama masih bisa membaca")
	}
	vr, err := etl.VerifyPII(context.Background(), ownDB, etagEncKey, "")
	if err != nil || vr.OK() {
		t.Errorf("VerifyPII kunci lama harus gagal: ok=%v err=%v", vr.OK(), err)
	}
	if vr, err = etl.VerifyPII(context.Background(), ownDB, rotNewEnc, rotNewHMAC); err != nil || !vr.OK() || !vr.HashChecked {
		t.Errorf("VerifyPII kunci baru harus lolos: %+v err=%v", vr, err)
	}
	if got := scalar(t, `SELECT string_agg(pe_id::text||':'||pe_version::text, ',' ORDER BY pe_id) FROM payroll.pyr_employee`); got != versions {
		t.Errorf("pe_version berubah: %s -> %s", versions, got)
	}
	if n := scalar(t, `SELECT count(*) FROM payroll.pyr_idempotency_key`); n != "0" {
		t.Errorf("idempotency tersisa: %s", n)
	}
	// 2 company ber-ciphertext (MGT dan ROT) => 2 baris audit, tanpa NIK/kunci/NPWP.
	if n := scalar(t, `SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action='PII_KEY_ROTATE' AND pal_actor='rot-test'`); n != "2" {
		t.Errorf("baris audit = %s, want 2", n)
	}
	aud := scalar(t, `SELECT string_agg(pal_after::text||pal_entity||pal_entity_key||coalesce(pal_before::text,''), '|') FROM payroll.pyr_audit_log WHERE pal_action='PII_KEY_ROTATE'`)
	assertNoSecret(t, "audit", aud)
	for _, bad := range []string{"ROT-", "9999", "3372", "123456789"} {
		if strings.Contains(aud, bad) {
			t.Errorf("audit memuat %q", bad)
		}
	}
	for _, want := range []string{`"hmac_rotated": true`, `"pe_npwp_enc"`, `"idempotency_deleted_total"`} {
		if !strings.Contains(aud, want) {
			t.Errorf("audit tanpa %s: %s", want, aud)
		}
	}
}

func TestRotatePII_DryRunChangesNothing(t *testing.T) {
	seedRotate(t)
	before := rotSnap(t)
	o := rotOpts()
	o.Apply = false
	rep, err := etl.RotatePII(context.Background(), ownDB, o)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Applied || rep.OldKeyReadable != 0 || len(rep.Columns) == 0 || rep.IdempotencyDeleted < 1 {
		t.Errorf("laporan dry-run: %+v", rep)
	}
	if after := rotSnap(t); after != before {
		t.Error("dry-run mengubah ciphertext/hash/version/idempotency/audit")
	}
	if got := plain(t, "ROT-1", "pe_npwp_enc", etagEncKey); got != rotNPWP1 {
		t.Error("kunci lama harus tetap berlaku setelah dry-run")
	}
}

func TestRotatePII_WrongOldKey(t *testing.T) {
	seedRotate(t)
	before := rotSnap(t)
	o := rotOpts()
	o.OldKey = "wrong-old-key-0123456789abcdef0123"
	_, err := etl.RotatePII(context.Background(), ownDB, o)
	if err == nil {
		t.Fatal("kunci lama salah harus gagal")
	}
	assertNoSecret(t, "pesan error", err.Error())
	if rotSnap(t) != before {
		t.Error("data berubah walau rotasi gagal (tidak rollback)")
	}
}

func TestRotatePII_HMAC(t *testing.T) {
	seedRotate(t)
	applyRotate(t, rotOpts())
	for nik, npwp := range map[string]string{"ROT-1": rotNPWP1, "ROT-2": rotNPWP2, "ROT-3": rotNPWP3} {
		var got []byte
		if err := ownDB.QueryRow(`SELECT pe_npwp_hash FROM payroll.pyr_employee WHERE pe_nik=$1`, nik).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, postgres.NPWPHash([]byte(rotNewHMAC), npwp)) {
			t.Errorf("%s: pe_npwp_hash bukan HMAC kunci baru", nik)
		}
	}
	// D-134 (1): rotasi mengisi pe_npwp_kind dari plaintext bersama hash baru.
	if got := scalar(t, `SELECT count(*) FROM payroll.pyr_employee WHERE pe_nik IN ('ROT-1','ROT-2','ROT-3') AND pe_npwp_kind IN (15,16)`); got != "3" {
		t.Errorf("pe_npwp_kind terisi %s dari 3", got)
	}
	if got := scalar(t, `SELECT count(*) FROM payroll.pyr_employee WHERE pe_nik='ROT-4' AND pe_npwp_hash IS NULL`); got != "1" {
		t.Error("karyawan tanpa NPWP harus tetap tanpa hash")
	}
	// D-108 (2)(a): pe_ktp_hash ikut dihitung ulang (termasuk yang belum terisi); KTP tidak valid/kosong tetap NULL.
	for nik, ktp := range map[string]string{"ROT-1": "3372010101900001", "ROT-3": "3372010101900003", "ROT-5": "3372010101900005"} {
		var got []byte
		if err := ownDB.QueryRow(`SELECT pe_ktp_hash FROM payroll.pyr_employee WHERE pe_nik=$1`, nik).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, postgres.KTPHash([]byte(rotNewHMAC), ktp)) {
			t.Errorf("%s: pe_ktp_hash bukan HMAC kunci baru", nik)
		}
	}
	if n := scalar(t, `SELECT count(*) FROM payroll.pyr_employee WHERE pe_nik IN ('ROT-2','ROT-4','ROT-6') AND pe_ktp_hash IS NULL`); n != "3" {
		t.Errorf("KTP kosong/tidak valid harus tetap tanpa hash: %s", n)
	}
	vr, err := etl.VerifyPII(context.Background(), ownDB, rotNewEnc, rotNewHMAC)
	if err != nil || !vr.OK() || vr.KTPHashMismatch != 0 {
		t.Errorf("VerifyPII hash KTP: %+v err=%v", vr, err)
	}
	// perbandingan seperti fn_ytd_out_of_scope (000035): NPWP sama (beda format) lintas NIK dalam satu company tetap cocok.
	if n := scalar(t, `SELECT count(*) FROM payroll.pyr_employee a JOIN payroll.pyr_employee b
	  ON b.pe_company_id = a.pe_company_id AND b.pe_npwp_hash = a.pe_npwp_hash AND b.pe_id <> a.pe_id WHERE a.pe_nik='ROT-1' AND b.pe_nik='ROT-2'`); n != "1" {
		t.Errorf("NPWP sama lintas NIK tidak lagi cocok: %s", n)
	}
	// bukan kunci lama
	if n := scalar(t, `SELECT count(*) FROM payroll.pyr_employee WHERE pe_nik='ROT-1' AND pe_npwp_hash = '\x`+hexOf(postgres.NPWPHash([]byte(rotOldHMAC), rotNPWP1))+`'::bytea`); n != "0" {
		t.Error("hash lama masih tersimpan")
	}
}

func hexOf(b []byte) string {
	const d = "0123456789abcdef"
	out := make([]byte, 0, len(b)*2)
	for _, c := range b {
		out = append(out, d[c>>4], d[c&15])
	}
	return string(out)
}

func TestRotatePII_HMACMismatchAborts(t *testing.T) {
	seedRotate(t)
	before := rotSnap(t)
	o := rotOpts()
	o.OldHMAC = "other-hmac-key-0123456789abcdef01"
	_, err := etl.RotatePII(context.Background(), ownDB, o)
	if err == nil {
		t.Fatal("HMAC lama yang tidak cocok harus membatalkan rotasi")
	}
	assertNoSecret(t, "pesan error", err.Error())
	if rotSnap(t) != before {
		t.Error("data berubah walau rotasi dibatalkan")
	}
}

func TestRotatePII_KeyValidation(t *testing.T) {
	seedRotate(t)
	before := rotSnap(t)
	cases := map[string]func(o *etl.RotatePIIOptions){
		"kunci sama":           func(o *etl.RotatePIIOptions) { o.NewKey = o.OldKey },
		"kunci lama kosong":    func(o *etl.RotatePIIOptions) { o.OldKey = "" },
		"kunci baru kosong":    func(o *etl.RotatePIIOptions) { o.NewKey = "" },
		"HMAC setengah lama":   func(o *etl.RotatePIIOptions) { o.NewHMAC = "" },
		"HMAC setengah baru":   func(o *etl.RotatePIIOptions) { o.OldHMAC = "" },
		"kunci pendek di prod": func(o *etl.RotatePIIOptions) { o.Env = "production"; o.NewKey = "short" },
		"Env kosong = ketat":   func(o *etl.RotatePIIOptions) { o.Env = ""; o.NewKey = "short" },
		"HMAC baru pendek":     func(o *etl.RotatePIIOptions) { o.NewHMAC = "short" },
		"Actor 65 karakter":    func(o *etl.RotatePIIOptions) { o.Actor = strings.Repeat("a", 65) },
	}
	for name, mut := range cases {
		o := rotOpts()
		mut(&o)
		if _, err := etl.RotatePII(context.Background(), ownDB, o); err == nil {
			t.Errorf("%s: harus ditolak", name)
		} else {
			assertNoSecret(t, name+": error", err.Error())
		}
	}
	if rotSnap(t) != before {
		t.Error("validasi gagal tidak boleh mengubah data")
	}
	// development melonggarkan kekuatan kunci baru (hanya bila diminta eksplisit); kunci lama pendek tidak dipersoalkan.
	dev := rotOpts()
	dev.Env, dev.Apply = "development", false
	dev.NewKey = "short-dev-key"
	if _, err := etl.RotatePII(context.Background(), ownDB, dev); err != nil {
		t.Errorf("development dengan kunci baru pendek (dry-run) harus lolos validasi: %v", err)
	}
	// tanpa HMAC sama sekali sah: hash tidak disentuh.
	o := rotOpts()
	o.OldHMAC, o.NewHMAC = "", ""
	hashBefore := scalar(t, `SELECT md5(string_agg(coalesce(encode(pe_npwp_hash,'hex'),'-'), ',' ORDER BY pe_id)) FROM payroll.pyr_employee`)
	rep := applyRotate(t, o)
	if rep.HMACRotated {
		t.Error("HMACRotated harus false tanpa kunci HMAC")
	}
	if hashAfter := scalar(t, `SELECT md5(string_agg(coalesce(encode(pe_npwp_hash,'hex'),'-'), ',' ORDER BY pe_id)) FROM payroll.pyr_employee`); hashAfter != hashBefore {
		t.Error("pe_npwp_hash berubah padahal HMAC tidak dirotasi")
	}
}

// Sesudah rotasi, `sync employees` dengan kunci baru jalan dan ETag (pe_version) tidak naik.
func TestRotatePII_EmployeeETLAfterRotate(t *testing.T) {
	ctx := context.Background()
	src := etl.PSVDir{Dir: "testdata"}
	if _, err := etl.Run(ctx, etlDB, src, etl.Options{CompanyID: 1, ValidFrom: 202001}); err != nil {
		t.Fatal(err)
	}
	if _, err := etl.RunEmployees(ctx, etlDB, src, etagOpts()); err != nil {
		t.Fatal(err)
	}
	seedRotate(t)
	before := empVersions(t)
	applyRotate(t, rotOpts())
	o := etagOpts()
	o.EncKey, o.HMACKey = rotNewEnc, rotNewHMAC
	if _, err := etl.RunEmployees(ctx, etlDB, src, o); err != nil {
		t.Fatalf("ETL dengan kunci baru gagal: %v", err)
	}
	wantVersions(t, "ETL sesudah rotasi", before, empVersions(t))
	// kunci lama sekarang ditolak (tanpa fallback, D-75 (1)). HMAC baru dipakai supaya perbandingan ETag sampai ke dekripsi:
	// row IS DISTINCT FROM di upsertEmployeeSQL menjadi rantai OR yang berhenti di kolom pertama yang berbeda (hash).
	wrong := etagOpts()
	wrong.HMACKey = rotNewHMAC
	if _, err := etl.RunEmployees(ctx, etlDB, src, wrong); err == nil {
		t.Error("ETL dengan kunci lama harus gagal sesudah rotasi")
	}
}

// Hash/NPWP tidak konsisten (hash tanpa ciphertext, ciphertext tanpa hash) membatalkan rotasi HMAC; error memuat pe_id saja.
func TestRotatePII_HMACInconsistentRowsAbort(t *testing.T) {
	for name, set := range map[string]string{
		"hash tanpa ciphertext": `pe_npwp_enc = NULL`,
		"ciphertext tanpa hash": `pe_npwp_hash = NULL`,
	} {
		t.Run(name, func(t *testing.T) {
			seedRotate(t)
			if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET ` + set + ` WHERE pe_nik='ROT-1'`); err != nil {
				t.Fatal(err)
			}
			id := scalar(t, `SELECT pe_id::text FROM payroll.pyr_employee WHERE pe_nik='ROT-1'`)
			before := rotSnap(t)
			_, err := etl.RotatePII(context.Background(), ownDB, rotOpts())
			if err == nil {
				t.Fatal("baris hash/NPWP tidak konsisten harus membatalkan rotasi HMAC")
			}
			assertNoSecret(t, "pesan error", err.Error())
			for _, bad := range []string{"ROT-1", rotNPWP1, rotNPWP2} {
				if strings.Contains(err.Error(), bad) {
					t.Errorf("error memuat identitas/PII %q", bad)
				}
			}
			if !strings.Contains(err.Error(), "pe_id "+id) {
				t.Errorf("error tanpa pe_id %s: %v", id, err)
			}
			if rotSnap(t) != before {
				t.Error("data berubah walau rotasi dibatalkan")
			}
		})
	}
}

// Actor kepanjangan ditolak sebelum menyentuh DB.
func TestRotatePII_ActorTooLongLeavesDataIntact(t *testing.T) {
	seedRotate(t)
	before := rotSnap(t)
	o := rotOpts()
	o.Actor = strings.Repeat("a", 65)
	if _, err := etl.RotatePII(context.Background(), ownDB, o); err == nil {
		t.Fatal("actor 65 karakter harus ditolak")
	}
	if rotSnap(t) != before || plain(t, "ROT-1", "pe_npwp_enc", etagEncKey) != rotNPWP1 {
		t.Error("data berubah")
	}
}

// VerifyPII lewat role non-owner (RLS menyembunyikan baris) tidak boleh dilaporkan OK; owner boleh.
func TestVerifyPII_NonOwnerIsPartial(t *testing.T) {
	seedRotate(t)
	rep, err := etl.VerifyPII(context.Background(), etlDB, etagEncKey, "")
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Partial || rep.OK() {
		t.Errorf("koneksi non-owner harus Partial dan bukan OK: %+v", rep)
	}
	if rep, err = etl.VerifyPII(context.Background(), ownDB, etagEncKey, rotOldHMAC); err != nil || rep.Partial || !rep.OK() {
		t.Errorf("owner harus lengkap dan OK: %+v err=%v", rep, err)
	}
}

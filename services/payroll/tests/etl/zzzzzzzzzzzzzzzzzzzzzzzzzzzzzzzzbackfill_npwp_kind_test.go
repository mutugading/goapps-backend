package etl

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T248 (D-134 (1)): BackfillNPWPKind fills pe_npwp_kind 15/16 from pe_npwp_enc, synthetic data in its own company NKF.
func nkCleanup(t *testing.T) {
	t.Helper()
	for _, q := range []string{
		`DELETE FROM payroll.pyr_audit_log WHERE pal_action='ETL_BACKFILL_NPWP_KIND'`,
		`DELETE FROM payroll.pyr_employee WHERE pe_company_id IN (SELECT pco_company_id FROM payroll.pyr_company WHERE pco_code='NKF')`,
		`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id IN (SELECT pco_company_id FROM payroll.pyr_company WHERE pco_code='NKF')`,
		`DELETE FROM payroll.pyr_company WHERE pco_code='NKF'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Errorf("cleanup npwp kind: %s: %v", q, err)
		}
	}
}

func TestBackfillNPWPKind(t *testing.T) {
	ctx := context.Background()
	nkCleanup(t)
	t.Cleanup(func() { nkCleanup(t) })
	var co int16
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('NKF','Backfill NPWP kind') RETURNING pco_company_id`).Scan(&co); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, co); err != nil {
		t.Fatal(err)
	}
	ins := `INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_enc, pe_npwp_hash, pe_npwp_kind)
VALUES ($1,$2,'SOLO',$2,$2, CASE WHEN $3::text='' THEN NULL ELSE payroll.pgp_sym_encrypt($3::text,$4::text) END, $5, $6)`
	hash := func(s string) []byte { return postgres.NPWPHash([]byte(bkHMAC), s) }
	for _, e := range []struct {
		nik, npwp string
		kind      any
	}{
		{"NK-15", "01.234.567.8-901.000", nil},
		{"NK-16", "3372010101900001", nil},
		{"NK-SET", "3372010101900002", int16(16)},
		{"NK-14", "12345678901234", nil},
	} {
		if _, err := ownDB.Exec(ins, co, e.nik, e.npwp, bkEnc, hash(e.npwp), e.kind); err != nil {
			t.Fatalf("seed %s: %v", e.nik, err)
		}
	}
	o := etl.BackfillNPWPKindOptions{CompanyID: co, EncKey: bkEnc, HMACKey: bkHMAC}
	rep, err := etl.BackfillNPWPKind(ctx, etlDB, o)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total != 4 || rep.ToFill15 != 1 || rep.ToFill16 != 1 || rep.AlreadySet != 1 || rep.Unknown != 1 || rep.Filled != 0 {
		t.Fatalf("dry run: %+v", rep)
	}
	if n := scalar(t, `SELECT count(*)::text FROM payroll.pyr_employee WHERE pe_company_id=`+itoa16(co)+` AND pe_npwp_kind IS NOT NULL`); n != "1" {
		t.Fatalf("dry run wrote: %s kinds", n)
	}

	// a wrong HMAC key is refused before any write.
	bad := o
	bad.Apply, bad.HMACKey = true, "another-hmac-key-0123456789abcdef"
	if rep, err = etl.BackfillNPWPKind(ctx, etlDB, bad); err == nil || rep.Mismatch != 4 || rep.Applied {
		t.Fatalf("wrong key: %+v, %v", rep, err)
	}

	o.Apply = true
	if rep, err = etl.BackfillNPWPKind(ctx, etlDB, o); err != nil || rep.Filled != 2 || !rep.Applied {
		t.Fatalf("apply: %+v, %v", rep, err)
	}
	got := scalar(t, `SELECT string_agg(pe_nik||'='||coalesce(pe_npwp_kind::text,'-'), ',' ORDER BY pe_nik) FROM payroll.pyr_employee WHERE pe_company_id=`+itoa16(co))
	if got != "NK-14=-,NK-15=15,NK-16=16,NK-SET=16" {
		t.Errorf("kinds: %s", got)
	}
	if rep, err = etl.BackfillNPWPKind(ctx, etlDB, o); err != nil || rep.Filled != 0 || rep.AlreadySet != 3 {
		t.Errorf("re-run: %+v, %v", rep, err)
	}
	if n := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='ETL_BACKFILL_NPWP_KIND'`); n != "2" {
		t.Errorf("audit rows: %s", n)
	}
}

// T248a (c)(d): before the backfill an old 15-digit NPWP (kind NULL) next to a new NPWP16 = KTP counts as two 16-digit NPWPs,
// so fn_ytd_subject splits the subject (c_kind_null names it); an unreadable ciphertext refuses -apply, -skip-bad writes the
// valid row, reports the skipped one and still returns an error (exit ≠ 0); after it the subject merges again.
func TestBackfillNPWPKind_SkipBadAndYTDSplit(t *testing.T) {
	ctx := context.Background()
	nkCleanup(t)
	t.Cleanup(func() { nkCleanup(t) })
	var co int16
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('NKF','Backfill NPWP kind') RETURNING pco_company_id`).Scan(&co); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, co); err != nil {
		t.Fatal(err)
	}
	const ktp, npwp15 = "3372010101900011", "01.234.567.8-901.000"
	hash := func(s string) []byte { return postgres.NPWPHash([]byte(bkHMAC), s) }
	ins := `INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_npwp_enc, pe_npwp_hash,
  pe_npwp_kind, pe_ktp_hash, pe_prev_employee_id)
VALUES ($1,$2,'SOLO',$2,$2, CASE WHEN $3::text='' THEN NULL ELSE payroll.pgp_sym_encrypt($3::text,$4::text) END, $5, $6, $7,
  (SELECT pe_id FROM payroll.pyr_employee WHERE pe_company_id=$1 AND pe_nik=$8))`
	for _, e := range []struct {
		nik, enc string
		hash     []byte
		kind     any
		ktp      []byte
		prev     string
	}{
		{"NK-OLD", npwp15, hash(npwp15), nil, hash(ktp), ""},       // old NPWP15, kind unknown
		{"NK-NEW", ktp, hash(ktp), int16(16), hash(ktp), "NK-OLD"}, // NPWP16 = KTP
		{"NK-BAD", "", hash("3372010101900012"), nil, nil, ""},     // hash without ciphertext: Unreadable
	} {
		if _, err := ownDB.Exec(ins, co, e.nik, e.enc, bkEnc, e.hash, e.kind, e.ktp, e.prev); err != nil {
			t.Fatalf("seed %s: %v", e.nik, err)
		}
	}
	// c_members / c_npwp16 / c_kind_null of the NK-NEW root, read as payroll_app would (scope set, owner bypasses RLS only)
	subject := func() string {
		t.Helper()
		tx, err := ownDB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }() //nolint:errcheck // read-only
		if _, err = tx.Exec(`SELECT set_config('app.scopes', $1, true)`, itoa16(co)+":SOLO"); err != nil {
			t.Fatal(err)
		}
		var got string
		if err = tx.QueryRow(`SELECT count(*)||'/'||max(c_members)||'/'||max(c_npwp16)||'/'||max(c_kind_null)
		  FROM payroll.fn_ytd_subject($1::smallint, ARRAY(SELECT pe_id FROM payroll.pyr_employee WHERE pe_company_id=$1 AND pe_nik='NK-NEW'), 20, true)`,
			co).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := subject(); got != "1/2/2/1" { // split: only itself; 2 members, 2 "16-digit" NPWPs, 1 of unknown kind
		t.Fatalf("before backfill: %s", got)
	}
	o := etl.BackfillNPWPKindOptions{CompanyID: co, Apply: true, EncKey: bkEnc, HMACKey: bkHMAC}
	rep, err := etl.BackfillNPWPKind(ctx, etlDB, o)
	if err == nil || rep.Unreadable != 1 || rep.Applied || rep.Filled != 0 {
		t.Fatalf("apply with an unreadable row: %+v, %v", rep, err)
	}
	o.SkipBad = true
	rep, err = etl.BackfillNPWPKind(ctx, etlDB, o)
	if !errors.Is(err, etl.ErrBackfillNPWPKindPartial) || !rep.Applied || rep.Filled != 1 || rep.ToFill15 != 1 || rep.Unreadable != 1 ||
		rep.AlreadySet != 1 || strings.Contains(err.Error(), npwp15) {
		t.Fatalf("skip-bad: %+v, %v", rep, err)
	}
	got := scalar(t, `SELECT string_agg(pe_nik||'='||coalesce(pe_npwp_kind::text,'-'), ',' ORDER BY pe_nik) FROM payroll.pyr_employee WHERE pe_company_id=`+itoa16(co))
	if got != "NK-BAD=-,NK-NEW=16,NK-OLD=15" {
		t.Errorf("kinds: %s", got)
	}
	if n := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='ETL_BACKFILL_NPWP_KIND' AND pal_after->>'unreadable_skipped'='1'`); n != "1" {
		t.Errorf("audit rows: %s", n)
	}
	if got := subject(); got != "2/0/0/0" { // merged again: NK-NEW + NK-OLD, no conflict
		t.Fatalf("after backfill: %s", got)
	}
}

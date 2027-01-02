package isolation

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// T211 (D-116 (6)): pyr_slip_pdf holds the retained slip PDFs. payroll_app sees only copies of runs it can see (company
// scope AND the run's division scope), may INSERT but not UPDATE/DELETE; payroll_ro reads the ciphertext; payroll_etl
// has no right at all. Run 1 = company 1 SOLO, run 2 = company 1 JAKARTA (seed).
func TestT211_SlipPDFRLSAndGrants(t *testing.T) {
	ctx := context.Background()
	const key = "t211-slip-key-0123456789abcdef01"
	if _, err := ownDB.ExecContext(ctx, `INSERT INTO payroll.pyr_slip_pdf (psf_company_id, psf_run_id, psf_nik, psf_pdf, psf_sha256, psf_fingerprint, psf_expires_at)
	  VALUES (1, 1, 'S1', payroll.pgp_sym_encrypt_bytea('\x255044462d'::bytea, $1::text), sha256('\x255044462d'::bytea), sha256('fp'::bytea), now() + interval '90 days'),
	         (1, 2, 'J1', payroll.pgp_sym_encrypt_bytea('\x255044462d'::bytea, $1::text), sha256('\x255044462d'::bytea), sha256('fp'::bytea), now() + interval '90 days')`, key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = ownDB.ExecContext(ctx, `DELETE FROM payroll.pyr_slip_pdf WHERE psf_nik IN ('S1','J1')`) //nolint:errcheck // cleanup
	})

	const q = `SELECT psf_run_id::text || ':' || psf_nik FROM payroll.pyr_slip_pdf ORDER BY 1`
	if got := strings.Join(queryStrings(t, ctxFor(t, userSolo), q), ","); got != "1:S1" {
		t.Fatalf("solo user sees %q, want only the SOLO run copy", got)
	}
	if got := queryStrings(t, ctxFor(t, userNone), q); len(got) != 0 {
		t.Fatalf("user without scope sees %v", got)
	}
	if got := queryStrings(t, ctxFor(t, userTwo), q); len(got) != 2 {
		t.Fatalf("SOLO+JAKARTA user sees %v, want 2", got)
	}

	// INSERT inside scope works (rolled back); for a run of another division it is an RLS violation; UPDATE/DELETE are
	// not granted.
	ctx1 := ctxFor(t, userSolo)
	errRollback := errors.New("rollback")
	err := appDB.ScopedTx(ctx1, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx1, `INSERT INTO payroll.pyr_slip_pdf (psf_company_id, psf_run_id, psf_nik, psf_pdf, psf_sha256, psf_fingerprint, psf_expires_at)
		  VALUES (1, 1, 'S9', '\x00'::bytea, sha256('\x00'::bytea), sha256('fp'::bytea), now())`); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("in-scope insert: %v", err)
	}
	for _, s := range []struct{ sql, code string }{
		{`INSERT INTO payroll.pyr_slip_pdf (psf_company_id, psf_run_id, psf_nik, psf_pdf, psf_sha256, psf_fingerprint, psf_expires_at)
		  VALUES (1, 2, 'J9', '\x00'::bytea, sha256('\x00'::bytea), sha256('fp'::bytea), now())`, "42501"},
		{`UPDATE payroll.pyr_slip_pdf SET psf_expires_at = now() + interval '10 years' WHERE psf_nik = 'S1'`, "42501"},
		{`DELETE FROM payroll.pyr_slip_pdf WHERE psf_nik = 'S1'`, "42501"},
	} {
		wantSQLState(t, appDB.ScopedTx(ctx1, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx1, s.sql)
			return err
		}), s.code)
	}

	// payroll_ro reads both rows but only as ciphertext; payroll_etl has no access.
	ro := openAs(t, "payroll_recon", "payroll_recon123", "payroll_db")
	var n int
	var plainSeen bool
	if err := ro.QueryRow(`SELECT count(*), bool_or(position('\x255044462d'::bytea IN psf_pdf) > 0) FROM payroll.pyr_slip_pdf
	  WHERE psf_nik IN ('S1','J1')`).Scan(&n, &plainSeen); err != nil || n != 2 || plainSeen {
		t.Fatalf("ro: %d rows, plaintext visible %v (%v)", n, plainSeen, err)
	}
	if _, err := etlDB.ExecContext(ctx, `SELECT count(*) FROM payroll.pyr_slip_pdf`); err == nil || !strings.Contains(err.Error(), "42501") {
		t.Fatalf("payroll_etl must not read pyr_slip_pdf: %v", err)
	}
}

// T212 (D-116 (6)): purge of expired slip copies runs only through fn_purge_slip_pdf (SECURITY DEFINER). payroll_etl may
// call it, payroll_app/ro/PUBLIC may not; the table itself stays without DELETE for them. Guards: unknown company and a
// cut-off in the future are refused.
func TestSlipPdfPurge_PrivilegesAndGuards(t *testing.T) {
	ctx := context.Background()
	var ok bool
	if err := ownDB.QueryRowContext(ctx, `SELECT has_function_privilege('payroll_etl','payroll.fn_purge_slip_pdf(smallint,timestamptz,boolean)','EXECUTE')
		AND NOT has_function_privilege('payroll_app','payroll.fn_purge_slip_pdf(smallint,timestamptz,boolean)','EXECUTE')
		AND NOT has_function_privilege('payroll_ro','payroll.fn_purge_slip_pdf(smallint,timestamptz,boolean)','EXECUTE')
		AND NOT has_function_privilege('public','payroll.fn_purge_slip_pdf(smallint,timestamptz,boolean)','EXECUTE')
		AND (SELECT prosecdef AND proconfig @> ARRAY['search_path=payroll, pg_catalog'] FROM pg_proc WHERE proname = 'fn_purge_slip_pdf')`).Scan(&ok); err != nil || !ok {
		t.Fatalf("hak EXECUTE / secdef fn_purge_slip_pdf salah (%v)", err)
	}
	if err := ownDB.QueryRowContext(ctx, `SELECT NOT (has_table_privilege('payroll_etl','payroll.pyr_slip_pdf','DELETE')
		OR has_table_privilege('payroll_etl','payroll.pyr_slip_pdf','UPDATE') OR has_table_privilege('payroll_app','payroll.pyr_slip_pdf','DELETE'))`).Scan(&ok); err != nil || !ok {
		t.Fatalf("role punya UPDATE/DELETE langsung di pyr_slip_pdf (%v)", err)
	}
	for name, q := range map[string]string{
		"unknown company": `SELECT payroll.fn_purge_slip_pdf(999::smallint, now(), false)`,
		"future cut-off":  `SELECT payroll.fn_purge_slip_pdf(1::smallint, now() + interval '1 day', true)`,
		"null cut-off":    `SELECT payroll.fn_purge_slip_pdf(1::smallint, NULL, true)`,
	} {
		if _, err := etlDB.ExecContext(ctx, q); err == nil {
			t.Errorf("%s: harus ditolak", name)
		}
	}
	if _, err := etlDB.ExecContext(ctx, `DELETE FROM payroll.pyr_slip_pdf`); err == nil {
		t.Error("payroll_etl boleh DELETE langsung")
	}
}

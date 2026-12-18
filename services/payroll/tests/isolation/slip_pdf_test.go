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

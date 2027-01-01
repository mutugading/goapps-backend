package etl

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/glsetup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T247 (a): -actor harus user_id yang terdaftar di pyr_user_scope dengan scope divisinya; ejaan lain = orang tak dikenal.
func TestAdminActorValidatedAgainstUserScope(t *testing.T) {
	const (
		alice = "t247-alice"
		carol = "t247-carol"
		admin = "t247-admin"
	)
	cleanup := func() {
		if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_user_scope WHERE pus_user_id LIKE 't247-%'`); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}
	cleanup()
	t.Cleanup(cleanup)
	for _, q := range []string{
		`INSERT INTO payroll.pyr_user_scope (pus_user_id, pus_company_id, pus_division) VALUES ('` + alice + `',1,'SOLO'), ('` + carol + `',1,'JAKARTA')`,
		`INSERT INTO payroll.pyr_user_scope (pus_user_id, pus_all_scopes) VALUES ('` + admin + `', true)`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	db := postgres.NewDBFromSQL(raw)
	res := postgres.NewScopeResolver(db)
	ctx := context.Background()

	for _, who := range []string{alice, " " + alice + " ", admin} {
		if id, err := cliutil.ResolveActor(ctx, res, who, 1, "SOLO"); err != nil || id.UserID != strings.TrimSpace(who) {
			t.Errorf("aktor %q harus diterima: id=%+v err=%v", who, id, err)
		}
	}
	for _, who := range []string{"T247-Alice", "T247-ALICE", "t247-mallory", "t247", ""} { // huruf lain / tak terdaftar / kosong
		if _, err := cliutil.ResolveActor(ctx, res, who, 1, "SOLO"); err == nil {
			t.Errorf("aktor %q harus ditolak", who)
		}
	}
	_, err = cliutil.ResolveActor(ctx, res, "t247-mallory", 1, "SOLO")
	wantCode(t, err, apperr.CodePermissionDenied)
	_, err = cliutil.ResolveActor(ctx, res, carol, 1, "SOLO") // terdaftar, tetapi scope-nya JAKARTA
	wantCode(t, err, apperr.CodeDivisionForbidden)

	// identitas hasil resolve dipakai service: pengaju dan penyetuju orang berbeda, audit mencatat user_id terverifikasi
	glGroupMap(t, "GLT247A")
	svc := glsetup.NewService(db, audit.NewWriter())
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group = 'GLT247A'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'gl_setup' AND pal_entity_key LIKE '%/GLT247A/%'`,
			`DELETE FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'GLT247A'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
	idA, err := cliutil.ResolveActor(ctx, res, alice, 1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	idB, err := cliutil.ResolveActor(ctx, res, admin, 1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	id, err := svc.Propose(scope.WithIdentity(ctx, idA), glsetup.Proposal{CompanyID: 1, Action: glsetup.ActUpsert, Effective: 209401, Reason: "uji T247",
		Key:     glsetup.Key{Division: "SOLO", Journal: "GAJI", Group: "GLT247A", Kind: "PAYABLE"},
		Account: glsetup.Account{Main: "205000", DrCr: "C"}})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, svc.Approve(scope.WithIdentity(ctx, idA), 1, "SOLO", id, ""), apperr.CodePermissionDenied)
	if err := svc.Approve(scope.WithIdentity(ctx, idB), 1, "SOLO", id, ""); err != nil {
		t.Fatal(err)
	}
}

// T247 (b): UPSERT dengan group yang tidak ada di pyr_gl_group_map (salah ketik) ditolak; tidak ada baris pengajuan yatim.
func TestGlSetupProposeUnknownGroupRejected(t *testing.T) {
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	svc := glsetup.NewService(postgres.NewDBFromSQL(raw), audit.NewWriter())
	glGroupMap(t, "GLT247B")
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group LIKE 'GLT247B%'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'gl_setup' AND pal_entity_key LIKE '%/GLT247B%'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
	p := func(group string) glsetup.Proposal {
		return glsetup.Proposal{CompanyID: 1, Action: glsetup.ActUpsert, Effective: 209401, Reason: "uji T247",
			Key:     glsetup.Key{Division: "SOLO", Journal: "GAJI", Group: group, Kind: "PAYABLE"},
			Account: glsetup.Account{Main: "205000", DrCr: "C"}}
	}
	alice := glAdminCtx(t, "alice")
	for _, typo := range []string{"GLT247Bx", "glt247b", "GLT247 B"} {
		_, err := svc.Propose(alice, p(typo))
		wantCode(t, err, apperr.CodeValidation)
	}
	if got := scalar(t, `SELECT count(*) FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group LIKE 'GLT247B%'`); got != "0" {
		t.Fatalf("pengajuan yatim tersimpan: %s", got)
	}
	if _, err := svc.Propose(alice, p("GLT247B")); err != nil {
		t.Fatalf("group terdaftar harus diterima: %v", err)
	}
}

// T247 (c): dua approve pada satu kunci bersamaan diserialkan (advisory lock fn_gl_setup_decide): keduanya sukses, tetap
// satu versi terbuka dan tidak ada pelanggaran unique index.
func TestGlSetupConcurrentApproveSameKey(t *testing.T) {
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	svc := glsetup.NewService(postgres.NewDBFromSQL(raw), audit.NewWriter())
	glGroupMap(t, "GLT247C")
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group = 'GLT247C'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'gl_setup' AND pal_entity_key LIKE '%/GLT247C/%'`,
			`DELETE FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'GLT247C'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_gl_setup (pgs_company_id, pgs_division, pgs_journal_type, pgs_gl_group, pgs_line_kind,
	  pgs_account_main, pgs_drcr, pgs_valid_from, pgs_legacy_row) VALUES (1,'SOLO','GAJI','GLT247C','PAYABLE','205000','C',201712,'{}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	key := glsetup.Key{Division: "SOLO", Journal: "GAJI", Group: "GLT247C", Kind: "PAYABLE"}
	alice := glAdminCtx(t, "alice")
	var ids []int64
	for _, main := range []string{"205111", "205222", "205333"} {
		id, err := svc.Propose(alice, glsetup.Proposal{CompanyID: 1, Action: glsetup.ActUpsert, Key: key, Effective: 209404, Reason: "uji T247",
			Account: glsetup.Account{Main: main, DrCr: "C"}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, len(ids))
	for i, id := range ids {
		actx := glAdminCtx(t, []string{"bob", "carol", "dave"}[i])
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = svc.Approve(actx, 1, "SOLO", id, "")
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("approve %d: %v", ids[i], err)
		}
	}
	if got := scalar(t, `SELECT count(*)||'/'||count(*) FILTER (WHERE pgs_valid_to IS NULL) FROM payroll.pyr_gl_setup WHERE pgs_gl_group='GLT247C'`); got != "2/1" {
		t.Fatalf("versi/terbuka = %s, mau 2/1", got)
	}
	if got := scalar(t, `SELECT string_agg(pgs_valid_from||'-'||coalesce(pgs_valid_to::text,''), ',' ORDER BY pgs_valid_from) FROM payroll.pyr_gl_setup WHERE pgs_gl_group='GLT247C'`); got != "201712-209403,209404-" {
		t.Fatalf("rentang versi = %s", got)
	}
	if got := scalar(t, `SELECT count(*) FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group='GLT247C' AND pgc_status='APPLIED'`); got != "3" {
		t.Fatalf("APPLIED = %s, mau 3", got)
	}
}

// T247 (c): approve menunggu transaksi yang sedang meng-approve periode divisi yang sama (FOR SHARE pyr_period), lalu melihat
// periode APPROVED dan menolak efektif yang tidak lagi sesudahnya; pengajuan tetap PENDING.
func TestGlSetupApproveWaitsForPeriodApprove(t *testing.T) {
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	svc := glsetup.NewService(postgres.NewDBFromSQL(raw), audit.NewWriter())
	glGroupMap(t, "GLT247D")
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_gl_setup_change WHERE pgc_gl_group = 'GLT247D'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'gl_setup' AND pal_entity_key LIKE '%/GLT247D/%'`,
			`DELETE FROM payroll.pyr_gl_setup WHERE pgs_gl_group = 'GLT247D'`,
			`DELETE FROM payroll.pyr_period WHERE pp_yymm = 209410 AND pp_division = 'SOLO'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
	  VALUES (1,209410,'SOLO','2094-09-26','2094-10-25','OPEN')`); err != nil {
		t.Fatal(err)
	}
	key := glsetup.Key{Division: "SOLO", Journal: "GAJI", Group: "GLT247D", Kind: "PAYABLE"}
	id, err := svc.Propose(glAdminCtx(t, "alice"), glsetup.Proposal{CompanyID: 1, Action: glsetup.ActUpsert, Key: key, Effective: 209410, Reason: "uji T247",
		Account: glsetup.Account{Main: "205111", DrCr: "C"}}) // periode 209410 masih OPEN saat diajukan
	if err != nil {
		t.Fatal(err)
	}

	tx, err := ownDB.Begin() // "approve periode" yang belum commit: menahan row lock pyr_period
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // no-op after commit
	if _, err := tx.Exec(`UPDATE payroll.pyr_period SET pp_status = 'APPROVED' WHERE pp_yymm = 209410 AND pp_division = 'SOLO'`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- svc.Approve(glAdminCtx(t, "bob"), 1, "SOLO", id, "") }()
	select {
	case err := <-done:
		t.Fatalf("approve tidak menunggu lock periode, selesai dengan %v", err)
	case <-time.After(700 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		wantCode(t, err, apperr.CodeBusinessRule) // periode efektif sekarang bukan sesudah periode APPROVED
	case <-time.After(10 * time.Second):
		t.Fatal("approve tidak selesai setelah lock periode dilepas")
	}
	if got := scalar(t, `SELECT pgc_status FROM payroll.pyr_gl_setup_change WHERE pgc_id = `+strconv.FormatInt(id, 10)); got != "PENDING" {
		t.Fatalf("status pengajuan = %s, mau PENDING", got)
	}
	if got := scalar(t, `SELECT count(*) FROM payroll.pyr_gl_setup WHERE pgs_gl_group='GLT247D'`); got != "0" {
		t.Fatalf("baris setup tertulis walau periode APPROVED: %s", got)
	}
}

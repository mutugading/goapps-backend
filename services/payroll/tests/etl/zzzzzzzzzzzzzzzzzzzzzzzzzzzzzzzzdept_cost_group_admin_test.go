package etl

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/deptcostgroup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

const dcgTestDept = "ZZDCG245"

func dcgCleanup(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_dept_cost_group_change WHERE pdc_dept_code ILIKE '` + dcgTestDept + `%'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'dept_cost_group' AND pal_entity_key LIKE '%/` + dcgTestDept + `%'`,
			`DELETE FROM payroll.pyr_dept_cost_group WHERE pdcg_dept_code LIKE '` + dcgTestDept + `%'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
}

// T245 (D-133 (2)): daftar departemen MB di GoApps: ajukan -> setujui orang lain -> daftar berubah; audit; 4-eyes.
func TestDeptCostGroupAdmin(t *testing.T) {
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	svc := deptcostgroup.NewService(postgres.NewDBFromSQL(raw), audit.NewWriter())
	dcgCleanup(t)
	alice, bob := glAdminCtx(t, "alice"), glAdminCtx(t, "bob")
	add := func(dept string) deptcostgroup.Proposal {
		return deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dept, Action: deptcostgroup.ActAdd, Reason: "uji T245"}
	}
	onList := func() string {
		return scalar(t, `SELECT count(*)||'/'||coalesce(max(created_by),'') FROM payroll.pyr_dept_cost_group WHERE pdcg_dept_code = '`+dcgTestDept+`'`)
	}

	// validasi
	if _, err := svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: "", Action: deptcostgroup.ActAdd, Reason: "x"}); err == nil {
		t.Error("kode departemen kosong harus ditolak")
	}
	if _, err := svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dcgTestDept, Action: deptcostgroup.ActAdd}); err == nil {
		t.Error("alasan kosong harus ditolak")
	}
	if _, err := svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dcgTestDept, Action: "DROP", Reason: "x"}); err == nil {
		t.Error("aksi tidak dikenal harus ditolak")
	}
	_, err = svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dcgTestDept, Action: deptcostgroup.ActRemove, Reason: "x"})
	wantCode(t, err, apperr.CodeNotFound) // belum ada di daftar

	// ajukan (huruf kecil dinormalisasi): daftar belum berubah
	id, err := svc.Propose(alice, add("  zzdcg245 "))
	if err != nil {
		t.Fatal(err)
	}
	if got := onList(); got != "0/" {
		t.Fatalf("sebelum approve = %s", got)
	}
	_, err = svc.Propose(alice, add(dcgTestDept))
	wantCode(t, err, apperr.CodeConflict) // sudah ada pengajuan PENDING
	if cs, err := svc.Pending(bob, 1, "SOLO", ""); err != nil || len(cs) != 1 || cs[0].Proposal.DeptCode != dcgTestDept || cs[0].RequestedBy != "alice" {
		t.Fatalf("pending = %+v, err %v", cs, err)
	}

	// 4-eyes: pengaju (termasuk beda huruf/spasi) tidak boleh menyetujui; DB juga menolak
	for _, who := range []string{"alice", "Alice", " ALICE "} {
		wantCode(t, svc.Approve(glAdminCtx(t, who), 1, "SOLO", id, ""), apperr.CodePermissionDenied)
	}
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_dept_cost_group_change SET pdc_status='APPLIED', pdc_decided_by=pdc_requested_by WHERE pdc_id=$1`, id); err == nil {
		t.Error("CHECK 4-eyes di DB harus menolak pemutus = pengaju")
	}
	if err := svc.Approve(bob, 1, "SOLO", id, "ok"); err != nil {
		t.Fatal(err)
	}
	wantCode(t, svc.Approve(bob, 1, "SOLO", id, ""), apperr.CodeConflict) // sudah APPLIED
	if got := onList(); got != "1/alice" {
		t.Fatalf("sesudah approve = %s, mau 1/alice", got)
	}
	es, err := svc.List(bob, 1, "SOLO")
	found := false
	for _, e := range es {
		found = found || (e.DeptCode == dcgTestDept && e.CostGroup == "MB")
	}
	if err != nil || !found {
		t.Fatalf("list = %+v, err %v", es, err)
	}
	_, err = svc.Propose(alice, add(dcgTestDept))
	wantCode(t, err, apperr.CodeConflict) // sudah ada di daftar

	// audit: propose + apply, actor = identitas, isi terbaca (bukan "***")
	if got := scalar(t, `SELECT string_agg(pal_action||'='||pal_actor, ',' ORDER BY pal_id) FROM payroll.pyr_audit_log WHERE pal_action LIKE 'DEPT\_COST\_GROUP\_%' AND pal_entity_key = 'SOLO/`+dcgTestDept+`'`); got != "DEPT_COST_GROUP_PROPOSE=alice,DEPT_COST_GROUP_APPLY=bob" {
		t.Fatalf("audit = %s", got)
	}
	if got := scalar(t, `SELECT (pal_after->>'aksi')||'/'||(pal_after->>'pengaju')||'/'||(pal_after->>'pemutus')||'/'||(pal_after->>'alasan')
	  FROM payroll.pyr_audit_log WHERE pal_action='DEPT_COST_GROUP_APPLY' AND pal_entity_key = 'SOLO/`+dcgTestDept+`' LIMIT 1`); got != "ADD/alice/bob/uji T245" {
		t.Fatalf("isi audit = %q", got)
	}
	if got := scalar(t, `SELECT (pal_after->>'alasan') FROM payroll.pyr_audit_log WHERE pal_action='DEPT_COST_GROUP_PROPOSE' AND pal_entity_key = 'SOLO/`+dcgTestDept+`' LIMIT 1`); got != "uji T245" {
		t.Fatalf("isi audit propose = %q", got)
	}

	// remove: reject butuh catatan, pengaju boleh menarik kembali, lalu ajukan lagi dan approve
	rid, err := svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dcgTestDept, Action: deptcostgroup.ActRemove, Reason: "bukan MB lagi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Reject(bob, 1, "SOLO", rid, ""); err == nil {
		t.Error("reject tanpa catatan harus ditolak")
	}
	if err := svc.Reject(alice, 1, "SOLO", rid, "salah ajukan"); err != nil {
		t.Fatal(err)
	}
	if got := onList(); got != "1/alice" {
		t.Fatalf("setelah reject = %s", got)
	}
	rid, err = svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dcgTestDept, Action: deptcostgroup.ActRemove, Reason: "bukan MB lagi"})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Approve(bob, 1, "SOLO", rid, ""); err != nil {
		t.Fatal(err)
	}
	if got := onList(); got != "0/" {
		t.Fatalf("setelah remove = %s", got)
	}
	if got := scalar(t, `SELECT string_agg(pal_action, ',' ORDER BY pal_id) FROM payroll.pyr_audit_log WHERE pal_action LIKE 'DEPT\_COST\_GROUP\_%' AND pal_entity_key = 'SOLO/`+dcgTestDept+`'`); got !=
		"DEPT_COST_GROUP_PROPOSE,DEPT_COST_GROUP_APPLY,DEPT_COST_GROUP_PROPOSE,DEPT_COST_GROUP_REJECT,DEPT_COST_GROUP_PROPOSE,DEPT_COST_GROUP_APPLY" {
		t.Fatalf("audit lengkap = %s", got)
	}

	// payload audit REMOVE memakai kunci grup_biaya (T245a d), terbaca (bukan "***")
	if got := scalar(t, `SELECT coalesce(pal_before->>'grup_biaya', 'kosong')||'/'||coalesce(pal_before->>'dibuat_oleh', 'kosong') FROM payroll.pyr_audit_log
	  WHERE pal_action='DEPT_COST_GROUP_APPLY' AND pal_entity_key = 'SOLO/`+dcgTestDept+`' AND pal_before IS NOT NULL LIMIT 1`); got != "MB/alice" {
		t.Fatalf("audit before REMOVE = %q, mau MB/alice", got)
	}

	// di luar scope: divisi lain tidak boleh diajukan atau dilihat
	_, err = svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "JAKARTA", DeptCode: dcgTestDept, Action: deptcostgroup.ActAdd, Reason: "x"})
	wantCode(t, err, apperr.CodeDivisionForbidden)
	_, err = svc.List(alice, 1, "JAKARTA")
	wantCode(t, err, apperr.CodeDivisionForbidden)
}

// T245: payroll_app tidak boleh menulis daftar/pengajuan di luar jalur 4-eyes; penerima hanya lewat fungsi.
func TestDeptCostGroupAdminDirectWritesDenied(t *testing.T) {
	dcgCleanup(t)
	for name, q := range map[string]string{
		"insert daftar":    `INSERT INTO payroll.pyr_dept_cost_group (pdcg_company_id, pdcg_division, pdcg_dept_code) VALUES (1,'SOLO','` + dcgTestDept + `')`,
		"update daftar":    `UPDATE payroll.pyr_dept_cost_group SET pdcg_dept_code = pdcg_dept_code`,
		"delete daftar":    `DELETE FROM payroll.pyr_dept_cost_group`,
		"update pengajuan": `UPDATE payroll.pyr_dept_cost_group_change SET pdc_status = 'APPLIED'`,
		"delete pengajuan": `DELETE FROM payroll.pyr_dept_cost_group_change`,
	} {
		if err := appExec(t, q); err == nil {
			t.Errorf("%s: payroll_app harus ditolak", name)
		}
	}
	// fn tanpa app.user_id: ditolak dengan kode 22023 (bukan kesalahan lain)
	err := appExec(t, `SELECT payroll.fn_dept_cost_group_decide(1, true, '')`)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "22023" {
		t.Errorf("fn tanpa app.user_id: err = %v, mau SQLSTATE 22023", err)
	}
	// pengajuan atas nama orang lain (tanpa app.user_id yang cocok) ditolak policy p_ins
	if err := appExec(t, `INSERT INTO payroll.pyr_dept_cost_group_change (pdc_company_id, pdc_division, pdc_dept_code, pdc_action, pdc_reason, pdc_requested_by)
	  VALUES (1,'SOLO','`+dcgTestDept+`','ADD','x','alice')`); err == nil {
		t.Error("INSERT pengajuan tanpa app.user_id yang cocok harus ditolak policy")
	}
	// ETL tidak boleh mengubah daftar
	if _, err := etlDB.Exec(`DELETE FROM payroll.pyr_dept_cost_group`); err == nil {
		t.Error("payroll_etl tidak boleh menghapus daftar MB")
	}
}

func dcgSvc(t *testing.T) *deptcostgroup.Service {
	t.Helper()
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() }) //nolint:errcheck // test
	return deptcostgroup.NewService(postgres.NewDBFromSQL(raw), audit.NewWriter())
}

// T245a (a): catatan keputusan dan alasan > 500 karakter ditolak sebagai validasi (Go), dan fungsi DB menolaknya 22023
// kalau dipanggil tanpa lewat service.
func TestDeptCostGroupNoteLimit(t *testing.T) {
	svc := dcgSvc(t)
	dcgCleanup(t)
	alice, bob := glAdminCtx(t, "alice"), glAdminCtx(t, "bob")
	long := strings.Repeat("é", 501) // 501 karakter (1002 byte)
	ok500 := strings.Repeat("é", 500)

	_, err := svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dcgTestDept, Action: deptcostgroup.ActAdd, Reason: long})
	wantCode(t, err, apperr.CodeValidation)
	id, err := svc.Propose(alice, deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dcgTestDept, Action: deptcostgroup.ActAdd, Reason: ok500})
	if err != nil {
		t.Fatalf("alasan 500 karakter (multibyte) harus lolos: %v", err)
	}
	wantCode(t, svc.Approve(bob, 1, "SOLO", id, long), apperr.CodeValidation)
	wantCode(t, svc.Reject(bob, 1, "SOLO", id, long), apperr.CodeValidation)
	if got := scalar(t, `SELECT pdc_status FROM payroll.pyr_dept_cost_group_change WHERE pdc_id = `+strconv.FormatInt(id, 10)); got != "PENDING" {
		t.Fatalf("status setelah catatan terlalu panjang = %s, mau PENDING", got)
	}
	if err := svc.Reject(bob, 1, "SOLO", id, ok500); err != nil {
		t.Fatalf("catatan 500 karakter harus lolos: %v", err)
	}

	// fungsi DB langsung (catatan 501 karakter): 22023, bukan 22001 mentah
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }() //nolint:errcheck // test
	tx, err := raw.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // test
	if _, err := tx.Exec(`SELECT set_config('app.user_id', 'bob', true)`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(`SELECT payroll.fn_dept_cost_group_decide(999999, true, $1)`, long)
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "22023" {
		t.Fatalf("fn catatan panjang: err = %v, mau SQLSTATE 22023", err)
	}
}

// T245a: pemutus dengan scope SOLO tidak boleh memutuskan pengajuan JAKARTA walau memanggil dengan divisi SOLO (P0002 -> NotFound).
func TestDeptCostGroupDecideCrossScope(t *testing.T) {
	svc := dcgSvc(t)
	dcgCleanup(t)
	bob := glAdminCtx(t, "bob") // scope SOLO saja
	var id int64
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_dept_cost_group_change (pdc_company_id, pdc_division, pdc_dept_code, pdc_action, pdc_reason, pdc_requested_by)
	  VALUES (1,'JAKARTA','` + dcgTestDept + `J','ADD','uji lintas scope','alice') RETURNING pdc_id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	wantCode(t, svc.Approve(bob, 1, "SOLO", id, ""), apperr.CodeNotFound)
	wantCode(t, svc.Reject(bob, 1, "SOLO", id, "x"), apperr.CodeNotFound)
	wantCode(t, svc.Approve(bob, 1, "JAKARTA", id, ""), apperr.CodeDivisionForbidden)
	if got := scalar(t, `SELECT pdc_status FROM payroll.pyr_dept_cost_group_change WHERE pdc_id = `+strconv.FormatInt(id, 10)); got != "PENDING" {
		t.Fatalf("status = %s, mau PENDING", got)
	}
	if got := scalar(t, `SELECT count(*) FROM payroll.pyr_dept_cost_group WHERE pdcg_dept_code = '`+dcgTestDept+`J'`); got != "0" {
		t.Fatalf("daftar berubah = %s", got)
	}
}

// T245a (b, c): satu PENDING per kunci dijaga unique index (beda huruf/spasi sama saja), dan keputusan/pengajuan bersamaan
// hanya menghasilkan satu pemenang.
func TestDeptCostGroupConcurrency(t *testing.T) {
	svc := dcgSvc(t)
	dcgCleanup(t)
	alice, bob, carol := glAdminCtx(t, "alice"), glAdminCtx(t, "bob"), glAdminCtx(t, "carol")
	ins := `INSERT INTO payroll.pyr_dept_cost_group_change (pdc_company_id, pdc_division, pdc_dept_code, pdc_action, pdc_reason, pdc_requested_by)
	  VALUES (1,'SOLO',$1,'ADD','uji','alice')`

	// unique index: PENDING kedua untuk kunci yang sama (huruf/spasi berbeda) ditolak 23505; divisi lain boleh
	if _, err := ownDB.Exec(ins, dcgTestDept+"U"); err != nil {
		t.Fatal(err)
	}
	_, err := ownDB.Exec(ins, " "+strings.ToLower(dcgTestDept)+"u ")
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23505" {
		t.Fatalf("PENDING ganda: err = %v, mau SQLSTATE 23505", err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_dept_cost_group_change (pdc_company_id, pdc_division, pdc_dept_code, pdc_action, pdc_reason, pdc_requested_by)
	  VALUES (1,'JAKARTA',$1,'ADD','uji','alice')`, dcgTestDept+"U"); err != nil {
		t.Fatalf("divisi lain harus boleh: %v", err)
	}
	if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_dept_cost_group_change`); err != nil {
		t.Fatal(err)
	}

	// dua Propose bersamaan: satu berhasil, satu Conflict (cek di Propose atau 23505 dari index)
	add := deptcostgroup.Proposal{CompanyID: 1, Division: "SOLO", DeptCode: dcgTestDept, Action: deptcostgroup.ActAdd, Reason: "uji bersamaan"}
	errs := make([]error, 2)
	ids := make([]int64, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ids[i], errs[i] = svc.Propose(alice, add)
		}()
	}
	wg.Wait()
	okN := 0
	for _, e := range errs {
		if e == nil {
			okN++
			continue
		}
		wantCode(t, e, apperr.CodeConflict)
	}
	if okN != 1 {
		t.Fatalf("Propose bersamaan: %d berhasil, mau 1 (%v)", okN, errs)
	}
	id := ids[0]
	if errs[0] != nil {
		id = ids[1]
	}

	// dua approve bersamaan atas pengajuan yang sama: satu menerapkan, satu Conflict, daftar berisi satu baris
	res := make([]error, 2)
	for i, who := range []context.Context{bob, carol} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i] = svc.Approve(who, 1, "SOLO", id, "")
		}()
	}
	wg.Wait()
	okN = 0
	for _, e := range res {
		if e == nil {
			okN++
			continue
		}
		wantCode(t, e, apperr.CodeConflict)
	}
	if okN != 1 {
		t.Fatalf("approve bersamaan: %d berhasil, mau 1 (%v)", okN, res)
	}
	if got := scalar(t, `SELECT count(*) FROM payroll.pyr_dept_cost_group WHERE pdcg_dept_code = '`+dcgTestDept+`'`); got != "1" {
		t.Fatalf("daftar = %s baris, mau 1", got)
	}
	if got := scalar(t, `SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action = 'DEPT_COST_GROUP_APPLY' AND pal_entity_key = 'SOLO/`+dcgTestDept+`'`); got != "1" {
		t.Fatalf("audit APPLY = %s baris, mau 1", got)
	}
}

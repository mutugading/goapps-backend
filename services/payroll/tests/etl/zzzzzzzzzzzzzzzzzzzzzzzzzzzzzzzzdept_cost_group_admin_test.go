package etl

import (
	"database/sql"
	"testing"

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
		"insert daftar":        `INSERT INTO payroll.pyr_dept_cost_group (pdcg_company_id, pdcg_division, pdcg_dept_code) VALUES (1,'SOLO','` + dcgTestDept + `')`,
		"update daftar":        `UPDATE payroll.pyr_dept_cost_group SET pdcg_dept_code = pdcg_dept_code`,
		"delete daftar":        `DELETE FROM payroll.pyr_dept_cost_group`,
		"update pengajuan":     `UPDATE payroll.pyr_dept_cost_group_change SET pdc_status = 'APPLIED'`,
		"delete pengajuan":     `DELETE FROM payroll.pyr_dept_cost_group_change`,
		"fn tanpa app.user_id": `SELECT payroll.fn_dept_cost_group_decide(1, true, '')`,
	} {
		if err := appExec(t, q); err == nil {
			t.Errorf("%s: payroll_app harus ditolak", name)
		}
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

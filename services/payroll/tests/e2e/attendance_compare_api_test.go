package e2e

import (
	"fmt"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/attendance"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T150 (D-103 (5), 05§9): CompareAttendance against PG18 as payroll_app (RLS on staging, master and snapshots).
// Period cmpYM (SOLO): staging vs master vs newest SYNC snapshot (a newer LEGACY snapshot must be ignored); cmpYMNoSnap:
// staging without any snapshot (no CHANGED); cmpYMBig: 2001 new NIKs (cut at 2000).
const (
	cmpYM       = 205803
	cmpYMNoSnap = 205804
	cmpYMBig    = 205805
)

func TestAttendanceCompareAPI(t *testing.T) {
	yms := itoa(cmpYM) + `,` + itoa(cmpYMNoSnap) + `,` + itoa(cmpYMBig)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := ownDB.Exec(q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	batch := func(ym int, div string) int64 {
		var id int64
		if err := ownDB.QueryRow(`INSERT INTO payroll_stg.pyr_stg_sync_batch (psb_source, psb_yymm, psb_division, psb_company_id, psb_status)
		  VALUES ('MGTHRIS.VIEW_ATT_REKAP_HM',$1,$2,1,'OK') RETURNING psb_id`, ym, div).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll_stg.pyr_stg_att_rekap_hm WHERE psar_yymm IN (` + yms + `)`,
			`DELETE FROM payroll_stg.pyr_stg_sync_batch WHERE psb_yymm IN (` + yms + `)`,
			`DELETE FROM payroll.pyr_att_snapshot WHERE pas_yymm IN (` + yms + `)`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_action='ATT_COMPARE_VIEW'`,
			`DELETE FROM payroll.pyr_employee WHERE pe_nik LIKE 'ZCMP%'`,
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})
	// Master (active = 2): 0001 + 0002 SOLO, 0003 only JAKARTA, 0005 SOLO inactive, 0006 SOLO + staging only JAKARTA.
	exec(`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_sts_payroll) VALUES
	  (1,'ZCMP0001','SOLO','Cmp Satu','ZCMP0001',2),(1,'ZCMP0002','SOLO','Cmp Dua','ZCMP0002',2),(1,'ZCMP0003','JAKARTA','Cmp Tiga','ZCMP0003',2),
	  (1,'ZCMP0005','SOLO','Cmp Lima','ZCMP0005',1),(1,'ZCMP0006','SOLO','Cmp Enam','ZCMP0006',2)`)
	bS, bJ := batch(cmpYM, "SOLO"), batch(cmpYM, "JAKARTA")
	stg := `INSERT INTO payroll_stg.pyr_stg_att_rekap_hm (psar_company_id, psar_yymm, psar_nik, psar_division, psar_nama, psar_day_work, psar_cuti, psar_shift,
	  psar_row_hash, psar_batch_id) VALUES `
	// Staging SOLO: 0001 (changed day_work 20 -> 21.5, cuti NULL as in the snapshot), 0003 (master only JAKARTA), 0004 (new),
	// 0005 (inactive master = new); JAKARTA: 0006.
	exec(stg+`(1,$1,'ZCMP0001','SOLO','Stg Satu',21.50,NULL,3,'h',$2),(1,$1,'ZCMP0003','SOLO','Stg Tiga',10,0,0,'h',$2),
	  (1,$1,'ZCMP0004','SOLO','Stg Empat',5,0,0,'h',$2),(1,$1,'ZCMP0005','SOLO','Stg Lima',5,0,0,'h',$2),
	  (1,$1,'ZCMP0006','JAKARTA','Stg Enam',7,0,0,'h',$3)`, cmpYM, bS, bJ)
	snap := func(ym int, batches string) int64 {
		var id int64
		if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, created_by)
		  VALUES (1,$1,'SOLO',$2::bigint[],'c','etl') RETURNING pas_snapshot_id`, ym, batches).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldSync := snap(cmpYM, "{1}")
	sync := snap(cmpYM, "{2}")
	legacy := snap(cmpYM, "{}") // newest, but LEGACY: never the CHANGED base
	// Older SYNC: different values, must not be used. Newest SYNC: 0001 day_work 20 (staging 21.5), shift 3 = staging, derived_shift 2
	// (DERIVED_DIFF; MPAR_OTIW_DECR absent = NULL vs derived 0 = no diff); 0002 shift 1, derived_shift 1 (no derived diff; NIK not in staging = CHANGED, all columns to "").
	exec(fmt.Sprintf(`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data) VALUES
	  (%[1]d,'REKAP','ZCMP0001','{"MPAR_DAY_WORK":99}'),
	  (%[2]d,'REKAP','ZCMP0001','{"MPAR_NAMA":"Snap Satu","MPAR_DAY_WORK":20.00,"MPAR_CUTI":null,"MPAR_SHIFT":3,"derived_shift":2,"derived_otiw_decr":0}'),
	  (%[2]d,'REKAP','ZCMP0002','{"MPAR_DAY_WORK":1,"MPAR_SHIFT":1,"derived_shift":1,"derived_otiw_decr":0}'),
	  (%[2]d,'ADD','ZCMP0001','{"MPARA_DAY_WORK":1}'),
	  (%[3]d,'REKAP','ZCMP0001','{"MPAR_DAY_WORK":55}')`, oldSync, sync, legacy))
	// Period without a snapshot (staging only) and the 2001-NIK period.
	b2, b3 := batch(cmpYMNoSnap, "SOLO"), batch(cmpYMBig, "SOLO")
	exec(stg+`(1,$1,'ZCMP0001','SOLO','Stg Satu',21,NULL,0,'h',$2)`, cmpYMNoSnap, b2)
	exec(`INSERT INTO payroll_stg.pyr_stg_att_rekap_hm (psar_company_id, psar_yymm, psar_nik, psar_division, psar_nama, psar_day_work, psar_row_hash, psar_batch_id)
	  SELECT 1, $1, 'ZCMPB' || lpad(g::text, 5, '0'), 'SOLO', 'Big', 1, 'h', $2 FROM generate_series(1, 2001) g`, cmpYMBig, b3)

	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithAttendance(attendance.NewService(appDB, auditinfra.NewWriter()))
	rw, both, jk := ctxFor(t, userRW), ctxFor(t, userBoth), ctxFor(t, userJkt)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	fingerprint := func() string {
		var s string
		if err := ownDB.QueryRow(`SELECT (SELECT count(*) || ':' || md5(coalesce(string_agg(t::text, '|' ORDER BY psar_yymm, psar_nik, psar_division), '')) FROM payroll_stg.pyr_stg_att_rekap_hm t)
		  || '/' || (SELECT count(*) || ':' || md5(string_agg(t::text, '|' ORDER BY pas_snapshot_id)) FROM payroll.pyr_att_snapshot t)
		  || '/' || (SELECT count(*) || ':' || md5(string_agg(t::text, '|' ORDER BY pasr_snapshot_id, pasr_kind, pasr_nik)) FROM payroll.pyr_att_snapshot_row t)
		  || '/' || (SELECT count(*) || ':' || md5(string_agg(t::text, '|' ORDER BY pe_company_id, pe_nik, pe_division)) FROM payroll.pyr_employee t)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	render := func(g *payrollv1.AttCompareGroup) string {
		var parts []string
		for _, it := range g.GetItems() {
			s := it.GetNik() + "(" + it.GetNama() + ")"
			if it.GetOtherDivision() != "" {
				s += "@" + it.GetOtherDivision()
			}
			for _, d := range it.GetDiffs() {
				s += fmt.Sprintf("[%s:%s>%s]", d.GetColumn(), d.GetOldValue(), d.GetNewValue())
			}
			parts = append(parts, s)
		}
		return strings.Join(parts, " ")
	}
	before, calls := fingerprint(), 0

	// userBoth sees both divisions: every category appears.
	r, err := h.CompareAttendance(both, &payrollv1.CompareAttendanceRequest{CompanyId: 1, Yymm: cmpYM, Division: "SOLO"})
	calls++
	if err != nil || r.GetSnapshotId() != sync || len(r.GetGroups()) != 5 {
		t.Fatalf("compare: snapshot %d (want SYNC %d, not old %d / legacy %d) groups %d %v", r.GetSnapshotId(), sync, oldSync, legacy, len(r.GetGroups()), err)
	}
	zeroCols := func(nik, nama string, have map[string]string) string { // every MPAR column of a NIK missing from staging
		s := nik + "(" + nama + ")"
		for _, c := range []string{"DAY_WORK", "SHIFT"} {
			s += fmt.Sprintf("[MPAR_%s:%s>]", c, have[c])
		}
		return s
	}
	want := map[payrollv1.AttCompareCategory]string{
		payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_NEW_IN_HRIS:     "ZCMP0003(Stg Tiga) ZCMP0004(Stg Empat) ZCMP0005(Stg Lima)",
		payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_MISSING_IN_HRIS: "ZCMP0002(Cmp Dua) ZCMP0006(Cmp Enam)",
		payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_CHANGED: "ZCMP0001(Cmp Satu)[MPAR_DAY_WORK:20.00>21.5] " + zeroCols("ZCMP0002", "Cmp Dua", map[string]string{"DAY_WORK": "1", "SHIFT": "1"}) +
			// NIKs of the staging absent from the snapshot: every non-NULL staging column is new.
			" ZCMP0003(Stg Tiga)[MPAR_DAY_WORK:>10][MPAR_CUTI:>0][MPAR_SHIFT:>0] ZCMP0004(Stg Empat)[MPAR_DAY_WORK:>5][MPAR_CUTI:>0][MPAR_SHIFT:>0]" +
			" ZCMP0005(Stg Lima)[MPAR_DAY_WORK:>5][MPAR_CUTI:>0][MPAR_SHIFT:>0]",
		payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_DIVISION_MISMATCH: "ZCMP0003(Stg Tiga)@JAKARTA ZCMP0006(Cmp Enam)@JAKARTA",
		payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_DERIVED_DIFF:      "ZCMP0001(Cmp Satu)[MPAR_SHIFT:3>2]",
	}
	for i, g := range r.GetGroups() {
		if int(g.GetCategory()) != i+1 {
			t.Fatalf("group %d category %v", i, g.GetCategory())
		}
		if got := render(g); got != want[g.GetCategory()] || int(g.GetCount()) != len(g.GetItems()) || g.GetTruncated() {
			t.Errorf("%v:\n got %s (count %d)\nwant %s", g.GetCategory(), got, g.GetCount(), want[g.GetCategory()])
		}
	}

	// userRW (SOLO only) does not see JAKARTA staging/master: no mismatch with a division outside its scope, and 0003 stays NEW.
	r, err = h.CompareAttendance(rw, &payrollv1.CompareAttendanceRequest{CompanyId: 1, Yymm: cmpYM, Division: "SOLO"})
	calls++
	if err != nil || r.GetGroups()[3].GetCount() != 0 || r.GetGroups()[0].GetCount() != 3 || r.GetGroups()[1].GetCount() != 2 {
		t.Fatalf("userRW compare: %v %v", r, err)
	}
	// Outside the scope: refused before reading.
	if _, err = h.CompareAttendance(jk, &payrollv1.CompareAttendanceRequest{CompanyId: 1, Yymm: cmpYM, Division: "SOLO"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("userJkt SOLO: %v", err)
	}

	// No snapshot = no CHANGED (and no DERIVED_DIFF), snapshot_id 0.
	r, err = h.CompareAttendance(rw, &payrollv1.CompareAttendanceRequest{CompanyId: 1, Yymm: cmpYMNoSnap, Division: "SOLO"})
	calls++
	if err != nil || r.GetSnapshotId() != 0 || r.GetGroups()[2].GetCount() != 0 || r.GetGroups()[4].GetCount() != 0 || len(r.GetGroups()[2].GetItems()) != 0 {
		t.Fatalf("no snapshot: %v %v", r, err)
	}

	// 2001 new NIKs: full count, 2000 items (ascending NIK), truncated.
	r, err = h.CompareAttendance(rw, &payrollv1.CompareAttendanceRequest{CompanyId: 1, Yymm: cmpYMBig, Division: "SOLO"})
	calls++
	if err != nil {
		t.Fatal(err)
	}
	if g := r.GetGroups()[0]; g.GetCount() != 2001 || !g.GetTruncated() || len(g.GetItems()) != 2000 || g.GetItems()[0].GetNik() != "ZCMPB00001" ||
		g.GetItems()[1999].GetNik() != "ZCMPB02000" {
		t.Fatalf("big: count %d truncated %v items %d", g.GetCount(), g.GetTruncated(), len(g.GetItems()))
	}
	if g := r.GetGroups()[1]; g.GetCount() != 3 || g.GetTruncated() { // all three active SOLO masters are missing in this period
		t.Fatalf("big missing: %v", render(g))
	}

	// Read only; one audit row per successful call, counts only.
	if after := fingerprint(); after != before {
		t.Fatalf("data changed:\n before %s\n after  %s", before, after)
	}
	var n, pii int
	if err = ownDB.QueryRow(`SELECT count(*), count(*) FILTER (WHERE (coalesce(pal_after::text,'') || coalesce(pal_entity_key,'')) ~* '(ZCMP|Cmp |Stg |Snap )')
	  FROM payroll.pyr_audit_log WHERE pal_action='ATT_COMPARE_VIEW'`).Scan(&n, &pii); err != nil || n != calls || pii != 0 {
		t.Fatalf("audit rows %d (want %d), with PII %d, %v", n, calls, pii, err)
	}
	var sample string
	if err = ownDB.QueryRow(`SELECT pal_after::text FROM payroll.pyr_audit_log WHERE pal_action='ATT_COMPARE_VIEW' ORDER BY pal_id LIMIT 1`).Scan(&sample); err != nil ||
		!strings.Contains(sample, `"jumlah": [3, 2, 5, 2, 1]`) || !strings.Contains(sample, `"baris": 13`) || strings.Contains(sample, "***") {
		t.Fatalf("audit payload %q %v", sample, err)
	}
}

package e2e

import (
	"context"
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

// T149 (D-103 (4)): ListAttSnapshots / GetAttSnapshot / ListAttSnapshotRows against PG18 as payroll_app (RLS). Snapshots:
// LEGACY SOLO (4 rows over 3 kinds), SYNC SOLO (used by two runs), LEGACY JAKARTA, and SYNC in another company.
const (
	attYYMM1 = 205801
	attYYMM2 = 205802
)

func TestAttendanceSnapshotAPI(t *testing.T) {
	var otherCo int
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('OT149','Other 149') RETURNING pco_company_id`).Scan(&otherCo); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, otherCo); err != nil {
		t.Fatal(err)
	}
	snap := func(company int, yymm int, div, batches, sum string) int64 {
		var id int64
		if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, pas_locked, created_by)
		  VALUES ($1,$2,$3,$4::bigint[],$5,true,'creator') RETURNING pas_snapshot_id`, company, yymm, div, batches, sum).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, q := range []string{
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt) VALUES
		 (1,'ZATT0001','SOLO','Att Satu','ZATT0001'),(1,'ZATT0002','SOLO','Att Dua','ZATT0002'),(1,'ZATT0001','JAKARTA','Att Jkt','ZATT0001J')
		 ON CONFLICT (pe_company_id, pe_nik, pe_division) DO NOTHING`,
		`INSERT INTO payroll.pyr_rule_set (prs_id, prs_name, prs_effective_from, prs_status) VALUES (1,'v1',200001,'ACTIVE') ON CONFLICT DO NOTHING`,
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to, pp_status)
		 VALUES (1,` + itoa(attYYMM2) + `,'SOLO','2058-01-26','2058-02-25','OPEN')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	legacy := snap(1, attYYMM1, "SOLO", "{}", "att-legacy")
	sync := snap(1, attYYMM2, "SOLO", "{7,8}", "att-sync")
	jkt := snap(1, attYYMM1, "JAKARTA", "{}", "att-jkt")
	other := snap(otherCo, attYYMM1, "SOLO", "{9}", "att-other")
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_run WHERE pr_yymm IN (` + itoa(attYYMM1) + `,` + itoa(attYYMM2) + `)`,
			`DELETE FROM payroll.pyr_att_snapshot WHERE pas_yymm IN (` + itoa(attYYMM1) + `,` + itoa(attYYMM2) + `)`,
			`DELETE FROM payroll.pyr_period WHERE pp_yymm=` + itoa(attYYMM2),
			`DELETE FROM payroll.pyr_audit_log WHERE pal_action='ATT_SNAPSHOT_VIEW'`,
			`DELETE FROM payroll.pyr_employee WHERE pe_nik LIKE 'ZATT%'`,
			`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id=` + itoa(otherCo),
			`DELETE FROM payroll.pyr_company WHERE pco_company_id=` + itoa(otherCo),
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})
	for _, q := range []string{
		// LEGACY SOLO: REKAP x2 (one NIK no longer in the master), ADD x1, SCH x1 (nested object).
		fmt.Sprintf(`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data) VALUES
		 (%[1]d,'REKAP','ZATT0001','{"MPAR_DAY_WORK":25.50,"MPAR_CUTI":0,"MPAR_NOTE":null,"MPAR_TXT":"x"}'),
		 (%[1]d,'REKAP','ZATT0002','{"MPAR_DAY_WORK":20}'),
		 (%[1]d,'REKAP','ZATT0009','{"MPAR_DAY_WORK":1}'),
		 (%[1]d,'ADD','ZATT0001','{"MPAR_ADD":3.250000}'),
		 (%[1]d,'SCH','ZATT0001','{"SCHEDULES":{"S2":3,"S1":10}}')`, legacy),
		fmt.Sprintf(`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data, pasr_premi_fail, pasr_beras_fail) VALUES
		 (%d,'REKAP','ZATT0001','{"MPAR_DAY_WORK":24}',1,NULL)`, sync),
		fmt.Sprintf(`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data) VALUES (%d,'REKAP','ZATT0001','{"MPAR_DAY_WORK":19}')`, jkt),
		fmt.Sprintf(`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data) VALUES (%d,'REKAP','ZATT0001','{"MPAR_DAY_WORK":18}')`, other),
		// Two runs use the SYNC snapshot (the second one is SUPERSEDED-free: one ACTIVE + one DRY).
		fmt.Sprintf(`INSERT INTO payroll.pyr_run (pr_company_id, pr_yymm, pr_division, pr_pay_date, pr_rule_set_id, pr_snapshot_id, pr_status, pr_kind)
		 VALUES (1,%d,'SOLO','2058-02-26',1,%d,'ACTIVE','ENGINE'),(1,%d,'SOLO','2058-02-26',1,%d,'DRY','ENGINE')`, attYYMM2, sync, attYYMM2, sync),
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed rows: %v\n%s", err, q)
		}
	}

	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithAttendance(attendance.NewService(appDB, auditinfra.NewWriter()))
	rw, both, jk := ctxFor(t, userRW), ctxFor(t, userBoth), ctxFor(t, userJkt)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	idsOf := func(r *payrollv1.ListAttSnapshotsResponse) string {
		var s []string
		for _, x := range r.GetData() {
			s = append(s, fmt.Sprint(x.GetId()))
		}
		return strings.Join(s, ",")
	}
	ids := func(v ...int64) string {
		var s []string
		for _, x := range v {
			s = append(s, fmt.Sprint(x))
		}
		return strings.Join(s, ",")
	}
	// Nothing in the snapshot tables may change through the API: fingerprint before and after.
	fingerprint := func() string {
		var s string
		if err := ownDB.QueryRow(`SELECT (SELECT count(*) || ':' || md5(string_agg(t::text, '|' ORDER BY pas_snapshot_id)) FROM payroll.pyr_att_snapshot t)
		  || '/' || (SELECT count(*) || ':' || md5(string_agg(t::text, '|' ORDER BY pasr_snapshot_id, pasr_kind, pasr_nik)) FROM payroll.pyr_att_snapshot_row t)
		  || '/' || (SELECT count(*) FROM payroll.pyr_run)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	auditCount := func() (n int) {
		if err := ownDB.QueryRow(`SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action='ATT_SNAPSHOT_VIEW'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before, calls := fingerprint(), 0

	// List: newest id first, SOLO-only caller never sees JAKARTA; meta per snapshot.
	l, err := h.ListAttSnapshots(rw, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1})
	calls++
	if err != nil || idsOf(l) != ids(sync, legacy) {
		t.Fatalf("userRW list = %s %v", idsOf(l), err)
	}
	l, err = h.ListAttSnapshots(jk, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1})
	calls++
	if err != nil || idsOf(l) != ids(jkt) {
		t.Fatalf("userJkt list = %s %v", idsOf(l), err)
	}
	l, err = h.ListAttSnapshots(both, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1})
	calls++
	if err != nil || idsOf(l) != ids(jkt, sync, legacy) {
		t.Fatalf("userBoth list = %s %v", idsOf(l), err)
	}
	// LEGACY vs SYNC, counts per kind, runs that use it (newest first), fields.
	var gotLegacy, gotSync *payrollv1.AttSnapshot
	for _, x := range l.GetData() {
		switch x.GetId() {
		case legacy:
			gotLegacy = x
		case sync:
			gotSync = x
		}
	}
	if x := gotLegacy; x.GetSource() != "LEGACY" || x.GetRowCounts()["REKAP"] != 3 || x.GetRowCounts()["ADD"] != 1 || x.GetRowCounts()["SCH"] != 1 ||
		len(x.GetRowCounts()) != 3 || len(x.GetRunIds()) != 0 || x.GetYymm() != attYYMM1 || x.GetDivision() != "SOLO" || !x.GetLocked() ||
		x.GetChecksum() != "att-legacy" || x.GetCreatedBy() != "creator" || x.GetCreatedAt() == "" || x.GetCompanyId() != 1 {
		t.Fatalf("legacy meta %v", x)
	}
	if x := gotSync; x.GetSource() != "SYNC" || x.GetRowCounts()["REKAP"] != 1 || len(x.GetRowCounts()) != 1 || len(x.GetRunIds()) != 2 || x.GetRunIds()[0] <= x.GetRunIds()[1] {
		t.Fatalf("sync meta %v", x)
	}
	// Filters: division, yymm; pagination by cursor (keyset on id desc).
	l, err = h.ListAttSnapshots(both, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1, Division: "JAKARTA"})
	calls++
	if err != nil || idsOf(l) != ids(jkt) {
		t.Fatalf("division filter = %s %v", idsOf(l), err)
	}
	l, err = h.ListAttSnapshots(both, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1, Yymm: attYYMM1})
	calls++
	if err != nil || idsOf(l) != ids(jkt, legacy) {
		t.Fatalf("yymm filter = %s %v", idsOf(l), err)
	}
	p1, err := h.ListAttSnapshots(both, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1, Limit: 2})
	calls++
	if err != nil || idsOf(p1) != ids(jkt, sync) || p1.GetNextCursor() != fmt.Sprint(sync) {
		t.Fatalf("page 1 = %s next %q %v", idsOf(p1), p1.GetNextCursor(), err)
	}
	p2, err := h.ListAttSnapshots(both, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1, Limit: 2, Cursor: p1.GetNextCursor()})
	calls++
	if err != nil || idsOf(p2) != ids(legacy) || p2.GetNextCursor() != "" {
		t.Fatalf("page 2 = %s next %q %v", idsOf(p2), p2.GetNextCursor(), err)
	}
	// Scope: another company / a division outside the scope is refused for the list.
	if _, err = h.ListAttSnapshots(rw, &payrollv1.ListAttSnapshotsRequest{CompanyId: int32(otherCo)}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("list other company: %v", err)
	}
	if _, err = h.ListAttSnapshots(rw, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1, Division: "JAKARTA"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("list other division: %v", err)
	}

	// Detail.
	g, err := h.GetAttSnapshot(rw, &payrollv1.GetAttSnapshotRequest{Id: sync})
	calls++
	if err != nil || g.GetData().GetSource() != "SYNC" || len(g.GetData().GetRunIds()) != 2 {
		t.Fatalf("detail: %v %v", g, err)
	}

	// Outside the scope = NOT_FOUND (never FORBIDDEN, so existence does not leak), for the detail and for the rows: JAKARTA
	// snapshot by userRW, SOLO by userJkt, another company by userBoth, an unknown id. A failed call writes no audit row.
	for name, c := range map[string]struct {
		ctx context.Context
		id  int64
	}{"JAKARTA by userRW": {rw, jkt}, "SOLO by userJkt": {jk, legacy}, "other company by userBoth": {both, other}, "unknown id": {rw, 999999999}} {
		_, e1 := h.GetAttSnapshot(c.ctx, &payrollv1.GetAttSnapshotRequest{Id: c.id})
		_, e2 := h.ListAttSnapshotRows(c.ctx, &payrollv1.ListAttSnapshotRowsRequest{Id: c.id})
		if code(e1) != apperr.CodeNotFound || code(e2) != apperr.CodeNotFound {
			t.Fatalf("%s: get %v, rows %v, want NOT_FOUND", name, e1, e2)
		}
	}

	// Rows: ascending kind, NIK; name from the master, empty when the NIK left it; data as strings (numbers literal, null = "").
	r, err := h.ListAttSnapshotRows(rw, &payrollv1.ListAttSnapshotRowsRequest{Id: legacy})
	calls++
	if err != nil || len(r.GetData()) != 5 {
		t.Fatalf("rows: %v %v", r, err)
	}
	var order []string
	for _, x := range r.GetData() {
		order = append(order, x.GetKind()+":"+x.GetNik())
	}
	if got, want := strings.Join(order, " "), "ADD:ZATT0001 REKAP:ZATT0001 REKAP:ZATT0002 REKAP:ZATT0009 SCH:ZATT0001"; got != want {
		t.Fatalf("row order:\n got %s\nwant %s", got, want)
	}
	rk := r.GetData()[1]
	if rk.GetNama() != "Att Satu" || rk.GetData()["MPAR_DAY_WORK"] != "25.50" || rk.GetData()["MPAR_CUTI"] != "0" || rk.GetData()["MPAR_NOTE"] != "" ||
		rk.GetData()["MPAR_TXT"] != "x" || len(rk.GetData()) != 4 || rk.PremiFail != nil || rk.BerasFail != nil {
		t.Fatalf("REKAP row %v", rk)
	}
	if r.GetData()[0].GetData()["MPAR_ADD"] != "3.250000" {
		t.Fatalf("ADD row %v", r.GetData()[0])
	}
	if r.GetData()[3].GetNama() != "" { // ZATT0009 is not in the master
		t.Fatalf("name for a NIK outside the master = %q", r.GetData()[3].GetNama())
	}
	if r.GetData()[4].GetData()["SCHEDULES"] != `{"S1":10,"S2":3}` {
		t.Fatalf("SCH row %v", r.GetData()[4])
	}
	// The SOLO snapshot shows the SOLO name, never the JAKARTA employee of the same NIK.
	r2, e := h.ListAttSnapshotRows(both, &payrollv1.ListAttSnapshotRowsRequest{Id: jkt})
	calls++
	if e != nil || r2.GetData()[0].GetNama() != "Att Jkt" {
		t.Fatalf("jkt rows: %v %v", r2, e)
	}
	// SYNC row: derived flags present / absent.
	r3, e := h.ListAttSnapshotRows(rw, &payrollv1.ListAttSnapshotRowsRequest{Id: sync})
	calls++
	if e != nil || len(r3.GetData()) != 1 || r3.GetData()[0].PremiFail == nil || r3.GetData()[0].GetPremiFail() != 1 || r3.GetData()[0].BerasFail != nil {
		t.Fatalf("sync rows: %v %v", r3, e)
	}
	// Filters (kind, NIK exact) and cursor.
	r, err = h.ListAttSnapshotRows(rw, &payrollv1.ListAttSnapshotRowsRequest{Id: legacy, Kind: "REKAP"})
	calls++
	if err != nil || len(r.GetData()) != 3 {
		t.Fatalf("kind filter: %v %v", r, err)
	}
	r, err = h.ListAttSnapshotRows(rw, &payrollv1.ListAttSnapshotRowsRequest{Id: legacy, Nik: "ZATT0001"})
	calls++
	if err != nil || len(r.GetData()) != 3 {
		t.Fatalf("nik filter: %v %v", r, err)
	}
	r, err = h.ListAttSnapshotRows(rw, &payrollv1.ListAttSnapshotRowsRequest{Id: legacy, Kind: "SCH", Nik: "ZATT0002"})
	calls++
	if err != nil || len(r.GetData()) != 0 {
		t.Fatalf("empty filter: %v %v", r, err)
	}
	var walked []string
	cursor := ""
	for i := 0; i < 10; i++ {
		pg, e := h.ListAttSnapshotRows(rw, &payrollv1.ListAttSnapshotRowsRequest{Id: legacy, Limit: 2, Cursor: cursor})
		calls++
		if e != nil {
			t.Fatal(e)
		}
		for _, x := range pg.GetData() {
			walked = append(walked, x.GetKind()+":"+x.GetNik())
		}
		if cursor = pg.GetNextCursor(); cursor == "" {
			break
		}
	}
	if got, want := strings.Join(walked, " "), "ADD:ZATT0001 REKAP:ZATT0001 REKAP:ZATT0002 REKAP:ZATT0009 SCH:ZATT0001"; got != want {
		t.Fatalf("cursor walk:\n got %s\nwant %s", got, want)
	}
	if _, err = h.ListAttSnapshotRows(rw, &payrollv1.ListAttSnapshotRowsRequest{Id: legacy, Cursor: "garbage"}); code(err) != apperr.CodeValidation {
		t.Fatalf("bad cursor: %v", err)
	}

	// Read only: the snapshot tables and runs are byte-identical; exactly one audit row per successful call, holding the
	// kind and a count only (no NIK, no name, no filter value).
	if after := fingerprint(); after != before {
		t.Fatalf("snapshot tables changed:\n before %s\n after  %s", before, after)
	}
	if n := auditCount(); n != calls {
		t.Fatalf("audit rows = %d, want %d (one per successful call)", n, calls)
	}
	var pii int
	if err = ownDB.QueryRow(`SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action='ATT_SNAPSHOT_VIEW'
	  AND (coalesce(pal_after::text,'') || coalesce(pal_before::text,'') || coalesce(pal_entity_key,'')) ~* '(ZATT|Att Satu|Att Dua|Att Jkt|garbage)'`).Scan(&pii); err != nil || pii != 0 {
		t.Fatalf("audit holds PII: %d %v", pii, err)
	}
	var sample string
	if err = ownDB.QueryRow(`SELECT pal_after::text FROM payroll.pyr_audit_log WHERE pal_action='ATT_SNAPSHOT_VIEW' ORDER BY pal_id DESC LIMIT 1`).Scan(&sample); err != nil ||
		!strings.Contains(sample, "jenis") || !strings.Contains(sample, "baris") {
		t.Fatalf("audit payload %q %v", sample, err)
	}
}

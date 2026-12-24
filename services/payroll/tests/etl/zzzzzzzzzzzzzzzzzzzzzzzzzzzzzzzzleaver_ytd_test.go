package etl

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T195 (D-80 (4a), D-108 (b), B-YTD1 (c)): first integration test of annualNIKs → loadLeavers with the real engine and
// Commit month by month. Tax year 2045, own company LVR (a whole-division commit must not pick up other SOLO rows) and
// own rule set 45 = v1 (legacy) + TAX_V2_FROM 204501, i.e. the production shape (rule set 1 + TAX_V2_FROM 202612).
//
// Two NIK-change pairs with identical amounts, so both merge paths must give the same numbers:
//   - pair A (D-108 (2)): LV-A-OLD and LV-A-NEW have no NPWP and the same KTP: YTD merges through pe_ktp_hash.
//   - pair B (D-108 (b) revised): LV-B-OLD has a 15-digit NPWP (hash ≠ KTP), LV-B-NEW has no NPWP, same KTP and
//     pe_prev_employee_id → LV-B-OLD: merges through the chain; the KTP never raises YTD_NPWP_CONFLICT/YTD_KTP_SPLIT.
//
// OLD: T1 10.000.000/month, joined 2040, resigns 10 June 2045 (period 204506, its last tax month, D-80 (4a)).
// NEW: T1 12.000.000/month, joins 11 June 2045 (same period 204506), works through December.
// HR flips pe_sts_payroll (OLD 1 after June, NEW 2 from June): rule v1 keeps out-of-period rows (D-55 is v2 only).
//
// Hand calculation (PTKP TK 54.000.000/year, BJ 5 % capped 500.000 × months worked, D-80 (4b); layers 5 %/15 %):
//
//	OLD Jan..May  TER A 2 %   × 10.000.000 = 200.000/month              Σ 1.000.000
//	OLD Jun       true-up: bruto 60.000.000, BJ min(3.000.000, 500.000×6) = 3.000.000, PKP 3.000.000
//	              → PPh 150.000 − 1.000.000 paid = −850.000 (refund in take-home)
//	NEW Jun..Nov  TER A 4 %   × 12.000.000 = 480.000/month              Σ 2.880.000
//	NEW Dec       bruto 60.000.000 + 7 × 12.000.000 = 144.000.000, BJ min(7.200.000, 6.000.000) = 6.000.000,
//	              PKP 84.000.000 → 3.000.000 + 24.000.000 × 15 % = 6.600.000; paid 1.000.000 − 850.000 + 2.880.000
//	              = 3.030.000 → P1 3.570.000
//	Σ P1 of the year (both NIKs) = 6.600.000 = PPh setahun of the combined bruto.
const (
	lvYear    = 2045
	lvRuleSet = 45
	lvResignM = 6
)

type lvLine struct {
	yymm             int
	nik              string
	t1, p1, takeHome decimal.Decimal
	remark           string
}

func lvCleanup(t *testing.T) {
	t.Helper()
	co := `(SELECT pco_company_id FROM payroll.pyr_company WHERE pco_code='LVR')`
	for _, q := range []string{
		`UPDATE payroll.pyr_period SET pp_active_run_id = NULL WHERE pp_company_id IN ` + co,
		`DELETE FROM payroll.pyr_run WHERE pr_company_id IN ` + co,
		`DELETE FROM payroll.pyr_period WHERE pp_company_id IN ` + co,
		`DELETE FROM payroll.pyr_att_snapshot WHERE pas_company_id IN ` + co,
		`DELETE FROM payroll.pyr_attd_days WHERE pad_company_id IN ` + co,
		`DELETE FROM payroll.pyr_employee_component WHERE pec_company_id IN ` + co,
		`UPDATE payroll.pyr_employee SET pe_prev_employee_id = NULL WHERE pe_company_id IN ` + co,
		`DELETE FROM payroll.pyr_employee WHERE pe_company_id IN ` + co,
		`DELETE FROM payroll.pyr_component WHERE pc_company_id IN ` + co,
		`DELETE FROM payroll.pyr_audit_log WHERE pal_company_id IN ` + co,
		`DELETE FROM payroll.pyr_rule_constant WHERE prc_rule_set_id = 45`,
		`DELETE FROM payroll.pyr_static_value WHERE psv_rule_set_id = 45`,
		`DELETE FROM payroll.pyr_rule_set WHERE prs_id = 45`,
		`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id IN ` + co,
		`DELETE FROM payroll.pyr_company WHERE pco_code='LVR'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Errorf("cleanup leaver: %s: %v", q, err)
		}
	}
}

// lvSeed creates company LVR, rule set 45 (legacy PAYROLLSETUP rows needed here, values of IM_VS_STATIC_VALUE) and both
// pairs; returns the company id.
func lvSeed(t *testing.T) int16 {
	t.Helper()
	lvCleanup(t)
	t.Cleanup(func() { lvCleanup(t) })
	var co int16
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('LVR','Leaver YTD') RETURNING pco_company_id`).Scan(&co); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`,
		`INSERT INTO payroll.pyr_rule_set (prs_id, prs_name, prs_effective_from, prs_legacy_compat, prs_status)
		 VALUES (45, 'v1 + TAX_V2_FROM (T195)', 204501, true, 'ACTIVE')`,
		`INSERT INTO payroll.pyr_rule_constant (prc_rule_set_id, prc_company_id, prc_key, prc_value) VALUES
		   (45,$1,'DAYS_MONTH',30), (45,$1,'HOURS_MONTH',173), (45,$1,'BERAS_DAYS',25),
		   (45,$1,'KESMAX',12000000), (45,$1,'PENMAX',11086300), (45,$1,'TAX_V2_FROM',204501)`,
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_status, pc_valid_from) VALUES
		   ($1,'T001','Tunjangan','Gaji Pokok','ACTIVE',202001), ($1,'P001','Potongan','PPh 21','ACTIVE',202001)`,
		`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_level, pe_tax_id, pe_sts_payroll,
		   pe_orion_sub_acnt, pe_date_join, pe_resign_date, pe_npwp_hash, pe_ktp_hash) VALUES
		   ($1,'LV-A-OLD','SOLO','A lama','Staff','TK',2,'LV-A-OLD','2040-01-02','2045-06-10',NULL,'\x4501'),
		   ($1,'LV-A-NEW','SOLO','A baru','Staff','TK',1,'LV-A-NEW','2045-06-11',NULL,NULL,'\x4501'),
		   ($1,'LV-B-OLD','SOLO','B lama','Staff','TK',2,'LV-B-OLD','2040-01-02','2045-06-10','\x45f2','\x4502'),
		   ($1,'LV-B-NEW','SOLO','B baru','Staff','TK',1,'LV-B-NEW','2045-06-11',NULL,NULL,'\x4502')`,
		`UPDATE payroll.pyr_employee e SET pe_prev_employee_id = o.pe_id FROM payroll.pyr_employee o
		 WHERE e.pe_company_id = $1 AND o.pe_company_id = $1 AND e.pe_nik = 'LV-B-NEW' AND o.pe_nik = 'LV-B-OLD'`,
		`INSERT INTO payroll.pyr_employee_component (pec_company_id, pec_nik, pec_division, pec_component_sysid, pec_sts, pec_tax, pec_amount, pec_frz_flag)
		 SELECT $1, v.nik, 'SOLO', c.pc_sysid, 'F', v.tax, v.amt, 2
		 FROM (VALUES ('LV-A-OLD','T001',2,10000000), ('LV-B-OLD','T001',2,10000000), ('LV-A-NEW','T001',2,12000000),
		              ('LV-B-NEW','T001',2,12000000), ('LV-A-OLD','P001',0,0), ('LV-B-OLD','P001',0,0),
		              ('LV-A-NEW','P001',0,0), ('LV-B-NEW','P001',0,0)) v(nik,code,tax,amt)
		 JOIN payroll.pyr_component c ON c.pc_company_id = $1 AND c.pc_code = v.code`,
		`INSERT INTO payroll.pyr_attd_days (pad_company_id, pad_yymm, pad_division, pad_days)
		 SELECT $1, 204500 + m, 'SOLO', 26 FROM generate_series(1, 12) m`,
		`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, pas_locked)
		 SELECT $1, 204500 + m, 'SOLO', '{1}', 't195', false FROM generate_series(1, 12) m`,
		`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data)
		 SELECT s.pas_snapshot_id, 'REKAP', n, '{"MPAR_DAY_WORK":26,"MPAR_PAY_TOT":26}'::jsonb
		 FROM payroll.pyr_att_snapshot s, unnest(ARRAY['LV-A-OLD','LV-A-NEW','LV-B-OLD','LV-B-NEW']) n
		 WHERE s.pas_company_id = $1`,
	} {
		var err error
		if strings.Contains(q, "$1") {
			_, err = ownDB.Exec(q, co)
		} else {
			_, err = ownDB.Exec(q)
		}
		if err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	// PAYROLLSETUP/EMPTAX rows of the legacy dump (testdata_ruleset/IM_VS_STATIC_VALUE.psv) that this scenario touches.
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_static_value (psv_rule_set_id, psv_vs_code, psv_code, psv_name, psv_short_name, psv_field_01, psv_field_02) VALUES
	   (45,'EMPTAX','TK','Tidak Kawin','Tidak Kawin','A',NULL),
	   (45,'PAYROLLSETUP','A0','0','5400000','A','0'), (45,'PAYROLLSETUP','A2','9650001','10050000','A','2'),
	   (45,'PAYROLLSETUP','A4','11600001','12500000','A','4'),
	   (45,'PAYROLLSETUP','TK','4500000','4500000',NULL,NULL), (45,'PAYROLLSETUP','BIAYAJABATAN','5','500000',NULL,NULL),
	   (45,'PAYROLLSETUP','TARIF5','1','60000000','5','1'), (45,'PAYROLLSETUP','TARIF15','60000001','250000000','15','2'),
	   (45,'PAYROLLSETUP','TARIF25','250000001','500000000','25','3'), (45,'PAYROLLSETUP','TARIF30','500000001','5000000000','30','4'),
	   (45,'PAYROLLSETUP','TARIF35','5000000001','9000000000','35','5')`); err != nil {
		t.Fatal(err)
	}
	return co
}

func TestLeaverYTD_TrueUpAndDecemberNewNIK(t *testing.T) {
	co := lvSeed(t)
	sc, err := scope.New(co, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(t.Context(), scope.Identity{UserID: "t195-maker", Scopes: []scope.Scope{sc}})
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	svc := run.NewService(postgres.NewDBFromSQL(raw), ruleFunc, audit.NewWriter())

	warns := map[int][]run.Issue{}
	for m := 1; m <= 12; m++ {
		yymm := lvYear*100 + m
		oldSts, newSts := 1, 1
		if m <= lvResignM {
			oldSts = 2
		}
		if m >= lvResignM {
			newSts = 2
		}
		if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_sts_payroll = CASE WHEN pe_nik LIKE '%-OLD' THEN $2::smallint ELSE $3::smallint END
			WHERE pe_company_id = $1`, co, oldSts, newSts); err != nil {
			t.Fatal(err)
		}
		res, err := svc.Commit(ctx, run.CommitCommand{CompanyID: co, Division: "SOLO", YYMM: yymm, RuleSetID: lvRuleSet})
		if err != nil {
			t.Fatalf("commit %d: %v", yymm, err)
		}
		warns[m] = res.Warnings
	}

	lines := lvLines(t, co)
	byKey := map[string]lvLine{}
	for _, l := range lines {
		byKey[fmt.Sprintf("%d/%s", l.yymm, l.nik)] = l
	}
	t.Logf("slip per bulan (yymm | NIK | T1 | P1 | take_home | remark P1 tahunan):")
	for _, l := range lines {
		r := ""
		if strings.Contains(l.remark, "PPh Setahun") {
			r = l.remark
		}
		t.Logf("%d | %-8s | %s | %s | %s | %s", l.yymm, l.nik, l.t1, l.p1, l.takeHome, r)
	}

	want := func(m int, nik, p1, takeHome string) {
		t.Helper()
		l, ok := byKey[fmt.Sprintf("%d/%s", lvYear*100+m, nik)]
		if !ok {
			t.Errorf("%d %s: no slip", m, nik)
			return
		}
		if !l.p1.Equal(dec(p1)) || !l.takeHome.Equal(dec(takeHome)) {
			t.Errorf("%d %s: P1 %s take_home %s, want %s / %s (remark %q)", m, nik, l.p1, l.takeHome, p1, takeHome, l.remark)
		}
	}
	for _, pair := range []string{"A", "B"} {
		old, nw := "LV-"+pair+"-OLD", "LV-"+pair+"-NEW"
		for m := 1; m < lvResignM; m++ {
			want(m, old, "200000", "9800000")
			if _, ok := byKey[fmt.Sprintf("%d/%s", lvYear*100+m, nw)]; ok {
				t.Errorf("%s has a slip before joining (month %d)", nw, m)
			}
		}
		want(lvResignM, old, "-850000", "10850000") // restitution in the resign month
		for m := lvResignM; m < 12; m++ {
			want(m, nw, "480000", "11520000")
		}
		for m := lvResignM + 1; m <= 12; m++ {
			if _, ok := byKey[fmt.Sprintf("%d/%s", lvYear*100+m, old)]; ok {
				t.Errorf("%s has a slip after resigning (month %d)", old, m)
			}
		}
		want(12, nw, "3570000", "8430000") // December charges the combined year

		if r := byKey[fmt.Sprintf("%d/%s", lvYear*100+lvResignM, old)].remark; !strings.Contains(r, "Bruto : 60,000,000") ||
			!strings.Contains(r, "PPh Setahun : 150,000") || !strings.Contains(r, "Bulan Kerja : 6") || !strings.Contains(r, "Masa Pajak Terakhir (resign)") {
			t.Errorf("%s true-up remark: %q", old, r)
		}
		dr := byKey[fmt.Sprintf("%d/%s", lvYear*100+12, nw)].remark
		if !strings.Contains(dr, "Bruto : 144,000,000") || !strings.Contains(dr, "Biaya Jabatan : 6,000,000") ||
			!strings.Contains(dr, "PKP : 84,000,000") || !strings.Contains(dr, "PPh Setahun : 6,600,000") ||
			!strings.Contains(dr, "PPh Dibayar : 3,030,000") || !strings.Contains(dr, "Bulan Kerja : 12") {
			t.Errorf("%s December remark: %q", nw, dr)
		}
		// Σ P1 of the year over both NIKs = PPh setahun of the combined bruto (D-N4: one tax subject, one 1721-A1).
		sum := decimal.Zero
		for _, l := range lines {
			if l.nik == old || l.nik == nw {
				sum = sum.Add(l.p1)
			}
		}
		if !sum.Equal(dec("6600000")) {
			t.Errorf("pair %s: Σ P1 2045 = %s, want 6600000", pair, sum)
		}
	}

	// Merge path per pair (D-108 (b)): A through the KTP, B through the chain; neither splits nor conflicts.
	codes := func(m int, nik, code string) (run.Issue, bool) {
		for _, w := range warns[m] {
			if w.NIK == nik && w.Code == code {
				return w, true
			}
		}
		return run.Issue{}, false
	}
	for nik, via := range map[string]string{"LV-A-NEW": "lewat KTP", "LV-B-NEW": "rantai"} {
		if w, ok := codes(12, nik, run.CodeYTDNoNPWP); !ok || !strings.Contains(w.Message, via) {
			t.Errorf("Dec %s %s: %+v, want %q", nik, run.CodeYTDNoNPWP, w, via)
		}
	}
	for _, m := range []int{lvResignM, 12} {
		for _, nik := range []string{"LV-A-OLD", "LV-A-NEW", "LV-B-OLD", "LV-B-NEW"} {
			if w, ok := codes(m, nik, run.CodeYTDKTPSplit); ok {
				t.Errorf("month %d: unexpected %+v", m, w)
			}
		}
	}
}

// lvLines reads T1, P1 (with remark) and take-home per ACTIVE run and NIK of LVR 2045.
func lvLines(t *testing.T, co int16) []lvLine {
	t.Helper()
	rows, err := ownDB.Query(`SELECT r.pr_yymm, h.psh_nik,
	   COALESCE((SELECT d.psd_amount FROM payroll.pyr_salary_detail d WHERE d.psd_run_id = r.pr_id AND d.psd_nik = h.psh_nik
	              AND d.psd_type = 'Tunjangan' AND d.psd_id = 1), 0)::text,
	   COALESCE(p1.psd_amount, 0)::text, h.psh_net_pay::text, COALESCE(p1.psd_remarks, '')
	 FROM payroll.pyr_run r JOIN payroll.pyr_salary_head h ON h.psh_run_id = r.pr_id
	 LEFT JOIN payroll.pyr_salary_detail p1 ON p1.psd_run_id = r.pr_id AND p1.psd_nik = h.psh_nik AND p1.psd_type = 'Potongan' AND p1.psd_id = 1
	 WHERE r.pr_company_id = $1 AND r.pr_status = 'ACTIVE' AND r.pr_parent_run_id IS NULL AND r.pr_yymm BETWEEN 204501 AND 204512
	 ORDER BY r.pr_yymm, h.psh_nik`, co)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []lvLine
	for rows.Next() {
		var l lvLine
		var t1, p1, th string
		if err := rows.Scan(&l.yymm, &l.nik, &t1, &p1, &th, &l.remark); err != nil {
			t.Fatal(err)
		}
		l.t1, l.p1, l.takeHome = dec(t1), dec(p1), dec(th)
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

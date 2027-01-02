package etl

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/engine"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T248 (D-134 (1)): tax subject = union of identities {NPWP 16, KTP, NPWP 15} (transitive) + pe_prev_employee_id chain;
// a conflict only for two different 16-digit NPWPs or two different KTPs in one subject; T248a (D-134 (5)): the conflicting
// subject is split, the target keeps its own YTD and gets YTD_ID_CONFLICT, the run goes on. Tax year 2055, company 1
// SOLO (+ one JAKARTA placement), synthetic hashes (one byte per identity). Every placement has a January line, so YTD.Gross of
// the target names the members summed. kind = pe_npwp_kind (NULL = not backfilled, counted as 16 digits).
type unionPlacement struct {
	nik, prev string // prev = NIK whose pe_id goes into pe_prev_employee_id
	div       string // "" = SOLO
	npwp, ktp string // bytea literal or "" (NULL)
	kind      string // "15" | "16" | "" (NULL)
	amt       int
	target    bool
	wantGross string // target only
	conflict  string // target split with YTD_ID_CONFLICT: text its message must contain (wantGross = its own line)
}

var unionCases = []unionPlacement{
	// NPWP15 + KTP vs another NPWP15 with the same KTP: one subject, no conflict (different NPWP15 alone never conflicts).
	{nik: "U-1", npwp: `\x5501`, ktp: `\x5511`, kind: "15", amt: 1000, target: true, wantGross: "3000"},
	{nik: "U-1-OLD", npwp: `\x5502`, ktp: `\x5511`, kind: "15", amt: 2000},
	// the same NPWP15 without KTP on both: one subject.
	{nik: "U-2", npwp: `\x5521`, kind: "15", amt: 100, target: true, wantGross: "300"},
	{nik: "U-2-OLD", npwp: `\x5521`, kind: "15", amt: 200},
	// different KTPs, no chain: two subjects.
	{nik: "U-3", ktp: `\x5531`, amt: 10, target: true, wantGross: "10"},
	{nik: "U-3-OTHER", ktp: `\x5532`, amt: 20},
	// transitive: U-4 (KTP a) — U-4-MID (KTP a + NPWP15 n) — U-4-OLD (NPWP15 n, no KTP).
	{nik: "U-4", ktp: `\x5541`, amt: 1, target: true, wantGross: "7"},
	{nik: "U-4-MID", npwp: `\x5542`, ktp: `\x5541`, kind: "15", amt: 2},
	{nik: "U-4-OLD", npwp: `\x5542`, kind: "15", amt: 4},
	// NPWP16 equal to the KTP of a placement without NPWP (cross-column): one subject.
	{nik: "U-5", npwp: `\x5551`, ktp: `\x5551`, kind: "16", amt: 5000, target: true, wantGross: "5500"},
	{nik: "U-5-OLD", ktp: `\x5551`, amt: 500},
	// two different NPWP16 in one subject (same KTP): conflict, split.
	{nik: "U-6", npwp: `\x5561`, ktp: `\x5563`, kind: "16", amt: 1, target: true, wantGross: "1", conflict: "2 penempatan berisi 2 NPWP 16 digit berbeda;"},
	{nik: "U-6-OLD", npwp: `\x5562`, ktp: `\x5563`, kind: "16", amt: 2},
	// two different KTPs joined by the chain: conflict, split.
	{nik: "U-7", prev: "U-7-OLD", ktp: `\x5571`, amt: 1, target: true, wantGross: "1", conflict: "2 penempatan berisi 2 KTP berbeda;"},
	{nik: "U-7-OLD", ktp: `\x5572`, amt: 2},
	// two different NPWPs of unknown kind (NULL, not backfilled) with the same KTP: strict side, split; the message names the
	// members of unknown kind and the backfill (T248a (a)). After the backfill (kind 15) the subject merges again.
	{nik: "U-8", npwp: `\x5581`, ktp: `\x5583`, amt: 1, target: true, wantGross: "1",
		conflict: "2 anggota berjenis NPWP belum diketahui (dihitung 16 digit): jalankan sync backfill-npwp-kind -company 1 -apply"},
	{nik: "U-8-OLD", npwp: `\x5582`, ktp: `\x5583`, amt: 2},
	// the conflicting member sits in JAKARTA, outside the run scope (SOLO): the conflict is counted over the whole subject
	// (fn_ytd_conflicts), so the SOLO target is split and no YTD_PLACEMENT_OUT_OF_SCOPE is raised for a placement it does not sum.
	{nik: "U-9", prev: "U-9-JKT", ktp: `\x5591`, amt: 1, target: true, wantGross: "1", conflict: "2 KTP berbeda"},
	{nik: "U-9-JKT", div: "JAKARTA", ktp: `\x5592`, amt: 2},
	// a pe_prev_employee_id cycle (U-10 ↔ U-10-OLD) ends: both summed once.
	{nik: "U-10", prev: "U-10-OLD", amt: 30, target: true, wantGross: "90"},
	{nik: "U-10-OLD", prev: "U-10", amt: 60},
}

func seedTaxUnion(t *testing.T) {
	t.Helper()
	lit := func(s string) string {
		if s == "" {
			return "NULL"
		}
		return "'" + s + "'"
	}
	qs := []string{
		`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_status, pc_valid_from)
		 VALUES (1,'T001','Tunjangan','Gaji Pokok','ACTIVE',202001) ON CONFLICT (pc_company_id, pc_code) DO NOTHING`,
		`INSERT INTO payroll.pyr_period (pp_company_id, pp_yymm, pp_division, pp_date_from, pp_date_to)
		 VALUES (1,205512,'SOLO','2055-11-26','2055-12-25'), (1,205501,'SOLO','2054-12-26','2055-01-25'),
		        (1,205501,'JAKARTA','2054-12-26','2055-01-25')`,
		`INSERT INTO payroll.pyr_attd_days (pad_company_id, pad_yymm, pad_division, pad_days) VALUES (1,205512,'SOLO',26)`,
		`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, pas_locked)
		 VALUES (1,205512,'SOLO','{1}','taxunion',true)`,
		`INSERT INTO payroll.pyr_run (pr_company_id, pr_yymm, pr_division, pr_pay_date, pr_rule_set_id, pr_snapshot_id, pr_status, pr_kind)
		 VALUES (1,205501,'SOLO','2055-01-25',0,NULL,'ACTIVE','LEGACY'), (1,205501,'JAKARTA','2055-01-25',0,NULL,'ACTIVE','LEGACY')`,
	}
	for _, p := range unionCases {
		sts := 1
		if p.target {
			sts = 2
		}
		kind := "NULL"
		if p.kind != "" {
			kind = p.kind
		}
		div := p.div
		if div == "" {
			div = "SOLO"
		}
		qs = append(qs, `INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_level, pe_tax_id,
		  pe_sts_payroll, pe_orion_sub_acnt, pe_npwp_hash, pe_ktp_hash, pe_npwp_kind)
		  VALUES (1,'`+p.nik+`','`+div+`','`+p.nik+`','Staff','TK',`+strconv.Itoa(sts)+`,'`+p.nik+`',`+lit(p.npwp)+`,`+lit(p.ktp)+`,`+kind+`)`,
			`INSERT INTO payroll.pyr_salary_detail (psd_run_id, psd_nik, psd_type, psd_id, psd_amount, psd_tax, psd_tax_paid_company, psd_component_sysid)
		  SELECT r.pr_id, '`+p.nik+`', 'Tunjangan', 1, `+strconv.Itoa(p.amt)+`, 2, 'N', c.pc_sysid
		  FROM payroll.pyr_run r JOIN payroll.pyr_component c ON c.pc_company_id = 1 AND c.pc_code = 'T001'
		  WHERE r.pr_company_id = 1 AND r.pr_yymm = 205501 AND r.pr_division = '`+div+`' AND r.pr_status = 'ACTIVE'`)
		if p.target {
			qs = append(qs, `INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data)
			  SELECT s.pas_snapshot_id, 'REKAP', '`+p.nik+`', '{"MPAR_DAY_WORK":26,"MPAR_PAY_TOT":26}'::jsonb
			  FROM payroll.pyr_att_snapshot s WHERE s.pas_company_id = 1 AND s.pas_division = 'SOLO' AND s.pas_yymm = 205512`)
		}
	}
	for _, p := range unionCases { // after every insert: prev may name a later placement
		if p.prev != "" {
			qs = append(qs, `UPDATE payroll.pyr_employee e SET pe_prev_employee_id = o.pe_id FROM payroll.pyr_employee o
			  WHERE e.pe_company_id = 1 AND o.pe_company_id = 1 AND e.pe_nik = '`+p.nik+`' AND o.pe_nik = '`+p.prev+`'`)
		}
	}
	for _, q := range qs {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
}

func TestRunLoader_YTDIdentityUnion(t *testing.T) {
	ctx := context.Background()
	seedTaxUnion(t)
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	app := postgres.NewDBFromSQL(raw)
	load := func(niks ...string) (map[string]engine.Input, map[string]run.Issue, error) {
		var res run.Result
		err := app.ScopedTx(asScopes(t, "SOLO"), func(tx *sql.Tx) error {
			var lerr error
			res, lerr = run.NewLoader().Load(ctx, tx, run.Query{CompanyID: 1, Division: "SOLO", YYMM: 205512, NIKs: niks},
				run.Rules{Set: stubRules{true}, Subsidy: func(string) engine.Subsidy { return engine.Subsidy{} }})
			return lerr
		})
		ins := map[string]engine.Input{}
		for _, in := range res.Inputs {
			ins[in.Emp.NIK] = in
		}
		conflicts := map[string]run.Issue{}
		for _, w := range res.Warnings {
			if w.Code == run.CodeYTDIDConflict {
				conflicts[w.NIK] = w
			}
			if w.Code == run.CodeYTDOutOfScope {
				t.Errorf("unexpected %+v", w)
			}
		}
		return ins, conflicts, err
	}
	var targets []string
	for _, p := range unionCases {
		if p.target {
			targets = append(targets, p.nik)
		}
	}
	// one run over every target, conflicts included: D-134 (5) never fails the run for them
	ins, conflicts, err := load(targets...)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range unionCases {
		if !p.target {
			continue
		}
		if g := ins[p.nik].YTD.Gross; !g.Equal(dec(p.wantGross)) {
			t.Errorf("%s YTD.Gross = %s, want %s", p.nik, g, p.wantGross)
		}
		w, ok := conflicts[p.nik]
		if ok != (p.conflict != "") || !strings.Contains(w.Message, p.conflict) {
			t.Errorf("%s YTD_ID_CONFLICT = %+v, want %q", p.nik, w, p.conflict)
		}
		if p.conflict != "" && p.nik != "U-8" && strings.Contains(w.Message, "backfill") {
			t.Errorf("%s: backfill hint without members of unknown kind: %s", p.nik, w.Message)
		}
	}

	// T248a (d): the backfill writes kind 15 on the two old-format NPWPs of U-8; the conflict is gone and the subject merges.
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_employee SET pe_npwp_kind = 15 WHERE pe_company_id = 1 AND pe_nik IN ('U-8','U-8-OLD')`); err != nil {
		t.Fatal(err)
	}
	ins, conflicts, err = load("U-8")
	if err != nil {
		t.Fatal(err)
	}
	if g := ins["U-8"].YTD.Gross; !g.Equal(dec("3")) || len(conflicts) != 0 {
		t.Errorf("U-8 after backfill: gross %s, conflicts %+v", g, conflicts)
	}

	// the same members feed fn_ytd_members for A1/PPh annual: U-4 reaches U-4-OLD transitively, U-3 stays alone.
	var n4, n3 int
	if err := ownDB.QueryRow(`SELECT
	  (SELECT count(*) FROM payroll.fn_ytd_members(1::smallint, ARRAY(SELECT pe_id FROM payroll.pyr_employee WHERE pe_company_id=1 AND pe_nik='U-4'), 20, false)),
	  (SELECT count(*) FROM payroll.fn_ytd_members(1::smallint, ARRAY(SELECT pe_id FROM payroll.pyr_employee WHERE pe_company_id=1 AND pe_nik='U-3'), 20, false))`).
		Scan(&n4, &n3); err != nil {
		t.Fatal(err)
	}
	if n4 != 3 || n3 != 1 {
		t.Errorf("fn_ytd_members U-4 = %d (want 3), U-3 = %d (want 1)", n4, n3)
	}
}

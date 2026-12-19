package e2e

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/ruleset"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T148 (D-103 (3)): ListRuleSets / GetRuleSet against PG18 as payroll_app (RLS). Rule set 148 holds constants and components
// for the all-divisions row and the SOLO / JAKARTA overrides; another company's rows must never show.
const ruleSetT148 = 148

func TestRuleSetAPI(t *testing.T) {
	var otherCo int
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('OT148','Other 148') RETURNING pco_company_id`).Scan(&otherCo); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, otherCo); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO payroll.pyr_rule_set (prs_id, prs_name, prs_effective_from, prs_legacy_compat, prs_status, approved_by, approved_at)
		 VALUES (148,'T148 set',202701,false,'ACTIVE','approver','2027-01-02 03:04:05+00')`,
		`INSERT INTO payroll.pyr_component_master (pcm_type, pcm_id, pcm_name, pcm_serial) VALUES ('Tunjangan',9148,'T148 Gaji',1),('Potongan',9149,'T148 BPJS',2)
		 ON CONFLICT DO NOTHING`,
		// constants: A has all + SOLO override; B only all; C only SOLO; D only JAKARTA; E in another company.
		`INSERT INTO payroll.pyr_rule_constant (prc_rule_set_id, prc_company_id, prc_key, prc_value, prc_division) VALUES
		 (148,1,'T148_A',1.5,NULL),(148,1,'T148_A',2.25,'SOLO'),(148,1,'T148_B',3,NULL),(148,1,'T148_C',4.123456,'SOLO'),(148,1,'T148_D',5,'JAKARTA'),
		 (148,` + itoa(otherCo) + `,'T148_E',6,NULL)`,
		// components: T9148 all + JAKARTA override with params; P9149 only all.
		`INSERT INTO payroll.pyr_rule_component (prcp_rule_set_id, prcp_company_id, prcp_type, prcp_id, prcp_division, prcp_formula, prcp_params) VALUES
		 (148,1,'Tunjangan',9148,NULL,'FX','{}'),(148,1,'Tunjangan',9148,'JAKARTA','FX','{"z":"1","a":0.50}'),(148,1,'Potongan',9149,NULL,'FY','{"k":2}')`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_rule_component WHERE prcp_rule_set_id=148`,
			`DELETE FROM payroll.pyr_rule_constant WHERE prc_rule_set_id=148`,
			`DELETE FROM payroll.pyr_rule_set WHERE prs_id=148`,
			`DELETE FROM payroll.pyr_component_master WHERE pcm_id IN (9148,9149)`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_action='RULESET_VIEW'`,
			`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id=` + itoa(otherCo),
			`DELETE FROM payroll.pyr_company WHERE pco_company_id=` + itoa(otherCo),
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})

	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithRuleSets(ruleset.NewService(appDB, auditinfra.NewWriter()))
	rw, both, jk := ctxFor(t, userRW), ctxFor(t, userBoth), ctxFor(t, userJkt)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	consts := func(r *payrollv1.GetRuleSetResponse) string {
		var s []string
		for _, c := range r.GetConstants() {
			if !strings.HasPrefix(c.GetKey(), "T148_") {
				continue
			}
			div := c.GetDivision()
			if div == "" {
				div = "*"
			}
			s = append(s, fmt.Sprintf("%s/%s=%s/%v", c.GetKey(), div, c.GetValue(), c.GetEffective()))
		}
		sort.Strings(s)
		return strings.Join(s, " ")
	}
	comps := func(r *payrollv1.GetRuleSetResponse) string {
		var s []string
		for _, c := range r.GetComponents() {
			div := c.GetDivision()
			if div == "" {
				div = "*"
			}
			s = append(s, fmt.Sprintf("%s%d/%s/%s/%s/%v", c.GetType()[:1], c.GetId(), div, c.GetName(), c.GetParamsJson(), c.GetEffective()))
		}
		return strings.Join(s, " ")
	}

	// List: newest id first, fields, ids only (no constants); company outside the scope refused.
	l, err := h.ListRuleSets(rw, &payrollv1.ListRuleSetsRequest{CompanyId: 1})
	if err != nil || len(l.GetData()) < 2 {
		t.Fatalf("list: %v %v", l, err)
	}
	var mine *payrollv1.RuleSet // other tests leave rule sets behind: find ours, the order is checked on the whole list
	for _, x := range l.GetData() {
		if x.GetId() == ruleSetT148 {
			mine = x
		}
	}
	if mine == nil {
		t.Fatalf("rule set 148 missing: %v", l)
	}
	for i := 1; i < len(l.GetData()); i++ {
		if l.GetData()[i-1].GetId() <= l.GetData()[i].GetId() {
			t.Fatalf("list order: %v", l.GetData())
		}
	}
	if x := mine; x.GetName() != "T148 set" || x.GetEffectiveFrom() != 202701 || x.GetLegacyCompat() || x.GetStatus() != "ACTIVE" ||
		x.GetApprovedBy() != "approver" || x.GetApprovedAt() != "2027-01-02T03:04:05Z" {
		t.Fatalf("rule set fields %v", x)
	}
	if _, err = h.ListRuleSets(rw, &payrollv1.ListRuleSetsRequest{CompanyId: int32(otherCo)}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("list other company: %v", err)
	}

	// Detail without a division (company-wide caller): every row of company 1, all effective, none of the other company.
	g, err := h.GetRuleSet(both, &payrollv1.GetRuleSetRequest{Id: ruleSetT148, CompanyId: 1})
	if err != nil || g.GetData().GetId() != ruleSetT148 {
		t.Fatalf("detail: %v %v", g, err)
	}
	if got, want := consts(g), "T148_A/*=1.500000/true T148_A/SOLO=2.250000/true T148_B/*=3.000000/true T148_C/SOLO=4.123456/true T148_D/JAKARTA=5.000000/true"; got != want {
		t.Fatalf("all-division constants:\n got %s\nwant %s", got, want)
	}
	// Order = enum comp_type (Tunjangan first), id, all-divisions row first.
	if got, want := comps(g), `T9148/*/T148 Gaji/{}/true T9148/JAKARTA/T148 Gaji/{"a":0.50,"z":"1"}/true P9149/*/T148 BPJS/{"k":2}/true`; got != want {
		t.Fatalf("all-division components:\n got %s\nwant %s", got, want)
	}

	// SOLO vs all divisions: the SOLO row wins over the all-divisions row of the same key; JAKARTA rows are not shown.
	s, err := h.GetRuleSet(both, &payrollv1.GetRuleSetRequest{Id: ruleSetT148, CompanyId: 1, Division: "SOLO"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := consts(s), "T148_A/*=1.500000/false T148_A/SOLO=2.250000/true T148_B/*=3.000000/true T148_C/SOLO=4.123456/true"; got != want {
		t.Fatalf("SOLO constants:\n got %s\nwant %s", got, want)
	}
	if got, want := comps(s), `T9148/*/T148 Gaji/{}/true P9149/*/T148 BPJS/{"k":2}/true`; got != want {
		t.Fatalf("SOLO components:\n got %s\nwant %s", got, want)
	}
	j, err := h.GetRuleSet(both, &payrollv1.GetRuleSetRequest{Id: ruleSetT148, CompanyId: 1, Division: "JAKARTA"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := consts(j), "T148_A/*=1.500000/true T148_B/*=3.000000/true T148_D/JAKARTA=5.000000/true"; got != want {
		t.Fatalf("JAKARTA constants:\n got %s\nwant %s", got, want)
	}
	if got, want := comps(j), `T9148/*/T148 Gaji/{}/false T9148/JAKARTA/T148 Gaji/{"a":0.50,"z":"1"}/true P9149/*/T148 BPJS/{"k":2}/true`; got != want {
		t.Fatalf("JAKARTA components:\n got %s\nwant %s", got, want)
	}

	// RLS: a SOLO-only caller never sees the JAKARTA rows, a JAKARTA-only caller never sees the SOLO rows.
	rr, err := h.GetRuleSet(rw, &payrollv1.GetRuleSetRequest{Id: ruleSetT148, CompanyId: 1})
	if err != nil || strings.Contains(consts(rr), "JAKARTA") || strings.Contains(comps(rr), "JAKARTA") {
		t.Fatalf("userRW sees JAKARTA rows: %s | %s (%v)", consts(rr), comps(rr), err)
	}
	jj, err := h.GetRuleSet(jk, &payrollv1.GetRuleSetRequest{Id: ruleSetT148, CompanyId: 1})
	if err != nil || strings.Contains(consts(jj), "SOLO") {
		t.Fatalf("userJkt sees SOLO rows: %s (%v)", consts(jj), err)
	}

	// Refused: division outside the scope, company outside the scope, missing rule set, bad input.
	if _, err = h.GetRuleSet(rw, &payrollv1.GetRuleSetRequest{Id: ruleSetT148, CompanyId: 1, Division: "JAKARTA"}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("userRW asks JAKARTA: %v", err)
	}
	if _, err = h.GetRuleSet(both, &payrollv1.GetRuleSetRequest{Id: ruleSetT148, CompanyId: int32(otherCo)}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("other company: %v", err)
	}
	if _, err = h.GetRuleSet(both, &payrollv1.GetRuleSetRequest{Id: 999999, CompanyId: 1}); code(err) != apperr.CodeNotFound {
		t.Fatalf("missing rule set: %v", err)
	}
	if _, err = h.GetRuleSet(both, &payrollv1.GetRuleSetRequest{Id: 0, CompanyId: 1}); code(err) != apperr.CodeValidation {
		t.Fatalf("bad id: %v", err)
	}

	// Audit: one RULESET_VIEW per successful call, counts only.
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='RULESET_VIEW'`); got != "6" {
		t.Fatalf("RULESET_VIEW rows = %s, want 6", got)
	}
	if got := scalar(t, `SELECT (pal_after->>'baris')||'|'||(pal_after->>'jenis') FROM payroll.pyr_audit_log
	  WHERE pal_action='RULESET_VIEW' AND pal_entity_key='148' AND pal_after->>'jenis'='detail' ORDER BY pal_id LIMIT 1`); got != "8|detail" {
		t.Fatalf("detail audit = %s", got)
	}
}

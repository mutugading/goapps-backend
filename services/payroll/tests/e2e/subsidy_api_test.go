package e2e

import (
	"fmt"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/subsidy"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T156 (D-104 (2)(4)): ListSubsidyRules / ListSubsidyOverrides against PG18 as payroll_app (RLS). Rules are seeded with names
// "Z156 ..." so the test only looks at its own rows; another company's rule and override must never show.
const (
	permSubsidyView = "payroll.report.data.view"
	permAmountView  = "payroll.salary.amount.view"
)

func TestSubsidyAPI(t *testing.T) {
	var otherCo int
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('OT156','Other 156') RETURNING pco_company_id`).Scan(&otherCo); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, otherCo); err != nil {
		t.Fatal(err)
	}
	var comp, compOther int64
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from)
	  VALUES (1,'PSB156','Potongan','Z156 Subsidi PPh',200001) RETURNING pc_sysid`).Scan(&comp); err != nil {
		t.Fatal(err)
	}
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_component (pc_company_id, pc_code, pc_type, pc_name, pc_valid_from)
	  VALUES ($1,'PSB156','Potongan','Z156 Other',200001) RETURNING pc_sysid`, otherCo).Scan(&compOther); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_subsidy_override WHERE pso_reason LIKE 'Z156%'`,
			`DELETE FROM payroll.pyr_subsidy_rule WHERE psr_name LIKE 'Z156%'`,
			`DELETE FROM payroll.pyr_component WHERE pc_code = 'PSB156'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_action = 'SUBSIDY_VIEW'`,
			`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id=` + itoa(otherCo),
			`DELETE FROM payroll.pyr_company WHERE pco_company_id=` + itoa(otherCo),
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})
	rule := func(company int, comp int64, name string, from, to any, prio int, status, applies string) int64 {
		var id int64
		q := `INSERT INTO payroll.pyr_subsidy_rule (psr_company_id, psr_name, psr_valid_from, psr_valid_to, psr_priority, psr_basis_kind,
		  psr_basis_fallback, psr_limit_amount, psr_subsidy_kind, psr_subsidy_value, psr_target_component_sysid, psr_status, psr_applies_to,
		  created_by, approved_by, approved_at) VALUES ($1,$2,$3::int,$4::int,$5,'COMPONENTS_PERIOD','LATEST_BEFORE',10000000,'FIXED',2.5,$6,$7::text,$8,
		  'maker', CASE WHEN $7::text='ACTIVE' THEN 'checker' END, CASE WHEN $7::text='ACTIVE' THEN '2027-01-02 03:04:05+00'::timestamptz END) RETURNING psr_id`
		if err := ownDB.QueryRow(q, company, name, from, to, prio, comp, status, applies).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Priority order: r2 (10) < r1 (20, from 202601) < r3 (20, from 202701) < r4 (30); r5 belongs to another company.
	r1 := rule(1, comp, "Z156 r1", 202601, 202612, 20, "ACTIVE", "SALARY")
	r2 := rule(1, comp, "Z156 r2", 202601, nil, 10, "DRAFT", "SALARY")
	r3 := rule(1, comp, "Z156 r3", 202701, nil, 20, "ACTIVE", "THR")
	r4 := rule(1, comp, "Z156 r4", 202601, nil, 30, "RETIRED", "BONUS")
	_ = rule(otherCo, compOther, "Z156 other", 202601, nil, 1, "ACTIVE", "SALARY")
	// Arrays, condition and expr on r2.
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_subsidy_rule SET psr_divisions='{SOLO,JAKARTA}', psr_levels='{STAFF}', psr_condition_expr='EMP.x > 1',
	  psr_subsidy_kind='EXPR', psr_subsidy_value=NULL, psr_subsidy_expr='PPH*0.5', psr_basis_period_yymm=202601, psr_change_reason='uji' WHERE psr_id=$1`, r2); err != nil {
		t.Fatal(err)
	}
	ovr := func(company int, div, nik, action string, amount any, ruleID any, reason string) {
		if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_subsidy_override (pso_yymm, pso_company_id, pso_division, pso_nik, pso_rule_id, pso_action, pso_amount, pso_reason, created_by, approved_by)
		  VALUES (202701,$1,$2,$3,$6,$4,$5,$7,'maker','checker')`, company, div, nik, action, amount, ruleID, reason); err != nil {
			t.Fatal(err)
		}
	}
	ovr(1, "SOLO", "Z156A", "AMOUNT", 1500, r1, "Z156 a")
	ovr(1, "SOLO", "Z156B", "EXCLUDE", nil, nil, "Z156 b")
	ovr(1, "SOLO", "Z156C", "INCLUDE", nil, r2, "Z156 c")
	ovr(1, "JAKARTA", "Z156D", "AMOUNT", 2500.5, nil, "Z156 d")
	ovr(otherCo, "SOLO", "Z156E", "EXCLUDE", nil, nil, "Z156 e")

	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithSubsidy(subsidy.NewService(appDB, auditinfra.NewWriter()))
	rw, both, jk := ctxFor(t, userRW, permSubsidyView, permAmountView), ctxFor(t, userBoth, permSubsidyView, permAmountView), ctxFor(t, userJkt, permSubsidyView, permAmountView)
	noAmt := ctxFor(t, userRW, permSubsidyView)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	ids := func(v ...int64) string {
		var s []string
		for _, x := range v {
			s = append(s, fmt.Sprint(x))
		}
		return strings.Join(s, ",")
	}
	ruleIDs := func(r *payrollv1.ListSubsidyRulesResponse) string {
		var v []int64
		for _, x := range r.GetData() {
			if strings.HasPrefix(x.GetName(), "Z156 ") {
				v = append(v, x.GetId())
			}
		}
		return ids(v...)
	}
	rreq := func(mod func(*payrollv1.ListSubsidyRulesRequest)) *payrollv1.ListSubsidyRulesRequest {
		r := &payrollv1.ListSubsidyRulesRequest{CompanyId: 1}
		if mod != nil {
			mod(r)
		}
		return r
	}

	// Order: priority, then valid_from, then id; every status; other company never shows.
	l, err := h.ListSubsidyRules(rw, rreq(nil))
	if err != nil || ruleIDs(l) != ids(r2, r1, r3, r4) {
		t.Fatalf("order = %s %v", ruleIDs(l), err)
	}
	// Filters: status, applies_to, yymm (valid in that period).
	for name, c := range map[string]struct {
		mod  func(*payrollv1.ListSubsidyRulesRequest)
		want string
	}{
		"status":    {func(r *payrollv1.ListSubsidyRulesRequest) { r.Status = "ACTIVE" }, ids(r1, r3)},
		"draft":     {func(r *payrollv1.ListSubsidyRulesRequest) { r.Status = "DRAFT" }, ids(r2)},
		"applies":   {func(r *payrollv1.ListSubsidyRulesRequest) { r.AppliesTo = "THR" }, ids(r3)},
		"salary":    {func(r *payrollv1.ListSubsidyRulesRequest) { r.AppliesTo = "SALARY" }, ids(r2, r1)},
		"yymm 2603": {func(r *payrollv1.ListSubsidyRulesRequest) { r.Yymm = 202603 }, ids(r2, r1, r4)},
		"yymm 2701": {func(r *payrollv1.ListSubsidyRulesRequest) { r.Yymm = 202701 }, ids(r2, r3, r4)},
		"yymm 2512": {func(r *payrollv1.ListSubsidyRulesRequest) { r.Yymm = 202512 }, ""},
		"combined":  {func(r *payrollv1.ListSubsidyRulesRequest) { r.Status = "ACTIVE"; r.Yymm = 202701 }, ids(r3)},
	} {
		if l, err = h.ListSubsidyRules(rw, rreq(c.mod)); err != nil || ruleIDs(l) != c.want {
			t.Fatalf("filter %s = %s %v", name, ruleIDs(l), err)
		}
	}
	// Fields: arrays as lists, expressions as text, component name from pyr_component, approval.
	l, _ = h.ListSubsidyRules(rw, rreq(func(r *payrollv1.ListSubsidyRulesRequest) { r.Status = "DRAFT" }))
	x := l.GetData()[0]
	if strings.Join(x.GetDivisions(), ",") != "SOLO,JAKARTA" || strings.Join(x.GetLevels(), ",") != "STAFF" || len(x.GetDepts()) != 0 || len(x.GetEmploymentStatus()) != 0 ||
		x.GetConditionExpr() != "EMP.x > 1" || x.GetSubsidyExpr() != "PPH*0.5" || x.GetSubsidyKind() != "EXPR" || x.GetSubsidyValue() != "" ||
		x.GetTargetComponentName() != "Z156 Subsidi PPh" || x.GetTargetComponentSysid() != comp || x.GetBasisPeriodYymm() != 202601 ||
		x.GetValidTo() != 0 || x.GetApprovedBy() != "" || x.GetApprovedAt() != "" || x.GetChangeReason() != "uji" || x.GetCreatedBy() != "maker" ||
		x.GetLimitAmount() != "10000000.00" || x.GetBasisFallback() != "LATEST_BEFORE" || x.GetAppliesTo() != "SALARY" {
		t.Fatalf("draft rule fields %v", x)
	}
	l, _ = h.ListSubsidyRules(rw, rreq(func(r *payrollv1.ListSubsidyRulesRequest) { r.Status = "ACTIVE"; r.AppliesTo = "SALARY" }))
	if x = l.GetData()[0]; x.GetId() != r1 || x.GetApprovedBy() != "checker" || x.GetApprovedAt() != "2027-01-02T03:04:05Z" || x.GetValidTo() != 202612 || x.GetSubsidyValue() != "2.500000" {
		t.Fatalf("active rule fields %v", x)
	}
	// Mask without salary.amount.view: nominals "***", unset stays empty, expressions stay text.
	l, err = h.ListSubsidyRules(noAmt, rreq(nil))
	if err != nil || ruleIDs(l) != ids(r2, r1, r3, r4) {
		t.Fatalf("masked list: %v", err)
	}
	for _, x := range l.GetData() {
		if !strings.HasPrefix(x.GetName(), "Z156 ") {
			continue
		}
		wantVal := "***"
		if x.GetId() == r2 {
			wantVal = ""
		}
		if x.GetLimitAmount() != "***" || x.GetSubsidyValue() != wantVal {
			t.Fatalf("mask rule %d: limit=%q value=%q", x.GetId(), x.GetLimitAmount(), x.GetSubsidyValue())
		}
		if x.GetId() == r2 && x.GetSubsidyExpr() != "PPH*0.5" {
			t.Fatalf("expr must stay readable: %q", x.GetSubsidyExpr())
		}
	}
	// A SOLO-only caller still lists company rules (company-scoped).
	if l, err = h.ListSubsidyRules(jk, rreq(nil)); err != nil || ruleIDs(l) != ids(r2, r1, r3, r4) {
		t.Fatalf("jkt rules: %s %v", ruleIDs(l), err)
	}

	// Overrides.
	oreq := func(mod func(*payrollv1.ListSubsidyOverridesRequest)) *payrollv1.ListSubsidyOverridesRequest {
		r := &payrollv1.ListSubsidyOverridesRequest{CompanyId: 1, Yymm: 202701}
		if mod != nil {
			mod(r)
		}
		return r
	}
	niks := func(r *payrollv1.ListSubsidyOverridesResponse) string {
		var s []string
		for _, x := range r.GetData() {
			s = append(s, x.GetDivision()+"/"+x.GetNik())
		}
		return strings.Join(s, ",")
	}
	// Per division: userRW sees SOLO only (RLS), userJkt JAKARTA only, userBoth both, ascending (division, nik).
	o, err := h.ListSubsidyOverrides(rw, oreq(nil))
	if err != nil || niks(o) != "SOLO/Z156A,SOLO/Z156B,SOLO/Z156C" {
		t.Fatalf("userRW overrides = %s %v", niks(o), err)
	}
	if o, err = h.ListSubsidyOverrides(jk, oreq(nil)); err != nil || niks(o) != "JAKARTA/Z156D" {
		t.Fatalf("userJkt overrides = %s %v", niks(o), err)
	}
	if o, err = h.ListSubsidyOverrides(both, oreq(nil)); err != nil || niks(o) != "JAKARTA/Z156D,SOLO/Z156A,SOLO/Z156B,SOLO/Z156C" {
		t.Fatalf("userBoth overrides = %s %v", niks(o), err)
	}
	if o, err = h.ListSubsidyOverrides(both, oreq(func(r *payrollv1.ListSubsidyOverridesRequest) { r.Division = "SOLO" })); err != nil || niks(o) != "SOLO/Z156A,SOLO/Z156B,SOLO/Z156C" {
		t.Fatalf("division filter = %s %v", niks(o), err)
	}
	if o, err = h.ListSubsidyOverrides(rw, oreq(func(r *payrollv1.ListSubsidyOverridesRequest) { r.Nik = "Z156B" })); err != nil || niks(o) != "SOLO/Z156B" {
		t.Fatalf("nik filter = %s %v", niks(o), err)
	}
	if o, err = h.ListSubsidyOverrides(rw, oreq(func(r *payrollv1.ListSubsidyOverridesRequest) { r.Yymm = 202702 })); err != nil || len(o.GetData()) != 0 {
		t.Fatalf("other period = %s %v", niks(o), err)
	}
	// Fields: rule name, amount only for AMOUNT, approval.
	o, _ = h.ListSubsidyOverrides(rw, oreq(nil))
	a, b, c := o.GetData()[0], o.GetData()[1], o.GetData()[2]
	if a.GetAction() != "AMOUNT" || a.GetAmount() != "1500.00" || a.GetRuleId() != r1 || a.GetRuleName() != "Z156 r1" || a.GetReason() != "Z156 a" ||
		a.GetCreatedBy() != "maker" || a.GetApprovedBy() != "checker" || a.GetYymm() != 202701 || a.GetCompanyId() != 1 {
		t.Fatalf("override A %v", a)
	}
	if b.GetAction() != "EXCLUDE" || b.GetAmount() != "" || b.GetRuleId() != 0 || b.GetRuleName() != "" || c.GetRuleName() != "Z156 r2" || c.GetAmount() != "" {
		t.Fatalf("override B/C %v %v", b, c)
	}
	// Mask: amount "***" without salary.amount.view, empty amount stays empty.
	if o, err = h.ListSubsidyOverrides(noAmt, oreq(nil)); err != nil || o.GetData()[0].GetAmount() != "***" || o.GetData()[1].GetAmount() != "" {
		t.Fatalf("masked override: %v %v", o, err)
	}
	// Cursor.
	o, err = h.ListSubsidyOverrides(both, oreq(func(r *payrollv1.ListSubsidyOverridesRequest) { r.Limit = 2 }))
	if err != nil || niks(o) != "JAKARTA/Z156D,SOLO/Z156A" || o.GetNextCursor() != "SOLO|Z156A" {
		t.Fatalf("page 1 = %s next=%q %v", niks(o), o.GetNextCursor(), err)
	}
	o, err = h.ListSubsidyOverrides(both, oreq(func(r *payrollv1.ListSubsidyOverridesRequest) { r.Limit = 2; r.Cursor = o.GetNextCursor() }))
	if err != nil || niks(o) != "SOLO/Z156B,SOLO/Z156C" || o.GetNextCursor() != "" {
		t.Fatalf("page 2 = %s next=%q %v", niks(o), o.GetNextCursor(), err)
	}
	// Scope: other company and a division outside the caller's scope are refused.
	if _, err = h.ListSubsidyRules(rw, &payrollv1.ListSubsidyRulesRequest{CompanyId: int32(otherCo)}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("rules other company: %v", err)
	}
	if _, err = h.ListSubsidyOverrides(rw, &payrollv1.ListSubsidyOverridesRequest{CompanyId: int32(otherCo), Yymm: 202701}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("overrides other company: %v", err)
	}
	if _, err = h.ListSubsidyOverrides(jk, oreq(func(r *payrollv1.ListSubsidyOverridesRequest) { r.Division = "SOLO" })); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt asks SOLO: %v", err)
	}
	// Validation.
	if _, err = h.ListSubsidyOverrides(rw, oreq(func(r *payrollv1.ListSubsidyOverridesRequest) { r.Cursor = "zz" })); code(err) != apperr.CodeValidation {
		t.Fatalf("bad cursor: %v", err)
	}
	if _, err = h.ListSubsidyRules(rw, rreq(func(r *payrollv1.ListSubsidyRulesRequest) { r.Status = "NOPE" })); code(err) != apperr.CodeValidation {
		t.Fatalf("bad status: %v", err)
	}
	// Audit: one SUBSIDY_VIEW row per successful call, kind and count only.
	var n int
	if err = ownDB.QueryRow(`SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action='SUBSIDY_VIEW' AND pal_after ? 'jenis' AND pal_after ? 'baris'`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("audit rows %d %v", n, err)
	}
	var leak int
	if err = ownDB.QueryRow(`SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action='SUBSIDY_VIEW' AND pal_after::text LIKE '%Z156%'`).Scan(&leak); err != nil || leak != 0 {
		t.Fatalf("audit leaks names/NIK: %d %v", leak, err)
	}
}

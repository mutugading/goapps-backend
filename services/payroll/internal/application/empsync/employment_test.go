package empsync

import (
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
)

func rules(mb ...string) *CostGroupRules {
	r := &CostGroupRules{MBDepts: map[string]bool{}}
	for _, d := range mb {
		r.MBDepts[DeptKey(etl.DivSolo, d)] = true
	}
	return r
}

func hrisWithStatus(code string) etl.HRISEmpRow {
	h := hrisRow("MGTSLO1", "A1")
	h.EmpStatus = code
	return h
}

func TestMapEmpStatus(t *testing.T) {
	for _, tt := range []struct {
		code, want string
		ok         bool
	}{
		{"01", EmpPermanent, true}, {" 02 ", EmpContract, true},
		{"00", "", false}, {"", "", false}, {"03", "", false}, {"05", "", false},
	} {
		if got, ok := mapEmpStatus(tt.code); got != tt.want || ok != tt.ok {
			t.Errorf("mapEmpStatus(%q) = %q,%v want %q,%v", tt.code, got, ok, tt.want, tt.ok)
		}
	}
}

func TestBuildPlanWith_CostGroupDerivation(t *testing.T) {
	for _, tt := range []struct {
		name, code, dept, wantStatus, wantGroup string
	}{
		{"permanent MGT", "01", "D1", EmpPermanent, CostGroupMGT},
		{"permanent MB dept", "01", "MB", EmpPermanent, CostGroupMB},
		{"contract wins over MB dept", "02", "MB", EmpContract, CostGroupContract},
		{"contract other dept", "02", "D1", EmpContract, CostGroupContract},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cur := curEmp(1, "MGTSLO1", "A1")
			cur.DeptID = tt.dept
			h := hrisWithStatus(tt.code)
			h.DeptID = tt.dept
			ch := changes(BuildPlanWith([]etl.HRISEmpRow{h}, []CurrentEmp{cur}, rules("MB")), 1)
			if ch[FieldEmploymentStatus].New != tt.wantStatus || ch[FieldCostGroup].New != tt.wantGroup {
				t.Fatalf("got status %+v group %+v, want %s/%s", ch[FieldEmploymentStatus], ch[FieldCostGroup], tt.wantStatus, tt.wantGroup)
			}
		})
	}
}

func TestBuildPlanWith_NoChangeWhenAlreadyDerived(t *testing.T) {
	cur := curEmp(1, "MGTSLO1", "A1")
	cur.EmploymentStatus, cur.CostGroup = EmpContract, CostGroupContract
	p := BuildPlanWith([]etl.HRISEmpRow{hrisWithStatus("02")}, []CurrentEmp{cur}, rules("MB"))
	if len(p.Updates) != 0 || len(p.Report) != 0 {
		t.Fatalf("already derived: %+v %+v", p.Updates, p.Report)
	}
}

func TestBuildPlanWith_UnknownStatusReportedNotGuessed(t *testing.T) {
	for _, code := range []string{"03", "04", "05", "99"} {
		cur := curEmp(1, "MGTSLO1", "A1")
		cur.EmploymentStatus, cur.CostGroup = EmpPermanent, CostGroupMGT
		p := BuildPlanWith([]etl.HRISEmpRow{hrisWithStatus(code)}, []CurrentEmp{cur}, rules("MB"))
		if len(changes(p, 1)) != 0 || !hasItem(p, CatEmpStatusUnknown, "A1", FieldEmploymentStatus) {
			t.Fatalf("code %s must be reported and change nothing: %+v %+v", code, p.Updates, p.Report)
		}
	}
}

func TestBuildPlanWith_ResignCodeKeepsGroup(t *testing.T) {
	cur := curEmp(1, "MGTSLO1", "A1")
	cur.EmploymentStatus, cur.CostGroup = EmpContract, CostGroupContract
	p := BuildPlanWith([]etl.HRISEmpRow{hrisWithStatus("00")}, []CurrentEmp{cur}, rules("MB"))
	if len(changes(p, 1)) != 0 || len(p.Report) != 0 {
		t.Fatalf("resign code must change nothing: %+v %+v", p.Updates, p.Report)
	}
}

func TestBuildPlanWith_ResignedEmployeeKeepsCostGroup(t *testing.T) {
	cur := curEmp(1, "MGTSLO1", "A1")
	cur.ResignDate = "2026-06-30"
	cur.EmploymentStatus, cur.CostGroup = EmpPermanent, CostGroupMGT
	h := hrisWithStatus("02")
	h.ResignDate = day("2026-06-30")
	ch := changes(BuildPlanWith([]etl.HRISEmpRow{h}, []CurrentEmp{cur}, rules("MB")), 1)
	if _, ok := ch[FieldCostGroup]; ok {
		t.Fatalf("resigned employee must keep cost group: %+v", ch)
	}
	if ch[FieldEmploymentStatus].New != EmpContract {
		t.Fatalf("work status still follows HRIS: %+v", ch)
	}
}

func TestBuildPlanWith_NilRulesLeavesCostGroup(t *testing.T) {
	ch := changes(BuildPlan([]etl.HRISEmpRow{hrisWithStatus("02")}, []CurrentEmp{curEmp(1, "MGTSLO1", "A1")}), 1)
	if _, ok := ch[FieldCostGroup]; ok {
		t.Fatalf("nil rules: cost group untouched: %+v", ch)
	}
	if ch[FieldEmploymentStatus].New != EmpContract {
		t.Fatalf("work status still synced: %+v", ch)
	}
}

func TestBuildPlanWith_DraftGetsStatusAndGroup(t *testing.T) {
	h := hrisWithStatus("02")
	h.DeptID = "MB"
	p := BuildPlanWith([]etl.HRISEmpRow{h}, nil, rules("MB"))
	if len(p.Creates) != 1 || p.Creates[0].EmploymentStatus != EmpContract || p.Creates[0].CostGroup != CostGroupContract {
		t.Fatalf("draft: %+v", p.Creates)
	}
}

// A draft has no department yet (D-109 (7): dept belongs to payroll), so a Permanent draft is not forced to MGT.
func TestBuildPlanWith_PermanentDraftWithoutDeptKeepsGroupEmpty(t *testing.T) {
	p := BuildPlanWith([]etl.HRISEmpRow{hrisWithStatus("01")}, nil, rules("MB"))
	if len(p.Creates) != 1 || p.Creates[0].EmploymentStatus != EmpPermanent || p.Creates[0].CostGroup != "" {
		t.Fatalf("permanent draft: %+v", p.Creates)
	}
}

func TestBuildPlanWith_PermanentWithoutDeptKeepsExistingGroup(t *testing.T) {
	cur := curEmp(1, "MGTSLO1", "A1")
	cur.DeptID, cur.CostGroup, cur.EmploymentStatus = "", CostGroupMB, EmpPermanent
	h := hrisWithStatus("01")
	h.DeptID = ""
	if ch := changes(BuildPlanWith([]etl.HRISEmpRow{h}, []CurrentEmp{cur}, rules("MB")), 1); len(ch) != 0 {
		t.Fatalf("no dept: existing MB must stay: %+v", ch)
	}
}

func TestBuildPlanWith_UnknownCodeKeepsExistingStatusAndGroup(t *testing.T) {
	cur := curEmp(1, "MGTSLO1", "A1")
	cur.EmploymentStatus, cur.CostGroup = EmpPermanent, CostGroupMGT
	p := BuildPlanWith([]etl.HRISEmpRow{hrisWithStatus("05")}, []CurrentEmp{cur}, rules("MB"))
	if len(changes(p, 1)) != 0 || !hasItem(p, CatEmpStatusUnknown, "A1", FieldEmploymentStatus) {
		t.Fatalf("status 05 over an existing PERMANENT: %+v %+v", p.Updates, p.Report)
	}
}

func TestBuildPlanWith_HRISResignDateFreezesGroupInSameRun(t *testing.T) {
	cur := curEmp(1, "MGTSLO1", "A1")
	cur.EmploymentStatus, cur.CostGroup = EmpPermanent, CostGroupMGT // payroll has no resign date yet
	h := hrisWithStatus("02")
	h.ResignDate = day("2026-12-01")
	ch := changes(BuildPlanWith([]etl.HRISEmpRow{h}, []CurrentEmp{cur}, rules("MB")), 1)
	if _, ok := ch[FieldCostGroup]; ok {
		t.Fatalf("resign date arriving in the same run must not move the cost group: %+v", ch)
	}
}

func TestBuildPlanWith_EmptyMBListWarns(t *testing.T) {
	p := BuildPlanWith([]etl.HRISEmpRow{hrisWithStatus("01")}, []CurrentEmp{curEmp(1, "MGTSLO1", "A1")}, &CostGroupRules{MBDepts: map[string]bool{}})
	if p.Counts()[CatMBListEmpty] != 1 {
		t.Fatalf("empty MB list must be reported once: %+v", p.Report)
	}
	if q := BuildPlan([]etl.HRISEmpRow{hrisWithStatus("01")}, []CurrentEmp{curEmp(1, "MGTSLO1", "A1")}); q.Counts()[CatMBListEmpty] != 0 {
		t.Fatal("nil rules: no warning")
	}
}

func TestDeptKey_CaseAndPaddingInsensitive(t *testing.T) {
	if DeptKey("solo", " mb ") != DeptKey("SOLO", "MB") || DeptKey("SOLO", "MB") == DeptKey("JAKARTA", "MB") {
		t.Fatal("DeptKey must ignore case/padding and keep divisions apart")
	}
}

func TestBuildPlanWith_MBListIsPerDivision(t *testing.T) {
	cur := curEmp(1, "MGTSLO1", "A1")
	cur.Division, cur.DeptID = etl.DivJakarta, "MB"
	h := hrisWithStatus("01")
	h.Division, h.DeptID = etl.DivJakarta, "MB"
	ch := changes(BuildPlanWith([]etl.HRISEmpRow{h}, []CurrentEmp{cur}, rules("MB")), 1) // MB listed for SOLO only
	if ch[FieldCostGroup].New != CostGroupMGT {
		t.Fatalf("JAKARTA dept MB is not on the SOLO list: %+v", ch)
	}
}

func TestPrepare_CostGroupFitsColumn(t *testing.T) {
	if tooLong(FieldCostGroup, CostGroupContract) != "" || tooLong(FieldEmploymentStatus, EmpPermanent) != "" {
		t.Fatal("derived values must fit varchar(15)")
	}
}

// Seed of migration 20261217100000 does not run in a new environment (company created after migrate): an empty list must
// never turn Permanent MB employees into MGT, while Contract (status only) is still derived.
func TestBuildPlanWith_EmptyMBListDoesNotGuessMGT(t *testing.T) {
	empty := &CostGroupRules{MBDepts: map[string]bool{}}
	perm := changes(BuildPlanWith([]etl.HRISEmpRow{hrisWithStatus("01")}, []CurrentEmp{curEmp(1, "MGTSLO1", "A1")}, empty), 1)
	if _, ok := perm[FieldCostGroup]; ok || perm[FieldEmploymentStatus].New != EmpPermanent {
		t.Fatalf("permanent with empty MB list: group untouched, status synced: %+v", perm)
	}
	con := changes(BuildPlanWith([]etl.HRISEmpRow{hrisWithStatus("02")}, []CurrentEmp{curEmp(1, "MGTSLO1", "A1")}, empty), 1)
	if con[FieldCostGroup].New != CostGroupContract {
		t.Fatalf("contract still derived: %+v", con)
	}
}

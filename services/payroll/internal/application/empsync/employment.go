package empsync

import (
	"fmt"
	"strings"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
)

// Work status values of pe_employment_status written by the sync (D-133 (1)).
const (
	EmpPermanent = "PERMANENT"
	EmpContract  = "CONTRACT"

	// Cost groups (pe_cost_group, 11§4): the GL setup is keyed on them.
	CostGroupMGT      = "MGT"
	CostGroupMB       = "MB"
	CostGroupContract = "CONTRACT"

	// HRIS MGTHRIS.HM_EMP_STATUS codes.
	hrisEmpResign    = "00"
	hrisEmpPermanent = "01"
	hrisEmpContract  = "02"
)

// CostGroupRules holds the GoApps-managed department list of cost group MB (pyr_dept_cost_group, D-133 (2)).
// Keys are DeptKey(division, dept_id). A nil *CostGroupRules never derives a cost group.
type CostGroupRules struct{ MBDepts map[string]bool }

// DeptKey is the lookup key of one department within one division (case and padding do not matter).
func DeptKey(division, dept string) string {
	return strings.ToUpper(strings.TrimSpace(division)) + "|" + strings.ToUpper(strings.TrimSpace(dept))
}

// costGroup derives pe_cost_group: CONTRACT when the work status is Contract, MB when the department is on the MB
// list, else MGT. "" = not derivable (rules nil, unknown work status, or a Permanent employee without department),
// so nothing is overwritten.
func (r *CostGroupRules) costGroup(status, division, dept string) string {
	if r == nil || (status != EmpPermanent && status != EmpContract) {
		return ""
	}
	if status == EmpContract {
		return CostGroupContract
	}
	if len(r.MBDepts) == 0 {
		return "" // list not seeded (new environment): MB vs MGT is unknowable, so no guess (MB_LIST_EMPTY is reported)
	}
	if strings.TrimSpace(dept) == "" {
		return "" // MB vs MGT cannot be told without the department: leave it (GL reports GL_COSTGROUP_MISSING), never guess MGT
	}
	if r.MBDepts[DeptKey(division, dept)] {
		return CostGroupMB
	}
	return CostGroupMGT
}

// mapEmpStatus maps an HRIS status code to pe_employment_status. ok=false: no value to write (empty or the Resign
// code, which keeps the last known work status) or an unknown code (the caller reports that one).
func mapEmpStatus(code string) (status string, ok bool) {
	switch strings.TrimSpace(code) {
	case hrisEmpPermanent:
		return EmpPermanent, true
	case hrisEmpContract:
		return EmpContract, true
	}
	return "", false
}

// diffEmployment follows the HRIS work status into pe_employment_status and derives pe_cost_group from it
// (D-133 (1)). Resigned employees keep their cost group: history of closed periods must not move.
func (p *planner) diffEmployment(c *CurrentEmp, h *etl.HRISEmpRow, at reportFn) []Change {
	var ch []Change
	eff := c.EmploymentStatus
	code := strings.TrimSpace(h.EmpStatus)
	if st, ok := mapEmpStatus(code); ok {
		if st != c.EmploymentStatus {
			ch = append(ch, Change{Field: FieldEmploymentStatus, Old: c.EmploymentStatus, New: st})
		}
		eff = st
	} else if code != "" && code != hrisEmpResign {
		at(CatEmpStatusUnknown, FieldEmploymentStatus, fmt.Sprintf("kode %q (%s)", code, strings.TrimSpace(h.EmpStatusName)))
	}
	if c.ResignDate != "" || h.ResignDate != nil {
		return ch
	}
	if g := p.rules.costGroup(eff, c.Division, c.DeptID); g != "" && g != c.CostGroup {
		ch = append(ch, Change{Field: FieldCostGroup, Old: c.CostGroup, New: g})
	}
	return ch
}

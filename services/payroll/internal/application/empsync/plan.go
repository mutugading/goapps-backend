// Package empsync plans the monthly sync of the payroll employee master from MGTHRIS.HM_EMP_DATA (D-109, T182).
// Plan is pure (no I/O): it matches HRIS rows to the current pyr_employee rows, diffs the identity columns and
// classifies everything it will not change into report categories. Applying the plan is T183.
package empsync

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/etl"
)

// Payroll status values of pe_sts_payroll (legacy): 1 inactive/draft, 2 active. HRIS HMEMD_STS_PAYROLL "1" = active.
const (
	StsPayrollInactive int16 = 1
	StsPayrollActive   int16 = 2
	hrisStsActive            = "1"
)

// CurrentEmp is the current state of one pyr_employee row as T183 reads it (PII already decrypted, in memory only).
// Dates use "2006-01-02"; "" = NULL. StsBonus nil = NULL.
type CurrentEmp struct {
	ID           int64
	HRISSysID    string // pe_hris_sys_id ("" = not linked yet)
	NIK          string
	Division     string
	Name         string
	Email        string
	DeptID       string // not used until a code map exists (D-111)
	SectionID    string // not used until a code map exists (D-111)
	BirthDate    string
	JoinDate     string
	ResignDate   string
	KTP          string // PII
	NPWP         string // PII
	Bank         string
	BankAcnt     string // PII
	BankAcntName string // PII
	BankBranch   string
	StsPayroll   int16
	StsBonus     *int16

	EmploymentStatus string // pe_employment_status ('' = NULL), D-133 (1)
	CostGroup        string // pe_cost_group ('' = NULL)
}

// Field names of a Change (pyr_employee column without the pe_ prefix).
const (
	FieldHRISSysID    = "hris_sys_id"
	FieldNIK          = "nik"
	FieldName         = "nama"
	FieldEmail        = "email"
	FieldBirthDate    = "birth_date"
	FieldJoinDate     = "date_join"
	FieldResignDate   = "resign_date"
	FieldKTP          = "ktp"
	FieldNPWP         = "npwp"
	FieldBank         = "bank"
	FieldBankAcnt     = "bank_acnt"
	FieldBankAcntName = "bank_acnt_name"
	FieldBankBranch   = "bank_branch"
	FieldStsBonus     = "sts_bonus"

	FieldEmploymentStatus = "employment_status"
	FieldCostGroup        = "cost_group"
)

// piiFields are masked in JSON (reports, audit). Email and birth date are personal data too (audit deniedKeys, D-17).
var piiFields = map[string]bool{
	FieldKTP: true, FieldNPWP: true, FieldBankAcnt: true, FieldBankAcntName: true, FieldEmail: true, FieldBirthDate: true,
}

// Change is one column update. Old/New hold raw values for T183 (encryption, hash); JSON masks PII (D-17).
type Change struct {
	Field string
	Old   string
	New   string
	PII   bool
}

// Masked returns Old/New as they may be stored or reported: PII values become "***" (or "" when empty, D-17).
func (c Change) Masked() (oldVal, newVal string) {
	if c.PII {
		return mask(c.Old), mask(c.New)
	}
	return c.Old, c.New
}

// MarshalJSON never writes PII values: they become "***" (or "" when empty).
func (c Change) MarshalJSON() ([]byte, error) {
	o, n := c.Masked()
	return json.Marshal(struct {
		Field string `json:"field"`
		Old   string `json:"old"`
		New   string `json:"new"`
		PII   bool   `json:"pii,omitempty"`
	}{c.Field, o, n, c.PII})
}

func mask(s string) string {
	if s == "" {
		return ""
	}
	return "***"
}

// Update lists the changed columns of one existing employee (matched by pe_hris_sys_id or (NIK, division)).
type Update struct {
	EmpID     int64    `json:"emp_id"`
	NIK       string   `json:"nik"` // current NIK (before a FieldNIK change)
	Division  string   `json:"division"`
	HRISSysID string   `json:"hris_sys_id"`
	Changes   []Change `json:"changes"`
}

// Create is a draft employee for an active HRIS row without a payroll pair (D-109 (6)): pe_sts_payroll=1,
// pe_orion_sub_acnt=NIK (D-N3), level/tax status NULL, no components. PII fields are raw values (T183 encrypts).
type Create struct {
	HRISSysID    string `json:"hris_sys_id"`
	NIK          string `json:"nik"`
	Division     string `json:"division"`
	Name         string `json:"nama"`
	Email        string `json:"-"` // personal data, not in reports
	BirthDate    string `json:"-"`
	JoinDate     string `json:"date_join,omitempty"`
	ResignDate   string `json:"resign_date,omitempty"`
	KTP          string `json:"-"`
	NPWP         string `json:"-"`
	Bank         string `json:"bank,omitempty"`
	BankAcnt     string `json:"-"`
	BankAcntName string `json:"-"`
	BankBranch   string `json:"bank_branch,omitempty"`
	StsBonus     *int16 `json:"sts_bonus,omitempty"`
	StsPayroll   int16  `json:"sts_payroll"`
	OrionSubAcnt string `json:"orion_sub_acnt"`

	EmploymentStatus string `json:"employment_status,omitempty"`
	CostGroup        string `json:"cost_group,omitempty"`
}

// Report categories (nothing is changed for these, D-109 (3)(4)(7)(8)).
const (
	CatNIKDupHRIS       = "NIK_DUP_HRIS"       // NIK on >1 HRIS row: those rows are not used
	CatSysIDDupHRIS     = "SYSID_DUP_HRIS"     // HMEMD_SYS_ID on >1 HRIS row: those rows are not used
	CatNoHRISPair       = "NO_HRIS_PAIR"       // payroll employee without an HRIS row
	CatSysIDClaimed     = "SYSID_CLAIMED"      // fallback (NIK, division) points at an HRIS row already linked to another employee
	CatNIKTaken         = "NIK_TAKEN"          // HRIS NIK change / new row collides with another payroll employee
	CatStatusDiff       = "STATUS_DIFF"        // HRIS sts_payroll vs pe_sts_payroll (never changed by sync, D-109 (4)(8))
	CatDivisionDiff     = "DIVISION_DIFF"      // HRIS division ≠ payroll division
	CatValueDiff        = "VALUE_DIFF"         // NPWP/KTP/bank filled in both and different (D-109 (3)(8)): not overwritten
	CatInvalid          = "INVALID_HRIS"       // HRIS value invalid (cleanNPWP rules, bad status, unknown division)
	CatEncrypted        = "ENCRYPTED_HRIS"     // HRIS KTP/NPWP stored encrypted: not filled, not compared (D-111 (a))
	CatResignCleared    = "RESIGN_CLEARED"     // payroll has a resign date, HRIS has none (empty never overwrites)
	CatMBListEmpty      = "MB_LIST_EMPTY"      // pyr_dept_cost_group kosong: tidak ada karyawan Permanent yang bisa menjadi MB (D-133 (2))
	CatEmpStatusUnknown = "EMP_STATUS_UNKNOWN" // HRIS status kerja bukan 00/01/02 (D-133 (1)): tidak ditebak, status tidak diubah
)

// Item is one report line. It never carries PII values, only the field name (D-17).
type Item struct {
	Category  string `json:"category"`
	NIK       string `json:"nik"`
	Division  string `json:"division,omitempty"`
	HRISSysID string `json:"hris_sys_id,omitempty"`
	EmpID     int64  `json:"emp_id,omitempty"`
	Field     string `json:"field,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Plan is the result of one sync planning pass.
type Plan struct {
	Updates []Update `json:"updates"`
	Creates []Create `json:"creates"`
	Report  []Item   `json:"report"`
	Matched int      `json:"matched"`
}

// Counts returns the number of report items per category.
func (p Plan) Counts() map[string]int {
	m := make(map[string]int)
	for _, it := range p.Report {
		m[it.Category]++
	}
	return m
}

// Divisions known to payroll (08§2).
var knownDivisions = map[string]bool{etl.DivSolo: true, etl.DivJakarta: true}

type empKey struct{ nik, div string }

// planner holds the indexes of one Plan call.
type planner struct {
	plan     Plan
	bySysID  map[string]*etl.HRISEmpRow
	byNIKDiv map[empKey]*etl.HRISEmpRow
	curByKey map[empKey]*CurrentEmp
	curByNIK map[string]*CurrentEmp // UNIQUE (company, nik), 13§3.1
	claimed  map[string]int64       // HRIS sys_id → emp ID that took it
	banks    map[string]string      // bankKey(HM_BANK.HMB_NAME) → HMB_SYS_ID, from the HRIS rows (D-111)
	bankForm map[string]string      // bankCode → most used payroll spelling ("BANK MANDIRI"), for fills
	rules    *CostGroupRules        // nil = pe_cost_group tidak diturunkan
}

// BuildPlan matches hris (already scoped to one HRIS company) against cur (one payroll company) per D-109:
// key pe_hris_sys_id, fallback once on (NIK, division); identity columns are diffed, empty HRIS values never
// overwrite, NPWP/KTP/bank are only filled when payroll has none (encrypted KTP/NPWP never, D-111), pe_sts_payroll
// is only reported, dept/section are not compared (D-111), active HRIS rows without a pair become drafts. Output is sorted (division, NIK, sys_id).
func BuildPlan(hris []etl.HRISEmpRow, cur []CurrentEmp) Plan { return BuildPlanWith(hris, cur, nil) }

// BuildPlanWith is BuildPlan plus the derivation of pe_cost_group (CONTRACT from the HRIS work status, MB from the
// GoApps department list, else MGT; D-133). rules nil = pe_cost_group is left alone.
func BuildPlanWith(hris []etl.HRISEmpRow, cur []CurrentEmp, rules *CostGroupRules) Plan {
	p := &planner{
		rules:    rules,
		bySysID:  map[string]*etl.HRISEmpRow{},
		byNIKDiv: map[empKey]*etl.HRISEmpRow{},
		curByKey: map[empKey]*CurrentEmp{},
		curByNIK: map[string]*CurrentEmp{},
		claimed:  map[string]int64{},
		banks:    bankIndex(hris),
	}
	p.index(hris)
	p.bankForm = p.bankForms(cur)
	if rules != nil && len(rules.MBDepts) == 0 {
		p.report(Item{Category: CatMBListEmpty, Note: "isi pyr_dept_cost_group (seed MB) sebelum sync pertama"})
	}
	for i := range cur {
		c := &cur[i]
		p.curByKey[empKey{c.NIK, c.Division}] = c
		p.curByNIK[c.NIK] = c
	}
	// Employees already linked first, so a fallback match cannot steal their HRIS row.
	order := make([]*CurrentEmp, 0, len(cur))
	for i := range cur {
		if cur[i].HRISSysID != "" {
			order = append(order, &cur[i])
		}
	}
	for i := range cur {
		if cur[i].HRISSysID == "" {
			order = append(order, &cur[i])
		}
	}
	for _, c := range order {
		p.matchOne(c)
	}
	p.creates(hris)
	p.sort()
	return p.plan
}

// index builds the sys_id and (NIK, division) indexes; duplicated keys are reported and left out (D-109 (8)).
func (p *planner) index(hris []etl.HRISEmpRow) {
	sysCount := map[string]int{}
	nikCount := map[string]int{}
	for i := range hris {
		sysCount[strings.TrimSpace(hris[i].SysID)]++
		nikCount[strings.TrimSpace(hris[i].NIK)]++
	}
	for i := range hris {
		h := &hris[i]
		sys, nik := strings.TrimSpace(h.SysID), strings.TrimSpace(h.NIK)
		switch {
		case sys == "" || nik == "":
			p.report(Item{Category: CatInvalid, NIK: nik, HRISSysID: sys, Note: "SYS_ID/NIK kosong"})
		case sysCount[sys] > 1:
			p.report(Item{Category: CatSysIDDupHRIS, NIK: nik, Division: h.Division, HRISSysID: sys})
		case nikCount[nik] > 1:
			p.report(Item{Category: CatNIKDupHRIS, NIK: nik, Division: h.Division, HRISSysID: sys})
			p.claimed[sys] = -1
		default:
			p.bySysID[sys] = h
			p.byNIKDiv[empKey{nik, strings.TrimSpace(h.Division)}] = h
		}
	}
	// A duplicated sys_id/NIK row must not be matched through the other key either (-1 = excluded).
	for sys, n := range sysCount {
		if n > 1 {
			p.claimed[sys] = -1
		}
	}
}

func (p *planner) report(it Item) { p.plan.Report = append(p.plan.Report, it) }

// fallback finds an unlinked employee's HRIS row by (NIK, division); a row already linked to another employee is
// reported (SYSID_CLAIMED) and taken is true.
func (p *planner) fallback(c *CurrentEmp, base Item) (h *etl.HRISEmpRow, taken bool) {
	h = p.byNIKDiv[empKey{c.NIK, c.Division}]
	if h == nil {
		return nil, false
	}
	if owner, ok := p.claimed[strings.TrimSpace(h.SysID)]; ok {
		base.Category, base.HRISSysID = CatSysIDClaimed, strings.TrimSpace(h.SysID)
		base.Note = fmt.Sprintf("sudah dipakai emp_id %d", owner)
		p.report(base)
		return nil, true
	}
	return h, false
}

// matchOne finds the HRIS row of c and diffs it.
func (p *planner) matchOne(c *CurrentEmp) {
	base := Item{NIK: c.NIK, Division: c.Division, EmpID: c.ID, HRISSysID: c.HRISSysID}
	var h *etl.HRISEmpRow
	linked := c.HRISSysID != ""
	if linked {
		if p.claimed[c.HRISSysID] == -1 {
			return // reported as SYSID_DUP_HRIS / NIK_DUP_HRIS
		}
		h = p.bySysID[c.HRISSysID]
	} else {
		var taken bool
		if h, taken = p.fallback(c, base); taken {
			return
		}
	}
	if h == nil {
		it := base
		it.Category = CatNoHRISPair
		p.report(it)
		return
	}
	sys := strings.TrimSpace(h.SysID)
	p.claimed[sys] = c.ID
	p.plan.Matched++
	u := Update{EmpID: c.ID, NIK: c.NIK, Division: c.Division, HRISSysID: sys}
	if !linked {
		u.Changes = append(u.Changes, Change{Field: FieldHRISSysID, New: sys})
	}
	base.HRISSysID = sys
	u.Changes = append(u.Changes, p.diff(c, h, base)...)
	if len(u.Changes) > 0 {
		p.plan.Updates = append(p.plan.Updates, u)
	}
}

// diff compares the identity columns of one matched pair and reports what sync must not change.
func (p *planner) diff(c *CurrentEmp, h *etl.HRISEmpRow, base Item) []Change {
	var ch []Change
	at := func(cat, field, note string) {
		it := base
		it.Category, it.Field, it.Note = cat, field, note
		p.report(it)
	}
	// NIK: follows HRIS (NIK change 2026, 13§3.1) unless another payroll employee already has it.
	if nik := strings.TrimSpace(h.NIK); nik != c.NIK {
		if o := p.curByNIK[nik]; o != nil && o.ID != c.ID {
			at(CatNIKTaken, FieldNIK, fmt.Sprintf("NIK HRIS dipakai emp_id %d", o.ID))
		} else {
			ch = append(ch, Change{Field: FieldNIK, Old: c.NIK, New: nik})
		}
	}
	if d := strings.TrimSpace(h.Division); d != c.Division {
		at(CatDivisionDiff, "division", "HRIS "+d)
	}
	ch = append(ch, p.diffPersonal(c, h, at)...)
	ch = append(ch, p.diffSecret(c, h, at)...)
	// pe_sts_payroll is never changed by sync (D-109 (4)(8)).
	hrisActive := strings.TrimSpace(h.StsPayroll) == hrisStsActive
	if hrisActive != (c.StsPayroll == StsPayrollActive) {
		at(CatStatusDiff, "sts_payroll", fmt.Sprintf("HRIS %q, payroll %d", strings.TrimSpace(h.StsPayroll), c.StsPayroll))
	}
	return append(ch, p.diffEmployment(c, h, at)...)
}

type reportFn func(cat, field, note string)

// diffPersonal: name/email/dates follow HRIS when filled (D-109 (8)). Dept/section are not compared: HRIS codes
// (HMDEP/HMSEC) and payroll GL codes are different systems without a code map (D-111); D-109 (7) "report only"
// applies again once such a map is decided.
func (p *planner) diffPersonal(c *CurrentEmp, h *etl.HRISEmpRow, at reportFn) []Change {
	var ch []Change
	ch = appendText(ch, FieldName, c.Name, h.Name, false)
	ch = appendText(ch, FieldEmail, c.Email, h.Email, true)
	ch = appendDate(ch, FieldBirthDate, c.BirthDate, h.BirthDate)
	ch = markPII(ch)
	ch = appendDate(ch, FieldJoinDate, c.JoinDate, h.JoinDate)
	ch = appendDate(ch, FieldResignDate, c.ResignDate, h.ResignDate)
	if c.ResignDate != "" && h.ResignDate == nil {
		at(CatResignCleared, FieldResignDate, "")
	}
	return ch
}

// diffSecret: NPWP/KTP/bank and STS_BONUS (D-109 (3)(8)).
func (p *planner) diffSecret(c *CurrentEmp, h *etl.HRISEmpRow, at reportFn) []Change {
	var ch []Change
	// NPWP/KTP/bank (D-109 (3)(8)): encrypted → count only (D-111), invalid → report, empty → keep, payroll
	// empty → fill, both filled and different → report. Bank names compare by HMB_SYS_ID (D-111).
	ch = p.secretID(ch, at, FieldNPWP, c.NPWP, h.NPWP, CleanNPWP)
	ch = p.secretID(ch, at, FieldKTP, c.KTP, h.KTPNo, CleanKTP)
	ch = p.fillOnly(ch, at, FieldBank, c.Bank, p.bankFill(h.BankName), p.bankCode)
	ch = p.fillOnly(ch, at, FieldBankAcnt, c.BankAcnt, strings.TrimSpace(h.BankAcnt), digitsOnly)
	ch = p.fillOnly(ch, at, FieldBankAcntName, c.BankAcntName, strings.TrimSpace(h.BankAcntName), foldText)
	ch = p.fillOnly(ch, at, FieldBankBranch, c.BankBranch, strings.TrimSpace(h.BankBranch), foldText)
	// STS_BONUS 1:1 when HRIS has a non-zero value; NULL/0 never overwrites (D-109 (8)).
	if b, ok, bad := parseSts(h.StsBonus); bad {
		at(CatInvalid, FieldStsBonus, "STS_BONUS bukan angka")
	} else if ok && b != 0 && (c.StsBonus == nil || *c.StsBonus != b) {
		ch = append(ch, Change{Field: FieldStsBonus, Old: stsString(c.StsBonus), New: strconv.Itoa(int(b))})
	}
	return ch
}

// secretID diffs one KTP/NPWP column. A ciphertext (HRIS stores most KTP/NPWP encrypted, base64) is never
// stripped to digits, filled or compared, only counted (D-111 (a)); other text is invalid.
func (p *planner) secretID(ch []Change, at reportFn, field, old, raw string, clean func(string) (string, string)) []Change {
	v, cat, bad := checkID(raw, clean)
	if cat != "" {
		at(cat, field, bad)
		return ch
	}
	if bad != "" {
		at(CatInvalid, field, bad)
		return ch
	}
	return p.fillOnly(ch, at, field, old, v, digitsOnly)
}

// draftID cleans the KTP/NPWP of a draft: encrypted → empty + ENCRYPTED_HRIS, invalid → empty + INVALID_HRIS.
func (p *planner) draftID(base Item, field, raw string, clean func(string) (string, string)) string {
	base.Field = field
	v, cat, bad := checkID(raw, clean)
	if cat != "" {
		base.Category, base.Note = cat, bad
		p.report(base)
		return ""
	}
	if bad != "" {
		base.Category, base.Note = CatInvalid, bad
		p.report(base)
	}
	return v
}

// checkID classifies a raw HRIS KTP/NPWP: ciphertext → CatEncrypted, text that is neither a number nor a
// ciphertext ("N/A", "NPWP 01.234...") → CatInvalid, else the clean rule (15/16 digits) applies.
func checkID(raw string, clean func(string) (string, string)) (v, cat, bad string) {
	switch {
	case IsEncryptedID(raw):
		return "", CatEncrypted, ""
	case !plainID(raw):
		return "", CatInvalid, "bukan angka (teks)"
	}
	v, bad = clean(raw)
	return v, "", bad
}

// fillOnly applies the NPWP rule: HRIS empty keeps payroll, payroll empty takes HRIS, both filled and different
// (after norm) is reported, never overwritten.
func (p *planner) fillOnly(ch []Change, at reportFn, field, old, hv string, norm func(string) string) []Change {
	switch {
	case hv == "" || norm(hv) == norm(old):
		return ch
	case old == "":
		return append(ch, Change{Field: field, New: hv, PII: piiFields[field]})
	default:
		at(CatValueDiff, field, "")
		return ch
	}
}

// appendText overwrites when HRIS is filled and differs (trimmed; email case-insensitive). Empty never overwrites.
func appendText(ch []Change, field, old, hv string, fold bool) []Change {
	hv = strings.TrimSpace(hv)
	if hv == "" || hv == old || (fold && strings.EqualFold(hv, old)) {
		return ch
	}
	return append(ch, Change{Field: field, Old: old, New: hv, PII: piiFields[field]})
}

// markPII sets PII on the changes of personal-data fields (appendDate does not know the field kind).
func markPII(ch []Change) []Change {
	for i := range ch {
		ch[i].PII = piiFields[ch[i].Field]
	}
	return ch
}

// appendDate overwrites when HRIS has a date that differs (date part only). NULL never overwrites.
func appendDate(ch []Change, field, old string, hv *time.Time) []Change {
	if hv == nil {
		return ch
	}
	if d := hv.Format(time.DateOnly); d != old {
		return append(ch, Change{Field: field, Old: old, New: d})
	}
	return ch
}

// creates turns the active, unmatched, valid HRIS rows into drafts (D-109 (6)).
func (p *planner) creates(hris []etl.HRISEmpRow) {
	for i := range hris {
		h := &hris[i]
		sys, nik, div := strings.TrimSpace(h.SysID), strings.TrimSpace(h.NIK), strings.TrimSpace(h.Division)
		if p.bySysID[sys] != h {
			continue // duplicated or invalid key, already reported
		}
		if _, ok := p.claimed[sys]; ok || strings.TrimSpace(h.StsPayroll) != hrisStsActive {
			continue
		}
		base := Item{NIK: nik, Division: div, HRISSysID: sys}
		if !knownDivisions[div] {
			base.Category, base.Field, base.Note = CatInvalid, "division", "divisi tidak dikenal, draft tidak dibuat"
			p.report(base)
			continue
		}
		if o := p.curByNIK[nik]; o != nil {
			base.Category, base.EmpID, base.Note = CatNIKTaken, o.ID, "NIK sudah ada dengan sys_id lain"
			p.report(base)
			continue
		}
		c := Create{
			HRISSysID: sys, NIK: nik, Division: div, Name: strings.TrimSpace(h.Name), Email: strings.TrimSpace(h.Email),
			BirthDate: dateStr(h.BirthDate), JoinDate: dateStr(h.JoinDate), ResignDate: dateStr(h.ResignDate),
			Bank: p.bankFill(h.BankName), BankAcnt: strings.TrimSpace(h.BankAcnt),
			BankAcntName: strings.TrimSpace(h.BankAcntName), BankBranch: strings.TrimSpace(h.BankBranch),
			StsPayroll: StsPayrollInactive, OrionSubAcnt: nik,
		}
		c.EmploymentStatus, _ = mapEmpStatus(h.EmpStatus)
		c.CostGroup = p.rules.costGroup(c.EmploymentStatus, div, "")
		c.NPWP = p.draftID(base, FieldNPWP, h.NPWP, CleanNPWP)
		c.KTP = p.draftID(base, FieldKTP, h.KTPNo, CleanKTP)
		if b, ok, isBad := parseSts(h.StsBonus); isBad {
			p.report(Item{Category: CatInvalid, NIK: nik, Division: div, HRISSysID: sys, Field: FieldStsBonus, Note: "STS_BONUS bukan angka"})
		} else if ok && b != 0 {
			c.StsBonus = &b
		}
		p.plan.Creates = append(p.plan.Creates, c)
	}
}

func (p *planner) sort() {
	sort.SliceStable(p.plan.Updates, func(i, j int) bool {
		a, b := p.plan.Updates[i], p.plan.Updates[j]
		return less(a.Division, a.NIK, a.HRISSysID, b.Division, b.NIK, b.HRISSysID)
	})
	sort.SliceStable(p.plan.Creates, func(i, j int) bool {
		a, b := p.plan.Creates[i], p.plan.Creates[j]
		return less(a.Division, a.NIK, a.HRISSysID, b.Division, b.NIK, b.HRISSysID)
	})
	sort.SliceStable(p.plan.Report, func(i, j int) bool {
		a, b := p.plan.Report[i], p.plan.Report[j]
		if a.Category != b.Category {
			return a.Category < b.Category
		}
		return less(a.Division, a.NIK, a.HRISSysID+a.Field, b.Division, b.NIK, b.HRISSysID+b.Field)
	})
}

func less(d1, n1, s1, d2, n2, s2 string) bool {
	if d1 != d2 {
		return d1 < d2
	}
	if n1 != n2 {
		return n1 < n2
	}
	return s1 < s2
}

// CleanNPWP normalizes an HRIS NPWP to digits only. "" (no bad) = empty; a value that is not 15/16 digits or one
// repeated digit (placeholder) is rejected with a reason that never echoes the value (same rule as the ETL
// cleanNPWP, review #283 #6, D-73 (4), D-109 (3)).
func CleanNPWP(s string) (string, string) {
	d := digitsOnly(s)
	if d == "" {
		return "", ""
	}
	if n := len(d); n != 15 && n != 16 {
		return "", fmt.Sprintf("NPWP %d digit (bukan 15/16)", n)
	}
	if repeated(d) {
		return "", "NPWP placeholder (satu digit berulang)"
	}
	return d, ""
}

// CleanKTP normalizes an HRIS KTP (NIK kependudukan) to digits only: 16 digits, not one repeated digit.
func CleanKTP(s string) (string, string) {
	d := digitsOnly(s)
	if d == "" {
		return "", ""
	}
	if len(d) != 16 {
		return "", fmt.Sprintf("KTP %d digit (bukan 16)", len(d))
	}
	if repeated(d) {
		return "", "KTP placeholder (satu digit berulang)"
	}
	return d, ""
}

// minCipherLen is the shortest unpadded base64 accepted as ciphertext (HRIS ciphertexts are 132/136 chars).
const minCipherLen = 40

// IsEncryptedID reports whether an HRIS KTP/NPWP is a ciphertext (HRIS stores most of them encrypted, base64):
// one token of base64 characters mixing letters and digits, and either at least minCipherLen long or carrying
// + / = . Stripping a ciphertext to its digits would invent a number (D-111 (a)). A plain number with spaces,
// tabs, NBSP, separators or an Excel apostrophe is not encrypted.
func IsEncryptedID(s string) bool {
	s = strings.TrimFunc(s, unicode.IsSpace)
	if s == "" {
		return false
	}
	var letter, digit, sym bool
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
			letter = true
		case r == '+', r == '/', r == '=':
			sym = true
		default:
			return false
		}
	}
	return letter && digit && (sym || len(s) >= minCipherLen)
}

// plainID reports whether s is a number written with digits, white space (unicode.IsSpace) and the separators
// . - / , plus an optional leading Excel apostrophe.
func plainID(s string) bool {
	s = strings.TrimPrefix(strings.TrimFunc(s, unicode.IsSpace), "'")
	for _, r := range s {
		if (r < '0' || r > '9') && !unicode.IsSpace(r) && !strings.ContainsRune(".-/,", r) {
			return false
		}
	}
	return true
}

// bankKey folds a bank name for matching: upper case, single spaces, the word "BANK" dropped
// ("BANK MANDIRI", "Bank Mandiri" and HM_BANK "Mandiri" share the key "MANDIRI").
func bankKey(s string) string {
	f := strings.Fields(strings.ToUpper(s))
	out := f[:0]
	for _, w := range f {
		if w != "BANK" {
			out = append(out, w)
		}
	}
	return strings.Join(out, " ")
}

// bankIndex maps bankKey(HMB_NAME) → HMB_SYS_ID for the banks the HRIS rows reference (HM_BANK join).
func bankIndex(hris []etl.HRISEmpRow) map[string]string {
	m := map[string]string{}
	for i := range hris {
		id, k := strings.TrimSpace(hris[i].BankSysID), bankKey(hris[i].BankName)
		if id != "" && k != "" {
			m[k] = id
		}
	}
	return m
}

// bankCode normalizes a bank name to its HM_BANK code when the name (alias via bankKey) is a known HM_BANK bank,
// else to its bankKey: payroll "BANK MANDIRI" and HRIS "Mandiri" (008) compare equal, "BCA" vs "Mandiri" differ.
func (p *planner) bankCode(s string) string {
	k := bankKey(s)
	if id, ok := p.banks[k]; ok {
		return "#" + id
	}
	return k
}

// bankForms picks, per bankCode, the spelling most used in payroll (ties: alphabetical), so a fill writes the
// legacy form ("BANK MANDIRI") instead of the HM_BANK name ("Mandiri").
func (p *planner) bankForms(cur []CurrentEmp) map[string]string {
	n := map[string]map[string]int{}
	for i := range cur {
		b := strings.TrimSpace(cur[i].Bank)
		if b == "" {
			continue
		}
		code := p.bankCode(b)
		if n[code] == nil {
			n[code] = map[string]int{}
		}
		n[code][b]++
	}
	out := make(map[string]string, len(n))
	for code, forms := range n {
		best := ""
		for f, c := range forms {
			if best == "" || c > forms[best] || (c == forms[best] && f < best) {
				best = f
			}
		}
		out[code] = best
	}
	return out
}

// bankFill is the pe_bank value written for an HRIS bank name: the payroll spelling of the same bank, else
// "BANK <NAME>" in upper case (legacy form); "" stays "".
func (p *planner) bankFill(name string) string {
	k := bankKey(name)
	if k == "" {
		return ""
	}
	if f, ok := p.bankForm[p.bankCode(name)]; ok {
		return f
	}
	return "BANK " + k
}

func repeated(d string) bool { return strings.Count(d, d[:1]) == len(d) }

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func foldText(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), " ")) }

// parseSts parses a raw HRIS status: ok=false for empty, bad=true for non-numeric.
func parseSts(s string) (v int16, ok, bad bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false, false
	}
	n, err := strconv.ParseInt(s, 10, 16)
	if err != nil {
		return 0, false, true
	}
	return int16(n), true, false
}

func stsString(v *int16) string {
	if v == nil {
		return ""
	}
	return strconv.Itoa(int(*v))
}

func dateStr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.Format(time.DateOnly)
}

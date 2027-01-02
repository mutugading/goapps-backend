package report

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/pdf"
)

// 1721-A1 data per tax subject per company per year (T228, D-124 (2)(3)(4a), D-125). A tax subject is the group of placements
// that payroll.fn_ytd_members links (pe_prev_employee_id chain + union of the identity hashes NPWP 16/15 digits and KTP, D-134
// (1)): the same function as the YTD of the run, no copy of its logic (D-125 (2)). The pairs (root, member) are closed
// transitively here (union-find), so an old and a new NIK end up in one subject whichever side the link starts from. Another
// company is never a member: moving company = a separate bukti potong. A subject with two different 16-digit NPWP hashes or
// two different KTP hashes (D-134 (1); a 15-digit NPWP never conflicts) is split per placement and flagged IDConflict (CEK
// TAX, D-134 (5)), like run: the conflict is decided by payroll.fn_ytd_subject (the function run ytdSQL and the PPh annual
// report read too), and rechecked here on the transitive union (two non-conflicting subjects sharing one old placement may
// still conflict once joined). A subject with a placement outside the caller scope that has income in the year
// (fn_ytd_ids_out_of_scope, counts only) is rejected and listed, never merged silently. A year is exported only when the last period of the year of every in-scope division with runs
// is CLOSED, with or without a run (December, or the last month of a division that stopped mid-year, D-127 (4), T233); months
// count only when CLOSED with an ACTIVE top-level run (ENGINE or LEGACY), like PPHSLIP01. Earlier months that are not CLOSED are not summed but listed (OpenMonths)
// and keep the output DRAFT (D-127 (3)). Every amount is ROUND'ed to rupiah (half away from zero = Oracle ROUND, D-07) before
// it is summed (D-87 (6c)).
//
// Lines come from pyr_a1_line_map (seed, A1-MAP.md): the bruto contribution of a salary line (tax=2, not paid by the company,
// not id 75, minus P4/P8; the composition of run ytdSQL) goes to its mapped form line 1..7, else to "belum dipetakan"; a
// Potongan mapped to line 1..7 with pam_sign -1 is subtracted from that line (T231 (a)), and whatever its bruto contribution
// differs from the booked amount stays in "belum dipetakan" so the gap to PPHSLIP01 remains visible; a Potongan mapped to line
// 10/11 is summed as is (like YTD.Deduct). THR/Bonus bruto of CLOSED events goes to line 7 (A1-MAP §2 usulan). Lines 9, 11 and
// 12..23 (job cost, zakat, PTKP, PKP, tariff) are not computed (T229, sign-off Tax). The export stays DRAFT until every map row
// of the company+year carries a Tax sign-off, no month of the year is left open, and those lines are computed (D-127 (5)).
//
// A subject is closed transitively (one NPWP = one bukti potong, D-127 (6)); a subject wider than the YTD group of every one of
// its placements (the group run uses, fn_ytd_members of one root) is flagged WiderThanYTD for Tax to check. Run is unchanged.

// A1Lines are the form lines that carry a sum, in column order.
var A1Lines = [...]string{"1", "2", "3", "4", "5", "6", "7", "10", "11"}

// a1BrutoLines is the number of A1Lines that make up the bruto (line 8 = Σ 1..7).
const a1BrutoLines = 7

// a1ThrLine is the index in A1Lines of line 7 (tantiem, bonus, THR).
const a1ThrLine = 6

// a1Line10 is the index in A1Lines of line 10 (iuran pensiun/JHT).
const a1Line10 = 7

// Rejection reasons (codes as in the run loader, D-124 (2)).
const (
	A1RejectOutOfScope = run.CodeYTDOutOfScope
)

// ErrA1NotClosed refuses a year whose last period of an in-scope division with runs (December, or the last month of a division
// that stopped mid-year; with or without a run, T233) is not CLOSED (D-127 (4)).
var ErrA1NotClosed = errors.New("report: 1721-A1 hanya untuk tahun dengan periode Desember (atau bulan terakhir divisi) CLOSED")

// A1LinesComputed reports whether form lines 9, 11 and 12..23 are computed. They are not yet (sign-off Tax, A1-MAP §2), so every
// A1 output stays DRAFT (D-127 (5)).
const A1LinesComputed = false

// Reasons of a DRAFT A1 output (D-127 (3)(5)), printed in the xlsx header and the PDF note.
const (
	A1DraftNotSigned   = "peta baris belum disetujui Tax"
	A1DraftOpenMonths  = "ada bulan belum CLOSED yang tidak dijumlah"
	A1DraftNotComputed = "baris 9, 11, 12-23 belum dihitung"
)

// ErrA1NoMap refuses a company+year without rows in pyr_a1_line_map.
var ErrA1NoMap = errors.New("report: peta baris 1721-A1 (pyr_a1_line_map) belum ada untuk company dan tahun ini")

// A1Config is the server side input of the A1 export: PIIKey decrypts NPWP/KTP (in memory only); Unmasked shows them in full
// (only for payroll.slip.file.export, D-125 (1)), otherwise they are masked with pdf.MaskNPWP.
type A1Config struct {
	PIIKey   string
	Unmasked bool
}

// A1Row is one accepted tax subject.
type A1Row struct {
	NIKs        []string   // "NIK (DIVISI)" of every member, sorted
	Members     []A1Member // every placement of the subject, sorted by division then NIK (T229)
	PrimaryNIK  string     // NIK of the member with the latest month (names the PDF, T229)
	DOB         *time.Time // birth date of the identity member (PDF password, T229); in memory only, never audited
	Nama        string
	TaxID       string // NPWP, else KTP; masked unless A1Data.Unmasked
	TaxIDSource string // NPWP | KTP | ""
	FirstYYMM   int    // first CLOSED month with a salary line
	LastYYMM    int
	Lines       [len(A1Lines)]decimal.Decimal
	Unmapped    decimal.Decimal // bruto of lines without a 1..7 mapping
	Reduced     decimal.Decimal // Potongan with pam_sign -1 and no bruto part booked on lines 1..7 (T233 (c)): lowers line 8 only
	AdjEarn     decimal.Decimal // pyr_tax_adj Tunjangan of CLOSED months (not mapped, TANYA TAX)
	AdjDeduct   decimal.Decimal // pyr_tax_adj Potongan of CLOSED months (not mapped, TANYA TAX)
	BrutoTotal  decimal.Decimal // PPHSLIP01 bruto: Σ bruto lines − P4 − P8 + THR/Bonus + adj Tunjangan
	PPhPaid     decimal.Decimal // Σ P1 + PPh THR (Potongan no 1) + PPh Bonus (no 1, 3); P7 not included (as PPHSLIP01)
	// WiderThanYTD: no placement's YTD group (fn_ytd_members of that root, used by run) holds every placement with data of the
	// subject; the A1 sum is wider than any run YTD (D-127 (6)), Tax checks it.
	WiderThanYTD bool
	// IDConflict: the placement belongs to a tax subject with two different 16-digit NPWPs or KTPs; it is split per placement
	// (one row each, like the run YTD) and flagged CEK TAX (D-134 (5)).
	IDConflict bool
}

// Divs returns the distinct divisions of the subject's placements, sorted.
func (r A1Row) Divs() []string {
	var out []string
	for _, m := range r.Members {
		if len(out) == 0 || out[len(out)-1] != m.Div {
			out = append(out, m.Div)
		}
	}
	return out
}

// Bruto is line 8 = Σ lines 1..7.
func (r A1Row) Bruto() decimal.Decimal {
	t := decimal.Zero
	for _, v := range r.Lines[:a1BrutoLines] {
		t = t.Add(v)
	}
	return t
}

// Gap is BrutoTotal − line 8: unmapped bruto, Reduced and adj Tunjangan. Zero once the map covers everything.
func (r A1Row) Gap() decimal.Decimal { return r.BrutoTotal.Sub(r.Bruto()) }

// A1Member is one placement of a subject.
type A1Member struct{ NIK, Div string }

// NIKIn returns the NIK of the subject in division div: the primary NIK when it is in div, else the first one that is.
func (r A1Row) NIKIn(div string) (string, bool) {
	first := ""
	for _, m := range r.Members {
		if m.Div != div {
			continue
		}
		if m.NIK == r.PrimaryNIK {
			return m.NIK, true
		}
		if first == "" {
			first = m.NIK
		}
	}
	return first, first != ""
}

// Has reports whether (nik, div) is a placement of the subject.
func (r A1Row) Has(nik, div string) bool {
	for _, m := range r.Members {
		if m.NIK == nik && m.Div == div {
			return true
		}
	}
	return false
}

// A1Rejected is a subject left out of the export, with its reasons (codes, no amount).
type A1Rejected struct {
	NIKs    []string
	Reasons []string
}

// A1OpenMonth is a month with an ACTIVE run that is not CLOSED (not summed, D-127 (3)).
type A1OpenMonth struct {
	YYMM   int
	Div    string
	Status string
}

// A1Data is the loaded and grouped year.
type A1Data struct {
	CompanyID     int16
	Year          int
	Draft         bool // see DraftReasons (D-127 (5))
	Signed        bool // every map row of company+year carries a Tax sign-off
	Computed      bool // lines 9, 11, 12..23 computed (A1LinesComputed)
	OpenMonths    []A1OpenMonth
	Unmasked      bool
	Divisions     []string       // in-scope divisions with runs in the year
	LastMonths    map[string]int // last period of the year per division (T233)
	Rows          []A1Row
	Rejected      []A1Rejected
	SkippedNoHead int
}

// DraftReasons lists why the output is DRAFT (empty = final).
func (d A1Data) DraftReasons() []string {
	var out []string
	if !d.Signed {
		out = append(out, A1DraftNotSigned)
	}
	if len(d.OpenMonths) > 0 {
		out = append(out, A1DraftOpenMonths)
	}
	if !d.Computed {
		out = append(out, A1DraftNotComputed)
	}
	return out
}

// OpenMonthsIn returns the open months of the given divisions.
func (d A1Data) OpenMonthsIn(divs []string) []A1OpenMonth {
	var out []A1OpenMonth
	for _, m := range d.OpenMonths {
		for _, v := range divs {
			if m.Div == v {
				out = append(out, m)
				break
			}
		}
	}
	return out
}

// Conflicts counts the rows split off a conflicting tax subject (IDConflict, D-134 (5)).
func (d A1Data) Conflicts() int {
	n := 0
	for _, r := range d.Rows {
		if r.IDConflict {
			n++
		}
	}
	return n
}

// Wider counts the accepted subjects flagged WiderThanYTD.
func (d A1Data) Wider() int {
	n := 0
	for _, r := range d.Rows {
		if r.WiderThanYTD {
			n++
		}
	}
	return n
}

type a1Key struct {
	Type string // Tunjangan | Potongan
	ID   int
}

type a1Emp struct {
	ID             int64
	NIK, Div, Nama string
	NPWP16Hash     string // hex of pe_npwp_hash read through run.NPWP16HashE (16-digit or unknown kind), "" = none
	KTPHash        string // hex of pe_ktp_hash, "" = none
	NPWP, KTP      string // decrypted, "" = none
	DOB            *time.Time
	HasData        bool
	First, Last    int
}

type a1Salary struct {
	EmpID     int64
	YYMM      int
	Type      string
	ID        int
	Tax2, TPC bool
	Amount    decimal.Decimal
}

type a1Thr struct {
	EmpID  int64
	Kind   string // Thr | Bonus
	Type   string // Tunjangan | Potongan
	No     int
	Amount decimal.Decimal
}

type a1Adj struct {
	EmpID  int64
	Type   string
	Amount decimal.Decimal
}

type a1Input struct {
	CompanyID  int16
	Year       int
	Map        map[a1Key]string // component → form line
	Neg        map[a1Key]bool   // pam_sign = -1: subtracted from its line (T231 (a))
	Signed     bool
	OpenMonths []A1OpenMonth
	Unmasked   bool
	Divisions  []string
	LastMonths map[string]int
	Emps       map[int64]*a1Emp
	Edges      [][2]int64     // (root, member) of fn_ytd_subject (a conflicting root has only (root, root))
	Conflict   map[int64]bool // roots whose subject fn_ytd_subject splits (c_members > 0, D-134 (5))
	// InConflict: every in-scope member of those subjects (fn_ytd_members of the conflicting roots). A member whose own subject
	// does not conflict (e.g. the old NIK a conflicting new NIK points to) keeps its group, but its row is flagged CEK TAX too.
	InConflict map[int64]bool
	OutOfScope map[int64]bool
	Salary     []a1Salary
	Thr        []a1Thr
	Adj        []a1Adj
	NoHead     int
}

func a1LineIndex(line string) int {
	for i, l := range A1Lines {
		if l == line {
			return i
		}
	}
	return -1
}

// unionFind groups pe_ids.
type unionFind map[int64]int64

func (u unionFind) find(x int64) int64 {
	p, ok := u[x]
	if !ok {
		u[x] = x
		return x
	}
	if p == x {
		return x
	}
	r := u.find(p)
	u[x] = r
	return r
}

func (u unionFind) union(a, b int64) {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return
	}
	if ra < rb {
		u[rb] = ra
	} else {
		u[ra] = rb
	}
}

// a1Acc accumulates one subject.
type a1Acc struct {
	row A1Row
}

// salary adds one salary line (ROUND'ed): its bruto contribution to BrutoTotal and the booking on its mapped line (book); P1
// adds to PPhPaid.
func (a *a1Acc) salary(m map[a1Key]string, neg map[a1Key]bool, s a1Salary) {
	v := roundRupiah(s.Amount)
	pot := isTypeP(s.Type)
	if pot && s.ID == 1 {
		a.row.PPhPaid = a.row.PPhPaid.Add(v)
	}
	typ := typeTunjangan
	if pot {
		typ = typePotongan
	}
	k := a1Key{Type: typ, ID: s.ID}
	idx := -1
	if line, ok := m[k]; ok {
		idx = a1LineIndex(line)
	}
	c := a1BrutoContrib(s, pot, v)
	a.row.BrutoTotal = a.row.BrutoTotal.Add(c)
	a.book(idx, pot, neg[k], v, c)
}

// book puts one line on the form. On lines 1..7 a Tunjangan books its bruto contribution c and a Potongan books its amount with
// its sign (pam_sign -1 = −v); the rest of c goes to Unmapped, except a Potongan -1 without a bruto part, which goes to Reduced
// (the line is mapped, it lowers line 8 only, T233 (c)). A Potongan mapped to line 10/11 is booked with its sign; an unmapped
// line leaves c in Unmapped.
func (a *a1Acc) book(idx int, pot, neg bool, v, c decimal.Decimal) {
	signed := v
	if neg {
		signed = v.Neg()
	}
	if idx >= a1BrutoLines {
		if pot {
			a.row.Lines[idx] = a.row.Lines[idx].Add(signed)
		}
		a.row.Unmapped = a.row.Unmapped.Add(c)
		return
	}
	if idx < 0 {
		a.row.Unmapped = a.row.Unmapped.Add(c)
		return
	}
	book := c
	if pot {
		book = signed
	}
	a.row.Lines[idx] = a.row.Lines[idx].Add(book)
	if pot && neg && c.IsZero() {
		a.row.Reduced = a.row.Reduced.Sub(book)
		return
	}
	a.row.Unmapped = a.row.Unmapped.Add(c.Sub(book))
}

// a1BrutoContrib is the bruto part of a salary line, as run ytdSQL: tax=2 not paid by the company and not id 75, minus P4/P8.
func a1BrutoContrib(s a1Salary, pot bool, v decimal.Decimal) decimal.Decimal {
	c := decimal.Zero
	if s.Tax2 && !s.TPC && s.ID != pphExcludedID {
		c = c.Add(v)
	}
	if pot && (s.ID == 4 || s.ID == 8) {
		c = c.Sub(v)
	}
	return c
}

// thr adds one THR/Bonus line: Tunjangan ≠ 0 is bruto on line 7, Potongan no 1 (THR) or no 1, 3 (Bonus) is PPh withheld.
func (a *a1Acc) thr(t a1Thr) {
	v := roundRupiah(t.Amount)
	bonus := strings.EqualFold(t.Kind, "Bonus")
	if isTypeP(t.Type) {
		if t.No == 1 || (bonus && t.No == 3) {
			a.row.PPhPaid = a.row.PPhPaid.Add(v)
		}
		return
	}
	if v.IsZero() {
		return
	}
	a.row.Lines[a1ThrLine] = a.row.Lines[a1ThrLine].Add(v)
	a.row.BrutoTotal = a.row.BrutoTotal.Add(v)
}

func (a *a1Acc) adj(x a1Adj) {
	v := roundRupiah(x.Amount)
	switch x.Type {
	case typeTunjangan:
		a.row.AdjEarn = a.row.AdjEarn.Add(v)
		a.row.BrutoTotal = a.row.BrutoTotal.Add(v)
	case typePotongan:
		a.row.AdjDeduct = a.row.AdjDeduct.Add(v)
	}
}

// buildA1 groups and sums the year (pure, no I/O).
func buildA1(in a1Input) A1Data {
	d := A1Data{CompanyID: in.CompanyID, Year: in.Year, Signed: in.Signed, Computed: A1LinesComputed, OpenMonths: in.OpenMonths,
		Unmasked: in.Unmasked, Divisions: in.Divisions, LastMonths: in.LastMonths, SkippedNoHead: in.NoHead}
	d.Draft = len(d.DraftReasons()) > 0
	uf := unionFind{}
	for id := range in.Emps {
		uf.find(id)
	}
	groups := a1Groups(in, uf)
	split := a1Split(in, uf)
	key := func(empID int64) int64 {
		if split[empID] {
			return -empID // a split placement is its own subject; pe_id > 0, so -pe_id never collides with a union root
		}
		return uf.find(empID)
	}
	acc := map[int64]*a1Acc{}
	get := func(empID int64) *a1Acc {
		g := key(empID)
		a, ok := acc[g]
		if !ok {
			a = &a1Acc{}
			acc[g] = a
		}
		return a
	}
	for _, s := range in.Salary {
		get(s.EmpID).salary(in.Map, in.Neg, s)
	}
	for _, t := range in.Thr {
		get(t.EmpID).thr(t)
	}
	for _, x := range in.Adj {
		get(x.EmpID).adj(x)
	}
	members := map[int64][]*a1Emp{}
	for id, e := range in.Emps {
		g := key(id)
		members[g] = append(members[g], e)
	}
	for g, a := range acc {
		ms := members[g]
		sort.Slice(ms, func(i, j int) bool { return ms[i].ID < ms[j].ID })
		niks, reasons := a1Members(ms, in.OutOfScope)
		if len(reasons) > 0 {
			d.Rejected = append(d.Rejected, A1Rejected{NIKs: niks, Reasons: reasons})
			continue
		}
		r := a.row
		r.NIKs = niks
		for _, e := range ms {
			r.Members = append(r.Members, A1Member{NIK: e.NIK, Div: e.Div})
		}
		sort.Slice(r.Members, func(i, j int) bool {
			if r.Members[i].Div != r.Members[j].Div {
				return r.Members[i].Div < r.Members[j].Div
			}
			return r.Members[i].NIK < r.Members[j].NIK
		})
		a1Identity(&r, ms, in.Unmasked)
		r.IDConflict = g < 0 || a1AnyIn(ms, in.InConflict)
		r.WiderThanYTD = !r.IDConflict && a1Wider(ms, groups)
		d.Rows = append(d.Rows, r)
	}
	sort.Slice(d.Rows, func(i, j int) bool { return d.Rows[i].NIKs[0] < d.Rows[j].NIKs[0] })
	sort.Slice(d.Rejected, func(i, j int) bool { return d.Rejected[i].NIKs[0] < d.Rejected[j].NIKs[0] })
	return d
}

// a1Split returns the placements to split off one by one (D-134 (5)): every member of a union group that holds a root
// fn_ytd_subject marked conflicting, or whose members together hold two different 16-digit NPWP hashes or two different KTP
// hashes (the same rule, rechecked on the transitive union).
func a1Split(in a1Input, uf unionFind) map[int64]bool {
	byGroup := map[int64][]*a1Emp{}
	for id, e := range in.Emps {
		byGroup[uf.find(id)] = append(byGroup[uf.find(id)], e)
	}
	split := map[int64]bool{}
	for _, ms := range byGroup {
		conflict := false
		for _, e := range ms {
			conflict = conflict || in.Conflict[e.ID]
		}
		if !conflict && !a1Conflict(ms) {
			continue
		}
		for _, e := range ms {
			split[e.ID] = true
		}
	}
	return split
}

// a1AnyIn reports whether a member of ms is in set.
func a1AnyIn(ms []*a1Emp, set map[int64]bool) bool {
	for _, e := range ms {
		if set[e.ID] {
			return true
		}
	}
	return false
}

// a1Conflict reports two different 16-digit NPWP hashes (read through run.NPWP16HashE) or two different KTP hashes among ms.
func a1Conflict(ms []*a1Emp) bool {
	npwp16, ktp := map[string]struct{}{}, map[string]struct{}{}
	for _, e := range ms {
		if e.NPWP16Hash != "" {
			npwp16[e.NPWP16Hash] = struct{}{}
		}
		if e.KTPHash != "" {
			ktp[e.KTPHash] = struct{}{}
		}
	}
	return len(npwp16) > 1 || len(ktp) > 1
}

// a1Groups unions the subject links and returns the YTD group of run per root (fn_ytd_members pairs).
func a1Groups(in a1Input, uf unionFind) map[int64]map[int64]bool {
	groups := map[int64]map[int64]bool{}
	for _, e := range in.Edges {
		if in.Emps[e[0]] == nil || in.Emps[e[1]] == nil {
			continue
		}
		uf.union(e[0], e[1])
		if groups[e[0]] == nil {
			groups[e[0]] = map[int64]bool{}
		}
		groups[e[0]][e[1]] = true
	}
	return groups
}

// a1Wider reports whether no placement's YTD group (the set run sums for that root) covers every placement with data of the
// subject (D-127 (6)).
func a1Wider(ms []*a1Emp, groups map[int64]map[int64]bool) bool {
	for _, root := range ms {
		g := groups[root.ID]
		if g == nil {
			continue
		}
		covered := true
		for _, e := range ms {
			if e.HasData && !g[e.ID] {
				covered = false
				break
			}
		}
		if covered {
			return false
		}
	}
	return true
}

// a1Members lists the members ("NIK (DIV)", sorted) and the rejection reasons of a subject.
func a1Members(ms []*a1Emp, out map[int64]bool) ([]string, []string) {
	niks := make([]string, 0, len(ms))
	outside := false
	for _, e := range ms {
		niks = append(niks, e.NIK+" ("+e.Div+")")
		outside = outside || out[e.ID]
	}
	sort.Strings(niks)
	var reasons []string
	if outside {
		reasons = append(reasons, A1RejectOutOfScope)
	}
	return niks, reasons
}

// a1Primary sets the primary NIK (the identity member, else the newest one) and the birth date for the PDF password: the one of
// the primary member, else of the newest member that has one.
func a1Primary(r *A1Row, ms []*a1Emp, idm *a1Emp) {
	if idm == nil && len(ms) > 0 {
		idm = ms[len(ms)-1]
	}
	if idm != nil {
		r.PrimaryNIK, r.DOB = idm.NIK, idm.DOB
	}
	for i := len(ms) - 1; i >= 0 && r.DOB == nil; i-- {
		r.DOB = ms[i].DOB
	}
}

const (
	a1SourceNPWP = "NPWP"
	a1SourceKTP  = "KTP"
)

// npwpIf returns npwp when its digit count is 16 (want16) or not 16 (!want16), else "".
func npwpIf(npwp string, want16 bool) string {
	n := 0
	for _, r := range npwp {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	if npwp == "" || (n == 16) != want16 {
		return ""
	}
	return npwp
}

// a1Identity fills name, tax id and months from the members: the name of the member with the latest month, then the tax id in
// the order of D-134 (1): the 16-digit NPWP of the newest member that has one, else the KTP, else a 15-digit (old) NPWP.
func a1Identity(r *A1Row, ms []*a1Emp, unmasked bool) {
	latest := -1
	var idm *a1Emp
	for _, e := range ms {
		if !e.HasData {
			continue
		}
		if r.FirstYYMM == 0 || (e.First != 0 && e.First < r.FirstYYMM) {
			r.FirstYYMM = e.First
		}
		if e.Last > r.LastYYMM {
			r.LastYYMM = e.Last
		}
		if e.Last >= latest {
			latest, r.Nama, idm = e.Last, e.Nama, e
		}
	}
	a1Primary(r, ms, idm)
	pick := func(source string, get func(*a1Emp) string) {
		for i := len(ms) - 1; i >= 0 && r.TaxID == ""; i-- {
			if v := get(ms[i]); v != "" {
				r.TaxID, r.TaxIDSource = v, source
			}
		}
	}
	pick(a1SourceNPWP, func(e *a1Emp) string { return npwpIf(e.NPWP, true) })
	pick(a1SourceKTP, func(e *a1Emp) string { return e.KTP })
	pick(a1SourceNPWP, func(e *a1Emp) string { return npwpIf(e.NPWP, false) })
	if !unmasked {
		r.TaxID = pdf.MaskNPWP(r.TaxID)
	}
}

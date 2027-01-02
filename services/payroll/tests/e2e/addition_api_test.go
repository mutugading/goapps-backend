package e2e

import (
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/addition"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T157 (D-104 (2)(5)): ListAdditions against PG18 as payroll_app (RLS). Rows use NIK "Z157x" in period 203101 so the test only
// looks at its own data; another company's row and another division's rows must never show.
func TestAdditionAPI(t *testing.T) {
	const yymm = 203101
	var otherCo int
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('OT157','Other 157') RETURNING pco_company_id`).Scan(&otherCo); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, otherCo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_addition WHERE pa_nik LIKE 'Z157%'`,
			`DELETE FROM payroll.pyr_audit_log WHERE pal_action = 'ADDITION_VIEW'`,
			`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id=` + itoa(otherCo),
			`DELETE FROM payroll.pyr_company WHERE pco_company_id=` + itoa(otherCo),
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})
	add := func(company int, div, nik, typ string, id int, name, amount, source string, generated bool) {
		if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_addition (pa_company_id, pa_yymm, pa_nik, pa_division, pa_type, pa_id, pa_nama, pa_compnt_name,
		  pa_amount, pa_remarks, pa_source, pa_generated, created_by) VALUES ($1,$2,$3,$4,$5,$6,'Nama '||$11::text,$7,$8,'rem '||$11::text||' potong 1234',$9,$10,'maker')`,
			company, yymm, nik, div, typ, id, name, amount, source, generated, nik); err != nil {
			t.Fatal(err)
		}
	}
	// SOLO: order (nik, type T before P, id). Z157A: T5, T7, P2; Z157B: T5; Z157C: P2 (LOAN, generated).
	add(1, "SOLO", "Z157A", "Tunjangan", 5, "Bonus", "1000.10", "MANUAL", false)
	add(1, "SOLO", "Z157A", "Tunjangan", 7, "Lembur", "250.20", "UPLOAD", false)
	add(1, "SOLO", "Z157A", "Potongan", 2, "Koperasi", "100.05", "MANUAL", false)
	add(1, "SOLO", "Z157B", "Tunjangan", 5, "Bonus", "2000.30", "MIGRASI", false)
	add(1, "SOLO", "Z157C", "Potongan", 2, "Koperasi", "50.00", "LOAN", true)
	add(1, "JAKARTA", "Z157D", "Tunjangan", 5, "Bonus", "9999.00", "MANUAL", false)
	add(otherCo, "SOLO", "Z157E", "Tunjangan", 5, "Bonus", "7777.00", "MANUAL", false)

	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithAddition(addition.NewService(appDB, auditinfra.NewWriter()))
	rw, both, jk := ctxFor(t, userRW, permSubsidyView, permAmountView), ctxFor(t, userBoth, permSubsidyView, permAmountView), ctxFor(t, userJkt, permSubsidyView, permAmountView)
	noAmt := ctxFor(t, userRW, permSubsidyView)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	req := func(mod func(*payrollv1.ListAdditionsRequest)) *payrollv1.ListAdditionsRequest {
		r := &payrollv1.ListAdditionsRequest{CompanyId: 1, Yymm: yymm, Division: "SOLO"}
		if mod != nil {
			mod(r)
		}
		return r
	}
	keys := func(r *payrollv1.ListAdditionsResponse) string {
		var s []string
		for _, x := range r.GetData() {
			s = append(s, x.GetNik()+"/"+x.GetType()+itoa(int(x.GetComponentId())))
		}
		return strings.Join(s, ",")
	}
	totalOf := func(r *payrollv1.ListAdditionsResponse) string {
		var s []string
		for _, x := range r.GetTotals() {
			s = append(s, x.GetType()+itoa(int(x.GetComponentId()))+"="+x.GetTotal()+"x"+itoa(int(x.GetCount())))
		}
		return strings.Join(s, ",")
	}

	// Order and totals per component (T before P, by id; sum in SQL over the whole result).
	l, err := h.ListAdditions(rw, req(nil))
	if err != nil || keys(l) != "Z157A/T5,Z157A/T7,Z157A/P2,Z157B/T5,Z157C/P2" || l.GetNextCursor() != "" {
		t.Fatalf("list = %s next=%q %v", keys(l), l.GetNextCursor(), err)
	}
	if got := totalOf(l); got != "T5=3000.40x2,T7=250.20x1,P2=150.05x2" {
		t.Fatalf("totals = %s", got)
	}
	// Fields.
	x := l.GetData()[0]
	if x.GetYymm() != yymm || x.GetNama() != "Nama Z157A" || x.GetDivision() != "SOLO" || x.GetComponentName() != "Bonus" || x.GetAmount() != "1000.10" ||
		x.GetRemarks() != "rem Z157A potong 1234" || x.GetSource() != "MANUAL" || x.GetGenerated() || x.GetCreatedBy() != "maker" || x.GetCreatedAt() == "" {
		t.Fatalf("fields %v", x)
	}
	if c := l.GetData()[4]; !c.GetGenerated() || c.GetSource() != "LOAN" || c.GetType() != "P" {
		t.Fatalf("generated row %v", c)
	}
	if l.GetTotals()[0].GetComponentName() != "Bonus" {
		t.Fatalf("total name %v", l.GetTotals()[0])
	}

	// Filters: NIK, type, component, source, and a combination (totals follow the filter).
	for name, c := range map[string]struct {
		mod    func(*payrollv1.ListAdditionsRequest)
		want   string
		totals string
	}{
		"nik":       {func(r *payrollv1.ListAdditionsRequest) { r.Nik = "Z157B" }, "Z157B/T5", "T5=2000.30x1"},
		"type P":    {func(r *payrollv1.ListAdditionsRequest) { r.Type = "P" }, "Z157A/P2,Z157C/P2", "P2=150.05x2"},
		"type T":    {func(r *payrollv1.ListAdditionsRequest) { r.Type = "T" }, "Z157A/T5,Z157A/T7,Z157B/T5", "T5=3000.40x2,T7=250.20x1"},
		"component": {func(r *payrollv1.ListAdditionsRequest) { r.ComponentId = 5 }, "Z157A/T5,Z157B/T5", "T5=3000.40x2"},
		"source":    {func(r *payrollv1.ListAdditionsRequest) { r.Source = "UPLOAD" }, "Z157A/T7", "T7=250.20x1"},
		"loan":      {func(r *payrollv1.ListAdditionsRequest) { r.Source = "LOAN" }, "Z157C/P2", "P2=50.00x1"},
		"combined":  {func(r *payrollv1.ListAdditionsRequest) { r.Nik = "Z157A"; r.Type = "T"; r.Source = "MANUAL" }, "Z157A/T5", "T5=1000.10x1"},
		"none":      {func(r *payrollv1.ListAdditionsRequest) { r.Nik = "Z157X" }, "", ""},
	} {
		if l, err = h.ListAdditions(rw, req(c.mod)); err != nil || keys(l) != c.want || totalOf(l) != c.totals {
			t.Fatalf("filter %s = %s | %s %v", name, keys(l), totalOf(l), err)
		}
	}
	// Other period is empty.
	if l, err = h.ListAdditions(rw, req(func(r *payrollv1.ListAdditionsRequest) { r.Yymm = 203102 })); err != nil || len(l.GetData()) != 0 {
		t.Fatalf("other period = %s %v", keys(l), err)
	}

	// Cursor: pages of 2; totals cover the whole result on every page.
	l, err = h.ListAdditions(rw, req(func(r *payrollv1.ListAdditionsRequest) { r.Limit = 2 }))
	if err != nil || keys(l) != "Z157A/T5,Z157A/T7" || l.GetNextCursor() != "Z157A|T|7" || totalOf(l) != "T5=3000.40x2,T7=250.20x1,P2=150.05x2" {
		t.Fatalf("page 1 = %s next=%q %v", keys(l), l.GetNextCursor(), err)
	}
	l, err = h.ListAdditions(rw, req(func(r *payrollv1.ListAdditionsRequest) { r.Limit = 2; r.Cursor = l.GetNextCursor() }))
	if err != nil || keys(l) != "Z157A/P2,Z157B/T5" || l.GetNextCursor() != "Z157B|T|5" {
		t.Fatalf("page 2 = %s next=%q %v", keys(l), l.GetNextCursor(), err)
	}
	l, err = h.ListAdditions(rw, req(func(r *payrollv1.ListAdditionsRequest) { r.Limit = 2; r.Cursor = l.GetNextCursor() }))
	if err != nil || keys(l) != "Z157C/P2" || l.GetNextCursor() != "" {
		t.Fatalf("page 3 = %s next=%q %v", keys(l), l.GetNextCursor(), err)
	}

	// Mask without salary.amount.view: rows AND totals are "***"; counts and names stay.
	l, err = h.ListAdditions(noAmt, req(nil))
	if err != nil || len(l.GetData()) != 5 || len(l.GetTotals()) != 3 {
		t.Fatalf("masked list: %v %v", l, err)
	}
	for _, x := range l.GetData() {
		if x.GetAmount() != "***" || x.GetRemarks() != "***" {
			t.Fatalf("row amount/remarks not masked: %v", x)
		}
	}
	for _, x := range l.GetTotals() {
		if x.GetTotal() != "***" || x.GetCount() == 0 {
			t.Fatalf("total not masked: %v", x)
		}
	}

	// Scope and RLS: userJkt sees JAKARTA only; asking SOLO or another company is refused; userBoth reads each division.
	if _, err = h.ListAdditions(jk, req(nil)); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt asks SOLO: %v", err)
	}
	if l, err = h.ListAdditions(jk, req(func(r *payrollv1.ListAdditionsRequest) { r.Division = "JAKARTA" })); err != nil || keys(l) != "Z157D/T5" || totalOf(l) != "T5=9999.00x1" {
		t.Fatalf("jkt JAKARTA = %s | %s %v", keys(l), totalOf(l), err)
	}
	if l, err = h.ListAdditions(both, req(func(r *payrollv1.ListAdditionsRequest) { r.Division = "JAKARTA" })); err != nil || keys(l) != "Z157D/T5" {
		t.Fatalf("both JAKARTA = %s %v", keys(l), err)
	}
	if _, err = h.ListAdditions(rw, req(func(r *payrollv1.ListAdditionsRequest) { r.Division = "JAKARTA" })); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("rw asks JAKARTA: %v", err)
	}
	if _, err = h.ListAdditions(rw, req(func(r *payrollv1.ListAdditionsRequest) { r.CompanyId = int32(otherCo) })); code(err) != apperr.CodeDivisionForbidden { //nolint:gosec // small test id
		t.Fatalf("other company: %v", err)
	}
	// Validation.
	if _, err = h.ListAdditions(rw, req(func(r *payrollv1.ListAdditionsRequest) { r.Cursor = "zz" })); code(err) != apperr.CodeValidation {
		t.Fatalf("bad cursor: %v", err)
	}
	if _, err = h.ListAdditions(rw, req(func(r *payrollv1.ListAdditionsRequest) { r.Division = "" })); code(err) != apperr.CodeValidation {
		t.Fatalf("no division: %v", err)
	}

	// Audit: one ADDITION_VIEW row per successful call, count only (no NIK, name or nominal).
	var n, leak int
	if err = ownDB.QueryRow(`SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action='ADDITION_VIEW' AND pal_after ? 'jenis' AND pal_after ? 'baris'`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("audit rows %d %v", n, err)
	}
	if err = ownDB.QueryRow(`SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action='ADDITION_VIEW' AND (pal_after::text LIKE '%Z157%' OR pal_after::text LIKE '%1000%')`).Scan(&leak); err != nil || leak != 0 {
		t.Fatalf("audit leaks NIK/nominal: %d %v", leak, err)
	}
}

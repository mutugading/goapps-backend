package e2e

import (
	"bytes"
	"database/sql"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/shopspring/decimal"
	"github.com/xuri/excelize/v2"
	"google.golang.org/grpc/peer"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T216 (D-121): bank text per division in pyr_report_division. Upsert/list through the RPCs (scope, audit, no-op),
// BANK export per division (SOLO vs JAKARTA each use their own text), a division without a row fails, and the bank file
// stays the same as before T216 when the row holds the values the environment used to carry.

// seedReportDivision stores the bank text the BANK tests used to get from PAYROLL_REPORT_* (owner, bypasses RLS); the
// row is removed when the test ends, so a test without it sees a division without bank text.
func seedReportDivision(t *testing.T, div, branch, escrow string) {
	t.Helper()
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_report_division (prd_company_id, prd_division, prd_bank_branch, prd_escrow_account,
	  prd_signer1_name, prd_signer1_title, prd_signer2_name, prd_signer2_title, created_by) VALUES (1, $1, $2, $3, 'S1', 'T1', 'S2', 'T2', 'seed')
	  ON CONFLICT (prd_company_id, prd_division) DO UPDATE SET prd_bank_branch = EXCLUDED.prd_bank_branch,
	  prd_escrow_account = EXCLUDED.prd_escrow_account, prd_signer1_name = 'S1', prd_signer1_title = 'T1', prd_signer2_name = 'S2', prd_signer2_title = 'T2'`,
		div, branch, escrow); err != nil {
		t.Fatalf("seed report division: %v", err)
	}
	t.Cleanup(func() { clearReportDivisions(t) })
}

func clearReportDivisions(t *testing.T) {
	t.Helper()
	if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_report_division`); err != nil {
		t.Errorf("cleanup report division: %v", err)
	}
}

// companyText is the company part of the bank text (Secret), as cmd/server bankText returns it.
func companyText(td time.Time) (report.BankText, error) {
	return report.BankText{CompanyName: "PT. X", FeePerTransfer: decimal.NewFromInt(2200), TransferDate: td, PeriodDate: td}, nil
}

func TestReportDivisionAPI(t *testing.T) {
	clearReportDivisions(t)
	t.Cleanup(func() { clearReportDivisions(t) })
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReportDivisions(report.NewService(appDB, auditinfra.NewWriter()))
	perms := []string{"payroll.master.company.view", "payroll.master.company.update"}
	rw := peer.NewContext(ctxFor(t, userRW, perms...), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 1}})
	both, jkt := ctxFor(t, userBoth, perms...), ctxFor(t, userJkt, perms...)
	req := func(div, branch string) *payrollv1.UpsertReportDivisionRequest {
		return &payrollv1.UpsertReportDivisionRequest{CompanyId: 1, Division: div, BankBranch: branch, EscrowAccount: "1360001",
			Signer1Name: "Ani", Signer1Title: "Direktur", Signer2Name: "Budi", Signer2Title: "Manajer"}
	}
	audits := func() string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity='pyr_report_division'`)
	}

	// Create (SOLO by a SOLO user): one CREATE audit row with the text after, division and IP.
	r, err := h.UpsertReportDivision(rw, req("SOLO", " SOLO "))
	if err != nil || r.GetData().GetBankBranch() != "SOLO" || r.GetData().GetUpdatedBy() != userRW || r.GetData().GetUpdatedAt() == "" {
		t.Fatalf("create: %v %v", err, r)
	}
	if got := scalar(t, `SELECT pal_action || '|' || pal_entity_key || '|' || pal_division || '|' || host(pal_ip) || '|' ||
	  (pal_after->>'rd_escrow_account') || '|' || (pal_after->>'rd_signer2_title') || '|' || (pal_before IS NULL)::text
	  FROM payroll.pyr_audit_log WHERE pal_entity='pyr_report_division'`); got != "CREATE|1:SOLO|SOLO|10.1.2.3|1360001|Manajer|true" {
		t.Fatalf("create audit = %s", got)
	}
	// Same text again: no-op, no audit row.
	if _, err = h.UpsertReportDivision(rw, req("SOLO", "SOLO")); err != nil || audits() != "1" {
		t.Fatalf("no-op: %v audits=%s", err, audits())
	}
	// Update: UPDATE with before/after, updated_by set.
	r, err = h.UpsertReportDivision(rw, req("SOLO", "SURAKARTA"))
	if err != nil || r.GetData().GetBankBranch() != "SURAKARTA" || audits() != "2" {
		t.Fatalf("update: %v %v audits=%s", err, r, audits())
	}
	if got := scalar(t, `SELECT (pal_before->>'rd_bank_branch') || '>' || (pal_after->>'rd_bank_branch') FROM payroll.pyr_audit_log
	  WHERE pal_entity='pyr_report_division' AND pal_action='UPDATE'`); got != "SOLO>SURAKARTA" {
		t.Fatalf("update audit = %s", got)
	}
	// Scope: a SOLO user cannot write JAKARTA; a JAKARTA user does not see SOLO.
	_, err = h.UpsertReportDivision(rw, req("JAKARTA", "JAKARTA"))
	wantCode(t, "solo user writes jakarta", err, apperr.CodeDivisionForbidden)
	if _, err = h.UpsertReportDivision(both, req("JAKARTA", "JAKARTA")); err != nil {
		t.Fatalf("both writes jakarta: %v", err)
	}
	l, err := h.ListReportDivisions(jkt, &payrollv1.ListReportDivisionsRequest{CompanyId: 1})
	if err != nil || len(l.GetData()) != 1 || l.GetData()[0].GetDivision() != "JAKARTA" {
		t.Fatalf("jkt list: %v %v", err, l)
	}
	l, err = h.ListReportDivisions(both, &payrollv1.ListReportDivisionsRequest{CompanyId: 1})
	if err != nil || len(l.GetData()) != 2 || l.GetData()[0].GetDivision() != "JAKARTA" || l.GetData()[1].GetBankBranch() != "SURAKARTA" {
		t.Fatalf("both list: %v %v", err, l)
	}
	_, err = h.ListReportDivisions(rw, &payrollv1.ListReportDivisionsRequest{CompanyId: 2})
	wantCode(t, "other company", err, apperr.CodeDivisionForbidden)
	// Validation: empty text after trim; nothing written.
	bad := req("SOLO", "SOLO")
	bad.Signer1Title = "  "
	_, err = h.UpsertReportDivision(rw, bad)
	wantCode(t, "blank title", err, apperr.CodeValidation)
	// Permission: view only cannot write.
	_, err = h.UpsertReportDivision(ctxFor(t, userRW, "payroll.master.company.view"), req("SOLO", "X"))
	wantCode(t, "view only", err, apperr.CodePermissionDenied)
	if audits() != "3" {
		t.Fatalf("refused writes audited: %s", audits())
	}
	// payroll_app has no DELETE (grants.sql): rows are only upserted.
	err = appDB.ScopedTx(both, func(tx *sql.Tx) error {
		_, e := tx.ExecContext(both, `DELETE FROM payroll.pyr_report_division`)
		return e
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("app delete: %v", err)
	}
}

func TestReportDivisionBankExport(t *testing.T) {
	const soloYYMM, jktYYMM, noRowYYMM = 204701, 204702, 204703
	clearReportDivisions(t)
	seedReportRun(t, soloYYMM, "APPROVED")
	seedReportRunDiv(t, jktYYMM, "APPROVED", "JAKARTA")
	seedReportRun(t, noRowYYMM, "APPROVED")
	seedExportEmployees(t)
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_orion_sub_acnt, pe_level, pe_cost_group, pe_bank, pe_bank_acnt_name, pe_bank_acnt_enc)
	  VALUES (1,'ZREP0001','JAKARTA','Rep Satu','ZREP0001','Executive','MGT','Bank Mandiri','Rep Satu', payroll.pgp_sym_encrypt('1234567890','` + encKey + `'))
	  ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_employee WHERE pe_nik = 'ZREP0001' AND pe_division = 'JAKARTA'`); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithReports(svc, encKey, companyText)
	both := ctxFor(t, userBoth, permsExport...)
	export := func(yymm int, div string) (*payrollv1.ExportReportResponse, error) {
		return h.ExportReport(both, &payrollv1.ExportReportRequest{Yymm: int32(yymm), Division: div, //nolint:gosec // test constant
			Kind: payrollv1.ReportKind_REPORT_KIND_BANK, TransferDate: "2047-01-26"})
	}

	// No row for SOLO yet: BUSINESS_RULE with a clear message, nothing audited, no fallback to JAKARTA's row.
	seedReportDivision(t, "JAKARTA", "JAKARTA THAMRIN", "1220002")
	pre := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT'`)
	_, err := export(noRowYYMM, "SOLO")
	wantCode(t, "solo without row", err, apperr.CodeBusinessRule)
	if err == nil || !strings.Contains(err.Error(), "divisi SOLO") {
		t.Fatalf("message: %v", err)
	}
	if post := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_action='REPORT_EXPORT'`); post != pre {
		t.Fatalf("missing row audited: %s -> %s", pre, post)
	}
	// CLI path (ExportBank) fails the same way.
	err = svc.ExportBank(both, report.Query{CompanyID: 1, YYMM: noRowYYMM, Division: "SOLO"}, encKey, report.MandiriBank,
		func(report.BankData) (int, error) { return 0, nil })
	if !errors.Is(err, report.ErrBankConfig) {
		t.Fatalf("CLI path without row: %v", err)
	}

	// Each division prints its own branch and escrow account.
	seedReportDivision(t, "SOLO", "SOLO SLAMET RIYADI", "1360001")
	for _, c := range []struct {
		yymm             int
		div, branch, acc string
	}{{soloYYMM, "SOLO", "SOLO SLAMET RIYADI", "1360001"}, {jktYYMM, "JAKARTA", "JAKARTA THAMRIN", "1220002"}} {
		resp, err := export(c.yymm, c.div)
		if err != nil {
			t.Fatalf("%s: %v", c.div, err)
		}
		f, err := excelize.OpenReader(bytes.NewReader(resp.GetFileContent()))
		if err != nil {
			t.Fatal(err)
		}
		cover, _ := f.GetRows(report.SheetCover) //nolint:errcheck // asserted
		txt := strings.Join(flatten(cover), "\n")
		if !strings.Contains(txt, "Cabang "+c.branch) || !strings.Contains(txt, "account number "+c.acc) {
			t.Fatalf("%s cover lacks its own text:\n%s", c.div, txt)
		}
		other := map[string]string{"SOLO": "1220002", "JAKARTA": "1360001"}[c.div]
		if strings.Contains(txt, other) {
			t.Fatalf("%s cover holds the other division's account", c.div)
		}
		if !strings.Contains(strings.Join(flatten(mustRows(t, f, report.SheetBank)), "\n"), "CAB. "+c.branch) {
			t.Fatalf("%s detail title lacks branch", c.div)
		}
	}

	// Golden: with the old environment values in the row, the workbook equals the one built from the pre-T216 text.
	seedReportDivision(t, "SOLO", "SOLO", "9999")
	td := time.Date(2047, 1, 26, 0, 0, 0, 0, time.UTC)
	old, _ := expText(td) //nolint:errcheck // never fails
	var want bytes.Buffer
	if err := svc.ExportBank(both, report.Query{CompanyID: 1, YYMM: soloYYMM, Division: "SOLO"}, encKey, report.MandiriBank,
		func(d report.BankData) (int, error) { return report.WriteBank(d, old, &want) }); err != nil {
		t.Fatal(err)
	}
	resp, err := export(soloYYMM, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	sameWorkbook(t, "bank golden", resp.GetFileContent(), want.Bytes())
}

func flatten(rows [][]string) []string {
	var out []string
	for _, r := range rows {
		out = append(out, strings.Join(r, " "))
	}
	return out
}

func mustRows(t *testing.T, f *excelize.File, sheet string) [][]string {
	t.Helper()
	rows, err := f.GetRows(sheet)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

package e2e

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// T109 (D-93 (1)(2)): PPH_MONTHLY and PPH_DEC_SETTLE data read from a synthetic ENGINE run as payroll_app. P1 is the
// cross-checked amount: ZREP0001 matches its remark, ZREP0002 does not (mismatch, left out), and in December a TER
// remark is skipped. OPEN, LEGACY, and foreign scope are refused.
func TestReport_PPHDoc(t *testing.T) {
	const mar, apr, may, dec = 204303, 204304, 204305, 204312
	seedReportRun(t, mar, "APPROVED")
	seedReportRun(t, dec, "APPROVED")
	seedReportRun(t, apr, "OPEN")
	seedReportRun(t, may, "APPROVED")
	run := func(m int) string {
		return `(SELECT pr_id FROM payroll.pyr_run WHERE pr_company_id=1 AND pr_division='SOLO' AND pr_yymm=` + itoa(m) + `)`
	}
	for _, q := range []string{
		`UPDATE payroll.pyr_salary_detail SET psd_tax = 2 WHERE psd_id = 901 AND psd_run_id IN (` + run(mar) + `,` + run(dec) + `)`,
		// March: G(ZREP0001) = 1000 − P4 40 = 960 → ROUND(960 × 0.5 %) = 5; ZREP0002 G = 500 → 3 (stored 4 = mismatch)
		`INSERT INTO payroll.pyr_salary_detail (psd_run_id, psd_nik, psd_type, psd_id, psd_amount, psd_remarks) VALUES
		 (` + run(mar) + `,'ZREP0001','Potongan',4,40,NULL),
		 (` + run(mar) + `,'ZREP0001','Potongan',1,5,'Kategori : A | Penghasilan : 0 - 5,400,000 | Tarif : 0.5 %'),
		 (` + run(mar) + `,'ZREP0001','Potongan',5,2,'info'),
		 (` + run(mar) + `,'ZREP0002','Potongan',1,4,'Kategori : A | Penghasilan : 0 - 5,400,000 | Tarif : 0.5 %'),
		 (` + run(dec) + `,'ZREP0001','Potongan',1,-38000,'Bruto : 72,000,000 | Pengurang : 2,160,000 | Biaya Jabatan : 3,600,000 | PTKP : 54,000,000 | PKP : 12,240,000 | PPh Setahun : 612,000 | PPh Dibayar : 650,000'),
		 (` + run(dec) + `,'ZREP0002','Potongan',1,3,'Kategori : A | Penghasilan : 0 - 5,400,000 | Tarif : 0.5 %')`,
		`UPDATE payroll.pyr_period SET pp_status = 'CLOSED' WHERE pp_company_id = 1 AND pp_division = 'SOLO' AND pp_yymm = ` + itoa(dec),
		`UPDATE payroll.pyr_run SET pr_kind = 'LEGACY' WHERE pr_company_id = 1 AND pr_division = 'SOLO' AND pr_yymm = ` + itoa(may),
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	ctx := ctxFor(t, userRW)
	q := func(m int) report.Query { return report.Query{CompanyID: 1, YYMM: m, Division: "SOLO"} }

	var mon, one report.PPHMonthlyData
	inTx(ctx, t, func(tx *sql.Tx) (err error) {
		if mon, err = report.LoadPPHMonthly(ctx, tx, q(mar), ""); err != nil {
			return err
		}
		one, err = report.LoadPPHMonthly(ctx, tx, q(mar), "ZREP0001")
		return err
	})
	if len(mon.Emps) != 1 || mon.Mismatch != 1 || mon.Skipped != 0 || mon.Status != "APPROVED" || mon.RunID == 0 {
		t.Fatalf("monthly %+v", mon)
	}
	e := mon.Emps[0]
	if e.NIK != "ZREP0001" || e.Nama != "Rep Satu" || !e.PPh.Equal(decimal.NewFromInt(5)) || !e.Gross.Equal(decimal.NewFromInt(960)) ||
		!e.PPhCompany.Equal(decimal.NewFromInt(2)) || e.Remark.Category != "A" || !e.Remark.Rate.Equal(decimal.RequireFromString("0.5")) {
		t.Fatalf("monthly emp %+v", e)
	}
	if len(one.Emps) != 1 || one.Mismatch != 0 || one.Emps[0].NIK != "ZREP0001" {
		t.Fatalf("monthly nik filter %+v", one)
	}

	var ds report.PPHDecSettleData
	inTx(ctx, t, func(tx *sql.Tx) (err error) {
		ds, err = report.LoadPPHDecSettle(ctx, tx, q(dec), "")
		return err
	})
	if len(ds.Emps) != 1 || ds.Skipped != 1 || ds.Mismatch != 0 || ds.Status != "CLOSED" {
		t.Fatalf("dec settle %+v", ds)
	}
	d := ds.Emps[0]
	if d.NIK != "ZREP0001" || !d.PPh.Equal(decimal.NewFromInt(-38000)) || !d.Remark.PPhPaid.Equal(decimal.NewFromInt(650000)) ||
		!d.CurGross.Equal(decimal.NewFromInt(1000)) {
		t.Fatalf("dec emp %+v", d)
	}

	// OPEN (no override), LEGACY run, and a caller without SOLO in scope are refused
	inTx(ctx, t, func(tx *sql.Tx) error {
		if _, err := report.LoadPPHMonthly(ctx, tx, q(apr), ""); !errors.Is(err, report.ErrPeriodNotApproved) {
			t.Errorf("OPEN: err=%v", err)
		}
		if _, err := report.LoadPPHDecSettle(ctx, tx, q(may), ""); !errors.Is(err, report.ErrNoRun) {
			t.Errorf("LEGACY: err=%v", err)
		}
		return nil
	})
	jkt := ctxFor(t, userJkt)
	inTx(jkt, t, func(tx *sql.Tx) error {
		_, err := report.LoadPPHMonthly(jkt, tx, q(mar), "")
		var ae *apperr.Error
		if !errors.As(err, &ae) || ae.Code != apperr.CodeNotFound {
			t.Errorf("JAKARTA caller: err=%v", err)
		}
		return nil
	})
}

func inTx(ctx context.Context, t *testing.T, fn func(tx *sql.Tx) error) {
	t.Helper()
	if err := appDB.ScopedTxOpts(ctx, nil, fn); err != nil {
		t.Fatal(err)
	}
}

package e2e

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
)

// T223 (D-123 (2)): `mailer send-due` sends every batch that is due. Four batches of company 1: two due, one scheduled for
// tomorrow, one CANCELLED. Two concurrent send-due runs deliver each slip exactly once; the scheduled batch goes out
// only once the clock passes its schedule; the cancelled one never.
const (
	dueYYMM1 = 203907 // due now
	dueYYMM2 = 203908 // due now
	dueYYMM3 = 203909 // scheduled for tomorrow
	dueYYMM4 = 203910 // CANCELLED
)

func TestMailerSendDue(t *testing.T) {
	for _, y := range []int{dueYYMM1, dueYYMM2, dueYYMM3, dueYYMM4} {
		seedReportRun(t, y, "APPROVED")
	}
	seedMailerBase(t)
	for _, q := range []string{`DELETE FROM payroll.pyr_distribution_item`, `DELETE FROM payroll.pyr_distribution_batch`} { // leftovers of other tests would be due too
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	fake := newFakeSMTP(t)
	start := time.Date(2039, 7, 1, 8, 0, 0, 0, time.UTC)
	nowC, nowA, nowB := start, start, start
	creator := mailSvc(fake, &nowC)
	ctx := ctxFor(t, userRW)
	cfg := report.SlipConfig{PIIKey: encKey}

	ids := map[int]int64{}
	for _, y := range []int{dueYYMM1, dueYYMM2, dueYYMM3, dueYYMM4} {
		cr, err := creator.Create(ctx, report.Query{CompanyID: 1, YYMM: y, Division: "SOLO"}, distribution.CreateOptions{})
		if err != nil || cr.Queued != 2 {
			t.Fatalf("create %d: %+v %v", y, cr, err)
		}
		ids[y] = cr.BatchID
	}
	if _, err := ownDB.Exec(`UPDATE payroll.pyr_distribution_batch SET pdb_scheduled_at=$2 WHERE pdb_id=$1`, ids[dueYYMM3], start.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := creator.Cancel(ctx, report.Query{CompanyID: 1, YYMM: dueYYMM4, Division: "SOLO"}, ids[dueYYMM4], "dibatalkan untuk uji"); err != nil {
		t.Fatal(err)
	}
	status := func(y int) string {
		return scalar(t, fmt.Sprintf(`SELECT pdb_status FROM payroll.pyr_distribution_batch WHERE pdb_id=%d`, ids[y]))
	}
	sentItems := func(y int) string {
		return scalar(t, fmt.Sprintf(`SELECT count(*)::text FROM payroll.pyr_distribution_item WHERE pdi_batch_id=%d AND pdi_status='SENT' AND pdi_attempts=1`, ids[y]))
	}

	// Two send-due runs at the same moment: each slip of the two due batches leaves exactly once.
	a, b := mailSvc(fake, &nowA), mailSvc(fake, &nowB)
	var wg sync.WaitGroup
	results := make([][]distribution.DueResult, 2)
	errs := make([]error, 2)
	for i, svc := range []*distribution.Service{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = svc.SendDue(context.WithoutCancel(ctx), distribution.DueOptions{CompanyID: 1, SlipConfig: cfg})
		}()
	}
	wg.Wait()
	sent := 0
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d: %v", i, err)
		}
		for _, r := range results[i] {
			sent += r.Send.Sent
			if r.Batch.ID == ids[dueYYMM3] || r.Batch.ID == ids[dueYYMM4] {
				t.Fatalf("worker %d handled batch %d that is not due: %+v", i, r.Batch.ID, r)
			}
			if strings.Contains(r.Line(), "@") {
				t.Fatalf("summary line holds an address: %s", r.Line())
			}
		}
	}
	if sent != 4 || fake.count() != 4 {
		t.Fatalf("sent=%d smtp=%d, want 4 (two batches x two slips): %+v", sent, fake.count(), results)
	}
	to := strings.Join(fake.to(), ",")
	if strings.Count(to, "satu@example.test") != 2 || strings.Count(to, "dua@example.test") != 2 {
		t.Fatalf("recipients %s", to)
	}
	for _, y := range []int{dueYYMM1, dueYYMM2} {
		if status(y) != "DONE" || sentItems(y) != "2" {
			t.Fatalf("batch %d: status %s, sent-with-one-attempt %s", y, status(y), sentItems(y))
		}
	}
	if status(dueYYMM3) != "DRAFT" || sentItems(dueYYMM3) != "0" {
		t.Fatalf("scheduled batch touched: %s %s", status(dueYYMM3), sentItems(dueYYMM3))
	}
	if status(dueYYMM4) != "CANCELLED" || sentItems(dueYYMM4) != "0" {
		t.Fatalf("cancelled batch touched: %s %s", status(dueYYMM4), sentItems(dueYYMM4))
	}

	// Nothing is due any more: a repeat run sends nothing.
	res, err := a.SendDue(ctx, distribution.DueOptions{CompanyID: 1, SlipConfig: cfg})
	if err != nil || len(res) != 0 || fake.count() != 4 {
		t.Fatalf("repeat run: %+v %v smtp=%d", res, err, fake.count())
	}

	// A day later the scheduled batch is due; -limit 1 caps the run, the next run finishes it.
	nowA = start.Add(25 * time.Hour)
	res, err = a.SendDue(ctx, distribution.DueOptions{CompanyID: 1, Limit: 1, SlipConfig: cfg})
	if err != nil || len(res) != 1 || res[0].Batch.ID != ids[dueYYMM3] || res[0].Send.Sent != 1 || fake.count() != 5 {
		t.Fatalf("limited run: %+v %v smtp=%d", res, err, fake.count())
	}
	res, err = a.SendDue(ctx, distribution.DueOptions{CompanyID: 1, SlipConfig: cfg})
	if err != nil || len(res) != 1 || res[0].Send.Sent != 1 || fake.count() != 6 || status(dueYYMM3) != "DONE" {
		t.Fatalf("finishing run: %+v %v smtp=%d status=%s", res, err, fake.count(), status(dueYYMM3))
	}
	if status(dueYYMM4) != "CANCELLED" || sentItems(dueYYMM4) != "0" {
		t.Fatalf("cancelled batch touched at the end: %s", status(dueYYMM4))
	}

	// Without the PII key nothing is selected or sent.
	if _, err := a.SendDue(ctx, distribution.DueOptions{CompanyID: 1}); err == nil {
		t.Fatal("send-due without PII key must fail")
	}
}

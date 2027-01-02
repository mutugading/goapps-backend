package e2e

import (
	"context"
	"database/sql"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/shopspring/decimal"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/period"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/runprogress"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/engine"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T220 (D-122): CancelRun + progress against PG18 as payroll_app. Own period (203507) so the other run tests are
// untouched. The stub engine is the one of run_api_test.go (one T001 line of 1.000.000 per employee); a gate holds
// the first calculation so the run can be cancelled while it is in CALC.
const (
	cancelYYMM  = 203507
	cancelCheck = "run-cancel"
	reqCommit   = "c0000000-0000-4000-8000-000000000001"
	reqDry      = "c0000000-0000-4000-8000-000000000002"
	reqPlain    = "c0000000-0000-4000-8000-000000000003"
	reqPlainDry = "c0000000-0000-4000-8000-000000000004"
)

type gatedHandler struct {
	h    *grpcdelivery.RunHandler
	reg  *runprogress.Registry
	mu   sync.Mutex
	gate chan struct{} // nil = calculate immediately
}

func (g *gatedHandler) hold() chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gate = make(chan struct{})
	return g.gate
}

func newGatedHandler(t *testing.T) *gatedHandler {
	t.Helper()
	runHandler(t) // seeds ZRUNS0001..3 and takes every other employee out of payroll
	g := &gatedHandler{reg: runprogress.New()}
	stub := func(in engine.Input) (engine.Result, error) {
		g.mu.Lock()
		gate := g.gate
		g.mu.Unlock()
		if gate != nil {
			<-gate
		}
		a := decimal.RequireFromString("1000000")
		return engine.Result{NIK: in.Emp.NIK, Lines: []engine.Line{{Key: engine.CompKey{Type: engine.CompT, ID: 1}, Amount: &a, Tax: true}},
			Header: &engine.Header{TotTunjangan: a}}, nil
	}
	rules := func(context.Context, *sql.Tx, run.Query, int) (run.Rules, error) {
		return run.Rules{Set: stubRules{}}, nil
	}
	w := auditinfra.NewWriter()
	svc := run.NewServiceWith(appDB, rules, w, run.Runner{Calc: stub, Workers: 1})
	g.h = grpcdelivery.NewRunHandler(svc, period.NewService(appDB, w, svc), postgres.NewRunQuery(appDB)).WithProgress(g.reg, nil)
	return g
}

var cancelSeed sync.Once

func seedCancelPeriod(t *testing.T) {
	t.Helper()
	cancelSeed.Do(func() { seedCancelRows(t) })
}

func seedCancelRows(t *testing.T) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO payroll.pyr_attd_days (pad_company_id, pad_yymm, pad_division, pad_days) VALUES (1,203507,'SOLO',26)`,
		`INSERT INTO payroll.pyr_att_snapshot (pas_company_id, pas_yymm, pas_division, pas_source_batch_ids, pas_checksum, pas_locked)
		 VALUES (1,203507,'SOLO','{1}','` + cancelCheck + `',true)`,
		`INSERT INTO payroll.pyr_att_snapshot_row (pasr_snapshot_id, pasr_kind, pasr_nik, pasr_data)
		 SELECT s.pas_snapshot_id, 'REKAP', 'ZRUNS' || lpad(g::text, 4, '0'), '{"MPAR_DAY_WORK":26,"MPAR_PAY_TOT":26}'::jsonb
		 FROM payroll.pyr_att_snapshot s, generate_series(1, 3) g WHERE s.pas_checksum = '` + cancelCheck + `'`,
	} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
}

func cancelReq(mode payrollv1.RunMode, requestID string) *payrollv1.CreateRunRequest {
	return &payrollv1.CreateRunRequest{Yymm: cancelYYMM, Division: "SOLO", CompanyId: 1, ProcessDate: "2035-07-25", Mode: mode, RequestId: requestID}
}

// waitCalc waits until the run of id is calculating (the gate holds the first NIK).
func waitCalc(t *testing.T, reg *runprogress.Registry, id string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if tr, err := reg.Lookup(id); err == nil && tr.Snapshot().Phase == runprogress.PhaseCalc {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("run %s never reached CALC", id)
}

type createResult struct {
	resp *payrollv1.CreateRunResponse
	err  error
}

func startRun(ctx context.Context, h *grpcdelivery.RunHandler, req *payrollv1.CreateRunRequest) <-chan createResult {
	ch := make(chan createResult, 1)
	go func() {
		r, err := h.CreateRun(ctx, req)
		ch <- createResult{r, err}
	}()
	return ch
}

func TestRunCancel(t *testing.T) {
	g := newGatedHandler(t)
	seedCancelPeriod(t)
	owner := ctxFor(t, userRW, permsRun...)
	notOwner := ctxFor(t, userRO, "payroll.run.dryrun.execute") // SOLO scope, no commit permission
	runs := func() string {
		return scalar(t, `SELECT count(*) FROM payroll.pyr_run WHERE pr_company_id = 1 AND pr_yymm = 203507 AND pr_division = 'SOLO'`)
	}
	audits := func(key string) string {
		return scalar(t, `SELECT count(*) FROM payroll.pyr_audit_log WHERE pal_action = 'RUN_CANCEL' AND pal_entity_key = '`+key+`'`)
	}

	// Commit cancelled in CALC: not-owner refused, owner accepted, 499, no pyr_run row, one RUN_CANCEL row.
	gate := g.hold()
	done := startRun(owner, g.h, cancelReq(payrollv1.RunMode_RUN_MODE_COMMIT, reqCommit))
	waitCalc(t, g.reg, reqCommit)
	_, err := g.h.CancelRun(notOwner, &payrollv1.CancelRunRequest{RequestId: reqCommit})
	wantCode(t, "cancel by not-owner", err, apperr.CodePermissionDenied)
	_, err = g.h.CancelRun(ctxFor(t, userJkt, permsRun...), &payrollv1.CancelRunRequest{RequestId: reqCommit})
	wantCode(t, "cancel outside scope", err, apperr.CodeNotFound)
	cr, err := g.h.CancelRun(owner, &payrollv1.CancelRunRequest{RequestId: reqCommit})
	if err != nil || cr.GetData().GetState() != payrollv1.RunProgressState_RUN_PROGRESS_STATE_CANCELLED {
		t.Fatalf("cancel: %v %v", cr, err)
	}
	if _, err = g.h.CancelRun(owner, &payrollv1.CancelRunRequest{RequestId: reqCommit}); err != nil {
		t.Fatalf("second cancel must be a no-op: %v", err)
	}
	close(gate)
	res := <-done
	if res.err != nil || res.resp.GetBase().GetIsSuccess() || res.resp.GetBase().GetStatusCode() != "499" || res.resp.GetData() != nil {
		t.Fatalf("cancelled commit = %v %v", res.resp, res.err)
	}
	if n := runs(); n != "0" {
		t.Fatalf("cancelled commit persisted %s runs", n)
	}
	if n := audits(reqCommit); n != "1" {
		t.Fatalf("RUN_CANCEL rows = %s, want 1", n)
	}
	tr, err := g.reg.Lookup(reqCommit)
	if err != nil || tr.Snapshot().State != runprogress.StateCancelled {
		t.Fatalf("registry after cancel: %v", err)
	}
	if got := scalar(t, `SELECT pal_actor || '|' || (pal_after->>'yymm') || '|' || (pal_after->>'status') FROM payroll.pyr_audit_log
		WHERE pal_action = 'RUN_CANCEL' AND pal_entity_key = '`+reqCommit+`'`); got != userRW+"|203507|CANCELLED" {
		t.Fatalf("audit = %q", got)
	}

	// Dry cancelled by a commit holder who is not the owner: 499, no audit (dry is never audited).
	gate = g.hold()
	done = startRun(owner, g.h, cancelReq(payrollv1.RunMode_RUN_MODE_DRY, reqDry))
	waitCalc(t, g.reg, reqDry)
	if _, err = g.h.CancelRun(ctxFor(t, userBoth, permsRun...), &payrollv1.CancelRunRequest{RequestId: reqDry}); err != nil {
		t.Fatalf("cancel by commit holder: %v", err)
	}
	close(gate)
	if res = <-done; res.err != nil || res.resp.GetBase().GetStatusCode() != "499" {
		t.Fatalf("cancelled dry = %v %v", res.resp, res.err)
	}
	if n := audits(reqDry); n != "0" {
		t.Fatalf("dry cancel wrote %s audit rows", n)
	}

	// A reused request_id is refused; an unknown one is NOT_FOUND.
	_, err = g.h.CreateRun(owner, cancelReq(payrollv1.RunMode_RUN_MODE_DRY, reqDry))
	wantCode(t, "reused request_id", err, apperr.CodeConflict)
	_, err = g.h.CancelRun(owner, &payrollv1.CancelRunRequest{RequestId: "c0000000-0000-4000-8000-0000000000ff"})
	wantCode(t, "unknown request_id", err, apperr.CodeNotFound)
}

// Without request_id the run is unchanged; with request_id (not cancelled) dry totals/employees and the committed
// input_hash, totals and line count are identical (D-122 (1): engine, rules and persist untouched).
func TestRunCancel_RequestIDSameResult(t *testing.T) {
	g := newGatedHandler(t)
	seedCancelPeriod(t)
	owner := ctxFor(t, userRW, permsRun...)
	dryA, err := g.h.CreateRun(owner, cancelReq(payrollv1.RunMode_RUN_MODE_DRY, ""))
	if err != nil {
		t.Fatalf("dry: %v", err)
	}
	dryB, err := g.h.CreateRun(owner, cancelReq(payrollv1.RunMode_RUN_MODE_DRY, reqPlainDry))
	if err != nil {
		t.Fatalf("dry with request_id: %v", err)
	}
	a, b := dryA.GetData(), dryB.GetData()
	if a.GetTotalTunjangan() != b.GetTotalTunjangan() || a.GetTotalPotongan() != b.GetTotalPotongan() || a.GetEmployeeCount() != b.GetEmployeeCount() ||
		a.GetLineCount() != b.GetLineCount() || len(dryA.GetEmployees()) != len(dryB.GetEmployees()) || a.GetTotalTunjangan() != "3000000.00" {
		t.Fatalf("dry differs: %v vs %v", a, b)
	}
	if tr, err := g.reg.Lookup(reqPlainDry); err != nil || tr.Snapshot().State != runprogress.StateDone || tr.Snapshot().Done != 3 {
		t.Fatalf("dry progress: %v", err)
	}

	head := func(id int64) string {
		return scalar(t, `SELECT pr_input_hash || '|' || pr_tot_tunjangan || '|' || pr_tot_potongan || '|' || pr_line_count
			FROM payroll.pyr_run WHERE pr_id = `+strconv.FormatInt(id, 10))
	}
	c1, err := g.h.CreateRun(owner, cancelReq(payrollv1.RunMode_RUN_MODE_COMMIT, ""))
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	c2, err := g.h.CreateRun(owner, cancelReq(payrollv1.RunMode_RUN_MODE_COMMIT, reqPlain))
	if err != nil {
		t.Fatalf("commit with request_id: %v", err)
	}
	if h1, h2 := head(c1.GetData().GetRunId()), head(c2.GetData().GetRunId()); h1 != h2 {
		t.Fatalf("commit differs: %s vs %s", h1, h2)
	}
	if tr, err := g.reg.Lookup(reqPlain); err != nil || tr.Snapshot().State != runprogress.StateDone || tr.Snapshot().Phase != runprogress.PhasePersist {
		t.Fatalf("commit progress: %v", err)
	}
	if _, err = g.h.CancelRun(owner, &payrollv1.CancelRunRequest{RequestId: reqPlain}); err == nil {
		t.Fatal("cancel after the run finished must fail")
	}
}

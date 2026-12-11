package oracle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/finance/internal/domain/erpintegration"
)

// goldenAllowlist pins the exact allowlist (§S-T1). Changing, adding or
// removing any statement must fail this test and needs CODEOWNERS review.
var goldenAllowlist = map[StatementKey]string{
	KeyW1InsertBatch: "87c162ce3f523013a6bec6747831d9ed7fabf0939160d9bb4eaf1e90e213133a",
	KeyW1InsertCost:  "3bb2fa44e1fb783bc45977d644c8e769aed0c08a5aaff8fa66ef5e7b863cfa07",
	KeyW2ValuateAdj:  "810dd33981ec98cc4486592c8979ff45ff1d4808b582ec7de0e6bdd20ac21d51",
	KeyW2ApproveAdj:  "bcbe3ceeca5e2fd893aedacbe4d33e5067b89686c14803e30d4f5dfdc8a4272c",
	KeyW2RestoreAdj:  "355d3e2cae6ee754331e453b7c194c70b340833d412c182f63ec259d96e1d785",
	KeyW2LockBatch:   "17ab53f3dbdfd359c115c054100f18e8c53dde793751fe930138d61182e72f24",
}

func TestAllowlist_GoldenKeysAndHashes(t *testing.T) {
	if len(allowlist) != 6 || len(goldenAllowlist) != 6 {
		t.Fatalf("allowlist must hold exactly 6 keys, has %d", len(allowlist))
	}
	for key, text := range allowlist {
		want, ok := goldenAllowlist[key]
		if !ok {
			t.Errorf("unexpected allowlist key %q", key)
			continue
		}
		sum := sha256.Sum256([]byte(text))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("allowlist text for %q changed: sha256 %s, golden %s", key, got, want)
		}
	}
	for key := range goldenAllowlist {
		if _, ok := allowlist[key]; !ok {
			t.Errorf("allowlist key %q removed", key)
		}
	}
	if len(AllowlistKeys()) != 6 {
		t.Errorf("AllowlistKeys must return 6 keys")
	}
}

func TestAllowlist_TextShape(t *testing.T) {
	forbidden := regexp.MustCompile(`(?i)\b(DELETE|TRUNCATE|DROP|ALTER|CREATE|GRANT|REVOKE|MERGE|RENAME|UPDATE|COMMIT|ROLLBACK|EXECUTE)\b`)
	for key, text := range allowlist {
		if forbidden.MatchString(text) {
			t.Errorf("%s contains a forbidden verb: %s", key, text)
		}
		switch {
		case strings.HasPrefix(string(key), "W1_"):
			if !strings.HasPrefix(text, "INSERT INTO MGTDAT.GAP_STD_") {
				t.Errorf("%s must be an INSERT into GAP_STD_*: %s", key, text)
			}
		case strings.HasPrefix(string(key), "W2_"):
			if !strings.HasPrefix(text, "BEGIN MGTDAT.PKG_GAP_ADJ.") || !strings.HasSuffix(text, "; END;") {
				t.Errorf("%s must be a single PKG_GAP_ADJ call: %s", key, text)
			}
		default:
			t.Errorf("unexpected key family %s", key)
		}
	}
}

func TestAllowlist_InsertCostBindCountMatchesColumns(t *testing.T) {
	text, ok := Statement(KeyW1InsertCost)
	if !ok {
		t.Fatal("W1_INSERT_COST missing")
	}
	binds := regexp.MustCompile(`:\d+`).FindAllString(text, -1)
	if len(binds) != len(W1InsertCostColumns) {
		t.Fatalf("bind count %d != column count %d", len(binds), len(W1InsertCostColumns))
	}
	for _, col := range W1InsertCostColumns {
		if !strings.Contains(text, col) {
			t.Errorf("column %s missing from W1_INSERT_COST", col)
		}
	}
	if len(binds) != 30 || W1InsertCostColumns[29] != "GSC_COST_VERSION" {
		t.Errorf("W1_INSERT_COST must bind 30 columns ending with GSC_COST_VERSION")
	}
	if strings.Contains(text, "GSC_PUSHED_DT") {
		t.Error("GSC_PUSHED_DT must not be bound")
	}
}

func TestDisabledWriter_AllMethodsRefuse(t *testing.T) {
	w := NewDisabledWriter()
	ctx := context.Background()
	if _, err := w.InsertBatch(ctx, erpintegration.PushBatch{}, nil); !errors.Is(err, erpintegration.ErrWriterDisabled) {
		t.Errorf("InsertBatch: %v", err)
	}
	if _, err := w.ValuateAdj(ctx, 1); !errors.Is(err, erpintegration.ErrWriterDisabled) {
		t.Errorf("ValuateAdj: %v", err)
	}
	if _, err := w.ApproveAdj(ctx, 1, "u"); !errors.Is(err, erpintegration.ErrWriterDisabled) {
		t.Errorf("ApproveAdj: %v", err)
	}
	if _, err := w.RestoreAdj(ctx, 1); !errors.Is(err, erpintegration.ErrWriterDisabled) {
		t.Errorf("RestoreAdj: %v", err)
	}
	if _, err := w.LockBatch(ctx, 1); !errors.Is(err, erpintegration.ErrWriterDisabled) {
		t.Errorf("LockBatch: %v", err)
	}
}

func TestFakeWriter_HappyPathAndRerun(t *testing.T) {
	f := NewFakeWriter()
	ctx := context.Background()
	res, err := f.InsertBatch(ctx, erpintegration.PushBatch{BatchID: 7, Period: "202609"}, make([]erpintegration.PushRow, 3))
	if err != nil || res.CostRows != 3 || res.BatchRows != 1 {
		t.Fatalf("insert: %+v %v", res, err)
	}
	if _, err := f.ValuateAdj(ctx, 7); err != nil {
		t.Fatalf("valuate: %v", err)
	}
	s, err := f.ValuateAdj(ctx, 7)
	if err != nil || !strings.HasPrefix(s.Text, "ALREADY_DONE") {
		t.Fatalf("rerun valuate should be ALREADY_DONE: %+v %v", s, err)
	}
	if _, err := f.ApproveAdj(ctx, 7, "approver"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if _, err := f.LockBatch(ctx, 7); err != nil {
		t.Fatalf("lock: %v", err)
	}
	if st, _ := f.Status(7); st != FakeStatusLocked {
		t.Fatalf("status %s", st)
	}
	if len(f.Calls()) != 5 || f.RowCount(7) != 3 {
		t.Fatalf("calls %d rows %d", len(f.Calls()), f.RowCount(7))
	}
	if _, err := f.InsertBatch(ctx, erpintegration.PushBatch{BatchID: 7}, nil); err == nil {
		t.Fatal("duplicate batch insert must fail (ORA-00001)")
	}
	if _, err := f.InsertBatch(ctx, erpintegration.PushBatch{BatchID: 8, Mode: erpintegration.ModeShadow}, nil); !errors.Is(err, erpintegration.ErrShadowNotPushable) {
		t.Fatalf("SHADOW batch must be refused, got %v", err)
	}
}

func TestFakeWriter_Injections(t *testing.T) {
	f := NewFakeWriter()
	ctx := context.Background()
	if _, err := f.InsertBatch(ctx, erpintegration.PushBatch{BatchID: 1, Period: "202609"}, nil); err != nil {
		t.Fatal(err)
	}
	f.InjectBusy(KeyW2ValuateAdj, 2)
	for i := 0; i < 2; i++ {
		if _, err := f.ValuateAdj(ctx, 1); !errors.Is(err, erpintegration.ErrOracleBusy) {
			t.Fatalf("attempt %d: expected busy, got %v", i, err)
		}
	}
	if _, err := f.ValuateAdj(ctx, 1); err != nil {
		t.Fatalf("third attempt should succeed: %v", err)
	}
	f.Inject(KeyW2ApproveAdj, erpintegration.ErrOutcomeUnknown)
	if _, err := f.ApproveAdj(ctx, 1, "u"); !errors.Is(err, erpintegration.ErrOutcomeUnknown) {
		t.Fatalf("expected unknown, got %v", err)
	}
	for _, code := range []int{20901, 20902, 20903, 20904, 20905, 20910, 20911, 20912} {
		f.InjectOraCode(KeyW2LockBatch, code)
		_, err := f.LockBatch(ctx, 1)
		var ae *erpintegration.OracleAppError
		if !errors.As(err, &ae) || ae.Code != code {
			t.Fatalf("expected ORA-%d, got %v", code, err)
		}
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := f.RestoreAdj(cctx, 1); !errors.Is(err, erpintegration.ErrOracleTimeout) {
		t.Fatalf("expected timeout, got %v", err)
	}
}

func TestFakeWriter_FrozenPeriodAndWrongStatus(t *testing.T) {
	f := NewFakeWriter()
	ctx := context.Background()
	if _, err := f.InsertBatch(ctx, erpintegration.PushBatch{BatchID: 2, Period: "202608"}, nil); err != nil {
		t.Fatal(err)
	}
	var ae *erpintegration.OracleAppError
	if _, err := f.LockBatch(ctx, 2); !errors.As(err, &ae) || ae.Code != erpintegration.OraCode20903 {
		t.Fatalf("lock of PUSHED batch must fail, got %v", err)
	}
	f.FreezePeriod("202608")
	if _, err := f.ValuateAdj(ctx, 2); !errors.As(err, &ae) || ae.Code != erpintegration.OraPeriodFrozen {
		t.Fatalf("expected ORA-20901, got %v", err)
	}
	if _, err := f.ValuateAdj(ctx, 99); !errors.As(err, &ae) || ae.Code != erpintegration.OraCode20902 {
		t.Fatalf("unknown batch expected 20902, got %v", err)
	}
}

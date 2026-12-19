package distribution

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
)

// fakeDue wires runDue with in-memory effects: sent counts per batch, locked batches, and an optional send error.
type fakeDue struct {
	batches  []DueBatch
	locked   map[int64]bool
	sendErr  map[int64]error
	perBatch int // emails each Send delivers (bounded by the Limit it receives)
	sent     []int64
	limits   map[int64]int
	unlocked []int64
}

func (f *fakeDue) deps() dueDeps {
	return dueDeps{
		list: func(context.Context, DueOptions) ([]DueBatch, error) { return f.batches, nil },
		lock: func(_ context.Context, id int64) (func(), bool, error) {
			if f.locked[id] {
				return nil, false, nil
			}
			return func() { f.unlocked = append(f.unlocked, id) }, true, nil
		},
		send: func(_ context.Context, o SendOptions) (SendResult, error) {
			f.sent = append(f.sent, o.BatchID)
			if f.limits == nil {
				f.limits = map[int64]int{}
			}
			f.limits[o.BatchID] = o.Limit
			n := f.perBatch
			if o.Limit > 0 && n > o.Limit {
				n = o.Limit
			}
			return SendResult{Sent: n}, f.sendErr[o.BatchID]
		},
	}
}

func batch(id int64) DueBatch {
	return DueBatch{ID: id, Query: report.Query{CompanyID: 1, YYMM: 202701, Division: "SOLO"}}
}

func TestRunDue_SkipsLockedAndContinuesAfterError(t *testing.T) {
	f := &fakeDue{batches: []DueBatch{batch(1), batch(2), batch(3)}, perBatch: 2,
		locked: map[int64]bool{2: true}, sendErr: map[int64]error{3: errors.New("rcpt satu@example.test ditolak")}}
	res, err := runDue(context.Background(), f.deps(), DueOptions{CompanyID: 1})
	if err == nil || !strings.Contains(err.Error(), "1 dari 3") {
		t.Fatalf("want aggregate error, got %v", err)
	}
	if len(res) != 3 || res[0].State != DueOK || res[1].State != DueSkipLock || res[2].State != DueError {
		t.Fatalf("results %+v", res)
	}
	if strings.Contains(res[2].Err, "satu@") || strings.Contains(res[2].Line(), "satu@") {
		t.Fatalf("address leaked: %s", res[2].Line())
	}
	if len(f.sent) != 2 || f.sent[0] != 1 || f.sent[1] != 3 {
		t.Fatalf("sent batches %v", f.sent)
	}
	if len(f.unlocked) != 2 { // the locked batch took no lock; both others released theirs, also the failed one
		t.Fatalf("unlocked %v", f.unlocked)
	}
	if !strings.Contains(res[0].Line(), "batch=1") || !strings.Contains(res[0].Line(), "terkirim=2") {
		t.Fatalf("line %q", res[0].Line())
	}
}

func TestRunDue_LimitSpansBatches(t *testing.T) {
	f := &fakeDue{batches: []DueBatch{batch(1), batch(2), batch(3)}, perBatch: 3}
	res, err := runDue(context.Background(), f.deps(), DueOptions{CompanyID: 1, Limit: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 || f.limits[1] != 4 || f.limits[2] != 1 || res[0].Send.Sent != 3 || res[1].Send.Sent != 1 {
		t.Fatalf("limit not shared: %+v limits=%v", res, f.limits)
	}
}

func TestRunDue_Cancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fakeDue{batches: []DueBatch{batch(1)}}
	res, err := runDue(ctx, f.deps(), DueOptions{CompanyID: 1})
	if !errors.Is(err, context.Canceled) || len(res) != 0 || len(f.sent) != 0 {
		t.Fatalf("res=%v err=%v sent=%v", res, err, f.sent)
	}
}

func TestSendDue_RequiresPIIKey(t *testing.T) {
	s := &Service{}
	if _, err := s.SendDue(context.Background(), DueOptions{CompanyID: 1, SlipConfig: report.SlipConfig{PIIKey: "  "}}); !errors.Is(err, report.ErrNoPIIKey) {
		t.Fatalf("err %v", err)
	}
}

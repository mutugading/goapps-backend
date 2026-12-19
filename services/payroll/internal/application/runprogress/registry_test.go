package runprogress

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

const (
	idA   = "11111111-1111-4111-8111-111111111111"
	owner = "user-a"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newReg() (*Registry, *clock) {
	c := &clock{t: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)}
	return NewWithClock(DefaultTTL, c.now), c
}

func who(u string) scope.Identity { return scope.Identity{UserID: u} }

func TestRegister_DuplicateAndEmpty(t *testing.T) {
	r, _ := newReg()
	if _, _, err := r.Register(context.Background(), "", Owner{UserID: owner}); err == nil {
		t.Fatal("empty id must be refused")
	}
	if _, _, err := r.Register(context.Background(), idA, Owner{UserID: owner}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Register(context.Background(), idA, Owner{UserID: owner}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate = %v", err)
	}
}

func TestProgress_PhasesAndFinish(t *testing.T) {
	r, _ := newReg()
	_, tr, err := r.Register(context.Background(), idA, Owner{UserID: owner})
	if err != nil {
		t.Fatal(err)
	}
	if s := tr.Snapshot(); s.Phase != PhaseLoad || s.State != StateRunning || s.Total != 0 {
		t.Fatalf("start = %+v", s)
	}
	tr.Calc(3)
	tr.Done()
	tr.Done()
	if s := tr.Snapshot(); s.Phase != PhaseCalc || s.Done != 2 || s.Total != 3 {
		t.Fatalf("calc = %+v", s)
	}
	if err := tr.Persist(); err != nil {
		t.Fatal(err)
	}
	if got := tr.Finish(nil); got != StateDone {
		t.Fatalf("finish = %s", got)
	}
	if got := tr.Finish(errors.New("late")); got != StateDone {
		t.Fatalf("second finish changed state to %s", got)
	}
	select {
	case <-tr.Finished():
	default:
		t.Fatal("Finished not closed")
	}
}

func TestFinish_Failed(t *testing.T) {
	r, _ := newReg()
	_, tr, _ := r.Register(context.Background(), idA, Owner{UserID: owner}) //nolint:errcheck // fresh registry
	if got := tr.Finish(errors.New("boom")); got != StateFailed {
		t.Fatalf("finish = %s", got)
	}
}

func TestCancel_OwnerOtherForcePersist(t *testing.T) {
	r, _ := newReg()
	ctx, tr, err := r.Register(context.Background(), idA, Owner{UserID: owner})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Cancel(idA, who("user-b"), false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("other user = %v", err)
	}
	if _, _, err := r.Cancel(idA, scope.Identity{}, true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("anonymous = %v", err)
	}
	s, first, err := r.Cancel(idA, who(owner), false)
	if err != nil || !first || s.State != StateCancelled {
		t.Fatalf("owner cancel = %+v %v %v", s, first, err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("run context must be cancelled")
	}
	if _, first, err := r.Cancel(idA, who("user-b"), true); err != nil || first {
		t.Fatalf("second cancel must be a no-op: %v %v", first, err)
	}
	if err := tr.Persist(); !errors.Is(err, context.Canceled) {
		t.Fatalf("persist after cancel = %v", err)
	}
	if got := tr.Finish(context.Canceled); got != StateCancelled {
		t.Fatalf("finish = %s", got)
	}
	if by, ok := tr.CancelledBy(); !ok || by.UserID != owner {
		t.Fatalf("cancelled by = %v %v", by, ok)
	}

	// Commit holder (force) may cancel someone else's run; PERSIST and finished runs are refused.
	const idB, idC = "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	_, _, _ = r.Register(context.Background(), idB, Owner{UserID: owner}) //nolint:errcheck // fresh id
	if _, first, err := r.Cancel(idB, who("checker"), true); err != nil || !first {
		t.Fatalf("force cancel = %v", err)
	}
	_, tc, _ := r.Register(context.Background(), idC, Owner{UserID: owner, Commit: true}) //nolint:errcheck // fresh id
	if err := tc.Persist(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Cancel(idC, who(owner), false); !errors.Is(err, ErrPersist) {
		t.Fatalf("persist cancel = %v", err)
	}
	tc.Finish(nil)
	if _, _, err := r.Cancel(idC, who(owner), false); !errors.Is(err, ErrFinished) {
		t.Fatalf("finished cancel = %v", err)
	}
	if _, _, err := r.Cancel("44444444-4444-4444-8444-444444444444", who(owner), true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown = %v", err)
	}
}

func TestTTL_RemovesFinishedOnly(t *testing.T) {
	r, c := newReg()
	_, tr, _ := r.Register(context.Background(), idA, Owner{UserID: owner}) //nolint:errcheck // fresh registry
	c.add(2 * DefaultTTL)
	if _, err := r.Lookup(idA); err != nil {
		t.Fatal("a running entry never expires")
	}
	tr.Finish(nil)
	c.add(DefaultTTL - time.Second)
	if _, err := r.Subscribe(idA); err != nil {
		t.Fatal("finished entry must stay inside the TTL")
	}
	c.add(time.Second)
	if _, err := r.Lookup(idA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired = %v", err)
	}
	if _, _, err := r.Register(context.Background(), idA, Owner{UserID: owner}); err != nil {
		t.Fatalf("id is free again after the TTL: %v", err)
	}
}

// Run with -race: workers count Done while watchers read snapshots and another goroutine cancels.
func TestConcurrent(t *testing.T) {
	r, _ := newReg()
	_, tr, _ := r.Register(context.Background(), idA, Owner{UserID: owner}) //nolint:errcheck // fresh registry
	tr.Calc(1000)
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 125; i++ {
				tr.Done()
			}
		}()
	}
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				_ = tr.Snapshot()
				_, _ = r.Lookup(idA) //nolint:errcheck // race probe
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _, _ = r.Cancel(idA, who(owner), false) //nolint:errcheck // race probe
	}()
	wg.Wait()
	tr.Finish(context.Canceled)
	if s := tr.Snapshot(); s.Done != 1000 || s.State != StateCancelled {
		t.Fatalf("final = %+v", s)
	}
}

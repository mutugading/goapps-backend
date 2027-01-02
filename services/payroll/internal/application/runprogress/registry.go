// Package runprogress is the in-process registry of in-flight payroll runs (D-122 (2)): a client passes its own
// request_id to CreateRun, and CancelRun / WatchRunProgress address the run by that id. The registry lives in one
// payroll-api replica (replicas 1); entries are removed 60 s after the run ends.
package runprogress

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// Phase is the stage of a run (D-122 (2)).
type Phase string

// Phases of a run. PERSIST is the commit transaction and cannot be cancelled (D-122 (3)).
const (
	PhaseLoad    Phase = "LOAD"
	PhaseCalc    Phase = "CALC"
	PhasePersist Phase = "PERSIST"
)

// State is the lifecycle state of a run (D-122 (4)).
type State string

// States of a run. CANCELLED is reported as soon as a cancel is accepted; the run ends shortly after.
const (
	StateRunning   State = "RUNNING"
	StateDone      State = "DONE"
	StateCancelled State = "CANCELLED"
	StateFailed    State = "FAILED"
)

// DefaultTTL is how long a finished entry stays visible (D-122 (2)).
const DefaultTTL = 60 * time.Second

// Registry errors.
var (
	ErrNotFound  = errors.New("runprogress: request_id not found")
	ErrDuplicate = errors.New("runprogress: request_id already registered")
	ErrForbidden = errors.New("runprogress: only the owner or a commit holder may cancel")
	ErrPersist   = errors.New("runprogress: run is persisting and cannot be cancelled")
	ErrFinished  = errors.New("runprogress: run already finished")
	errEmptyID   = errors.New("runprogress: empty request_id")
)

// Owner describes who started a run and where; the handler checks scope against CompanyID/Division.
type Owner struct {
	UserID    string
	CompanyID int16
	Division  string
	YYMM      int
	Commit    bool // commit mode (a cancelled commit writes RUN_CANCEL)
}

// Snapshot is the progress of one run at a point in time.
type Snapshot struct {
	RequestID string
	Phase     Phase
	Done      int
	Total     int
	State     State
}

// Registry maps request_id to its Tracker. Safe for concurrent use.
type Registry struct {
	mu  sync.Mutex
	m   map[string]*Tracker
	ttl time.Duration
	now func() time.Time
}

// New returns a Registry with DefaultTTL and the wall clock.
func New() *Registry { return NewWithClock(DefaultTTL, time.Now) }

// NewWithClock returns a Registry with an explicit TTL and clock (tests).
func NewWithClock(ttl time.Duration, now func() time.Time) *Registry {
	return &Registry{m: map[string]*Tracker{}, ttl: ttl, now: now}
}

// Register adds a running entry in phase LOAD and returns a context that CancelRun cancels. The id must be new
// (also against finished entries still inside the TTL).
func (r *Registry) Register(ctx context.Context, id string, o Owner) (context.Context, *Tracker, error) {
	if id == "" {
		return ctx, nil, errEmptyID
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked()
	if _, dup := r.m[id]; dup {
		return ctx, nil, ErrDuplicate
	}
	cctx, cancel := context.WithCancel(ctx)
	t := &Tracker{id: id, owner: o, cancel: cancel, phase: PhaseLoad, state: StateRunning,
		finished: make(chan struct{}), now: r.now}
	r.m[id] = t
	return cctx, t, nil
}

// Lookup returns the tracker of id (running, or finished inside the TTL).
func (r *Registry) Lookup(id string) (*Tracker, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepLocked()
	t, ok := r.m[id]
	if !ok {
		return nil, ErrNotFound
	}
	return t, nil
}

// Subscribe is Lookup for a watcher: Snapshot gives the current progress, Finished closes when the run ends.
func (r *Registry) Subscribe(id string) (*Tracker, error) { return r.Lookup(id) }

// Cancel cancels the run of id on behalf of by. Only the owner (same subject) or, with force (holder of
// payroll.run.salary.commit), anyone may cancel; PERSIST is refused. A second cancel is a no-op (first = false), so
// the caller writes the RUN_CANCEL audit only once.
func (r *Registry) Cancel(id string, by scope.Identity, force bool) (snap Snapshot, first bool, err error) {
	t, err := r.Lookup(id)
	if err != nil {
		return Snapshot{}, false, err
	}
	return t.requestCancel(by, force)
}

// sweepLocked drops entries finished longer than the TTL ago. Called with r.mu held.
func (r *Registry) sweepLocked() {
	now := r.now()
	for id, t := range r.m {
		if t.expired(now, r.ttl) {
			delete(r.m, id)
		}
	}
}

// Tracker is the progress of one run. Done is called by calculation workers concurrently.
type Tracker struct {
	id     string
	owner  Owner
	cancel context.CancelFunc
	now    func() time.Time
	done   atomic.Int64

	mu          sync.Mutex
	phase       Phase
	total       int
	state       State
	cancelled   bool
	cancelledBy scope.Identity
	finishedAt  time.Time
	finished    chan struct{}
}

// Owner returns who started the run.
func (t *Tracker) Owner() Owner { return t.owner }

// Calc enters phase CALC with the number of employees to calculate.
func (t *Tracker) Calc(total int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state == StateRunning && t.phase == PhaseLoad {
		t.phase, t.total = PhaseCalc, total
	}
}

// Done counts one calculated employee (atomic, called by the workers).
func (t *Tracker) Done() { t.done.Add(1) }

// Persist enters phase PERSIST; from then on a cancel is refused. It fails when a cancel was accepted before, so
// the commit stops before writing anything.
func (t *Tracker) Persist() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancelled {
		return context.Canceled
	}
	t.phase = PhasePersist
	return nil
}

// CancelledBy reports whether a cancel was accepted and by whom.
func (t *Tracker) CancelledBy() (scope.Identity, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cancelledBy, t.cancelled
}

// Finish ends the run and returns its final state: CANCELLED when a cancel was accepted, otherwise DONE (err nil)
// or FAILED. Only the first call counts; it releases the run context and wakes the watchers.
func (t *Tracker) Finish(err error) State {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.finishedAt.IsZero() {
		return t.state
	}
	switch {
	case t.cancelled:
		t.state = StateCancelled
	case err == nil:
		t.state = StateDone
	default:
		t.state = StateFailed
	}
	t.finishedAt = t.now()
	close(t.finished)
	t.cancel()
	return t.state
}

// Finished is closed when the run ends.
func (t *Tracker) Finished() <-chan struct{} { return t.finished }

// Snapshot returns the current progress.
func (t *Tracker) Snapshot() Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snapshotLocked()
}

func (t *Tracker) snapshotLocked() Snapshot {
	st := t.state
	if st == StateRunning && t.cancelled {
		st = StateCancelled
	}
	return Snapshot{RequestID: t.id, Phase: t.phase, Done: int(t.done.Load()), Total: t.total, State: st}
}

func (t *Tracker) requestCancel(by scope.Identity, force bool) (Snapshot, bool, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if by.UserID == "" || (by.UserID != t.owner.UserID && !force) {
		return Snapshot{}, false, ErrForbidden
	}
	if t.cancelled {
		return t.snapshotLocked(), false, nil
	}
	if !t.finishedAt.IsZero() {
		return Snapshot{}, false, ErrFinished
	}
	if t.phase == PhasePersist {
		return Snapshot{}, false, ErrPersist
	}
	t.cancelled, t.cancelledBy = true, by
	t.cancel()
	return t.snapshotLocked(), true, nil
}

func (t *Tracker) expired(now time.Time, ttl time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.finishedAt.IsZero() && now.Sub(t.finishedAt) >= ttl
}

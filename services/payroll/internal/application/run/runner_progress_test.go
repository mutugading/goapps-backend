package run

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
)

type countProgress struct {
	total   atomic.Int64
	done    atomic.Int64
	persist error
}

func (p *countProgress) Calc(n int)     { p.total.Store(int64(n)) }
func (p *countProgress) Done()          { p.done.Add(1) }
func (p *countProgress) Persist() error { return p.persist }

// T220 (D-122 (4)): the progress callback counts every NIK (including per-NIK errors) and changes nothing in the
// result: same Results, Warnings, Summary and InputHash as a run without callback.
func TestRunner_DryRunWithProgress_SameResult(t *testing.T) {
	r := Runner{Calc: fakeCalc, Workers: 4}
	loaded := Result{Inputs: syntheticInputs(6)}
	plain, err := r.DryRun(context.Background(), loaded)
	if err != nil {
		t.Fatal(err)
	}
	p := &countProgress{}
	with, err := r.DryRunWith(context.Background(), loaded, p)
	if err != nil {
		t.Fatal(err)
	}
	if p.total.Load() != 6 || p.done.Load() != 6 {
		t.Fatalf("progress total=%d done=%d, want 6/6", p.total.Load(), p.done.Load())
	}
	if plain.InputHash != with.InputHash || !reflect.DeepEqual(plain.Summary, with.Summary) ||
		!reflect.DeepEqual(plain.Warnings, with.Warnings) || len(plain.Results) != len(with.Results) {
		t.Fatal("progress must not change the dry run result")
	}
}

func TestRunner_DryRunWithProgress_Cancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Runner{Calc: fakeCalc, Workers: 2}.DryRunWith(ctx, Result{Inputs: syntheticInputs(4)}, &countProgress{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

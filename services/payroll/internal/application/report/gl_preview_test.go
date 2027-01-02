package report

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// failTx fails the test when the service opens a transaction.
type failTx struct{ t *testing.T }

func (f failTx) ScopedTx(context.Context, func(*sql.Tx) error) error {
	f.t.Fatal("transaction opened")
	return nil
}

func (f failTx) ScopedTxOpts(context.Context, *sql.TxOptions, func(*sql.Tx) error) error {
	f.t.Fatal("transaction opened")
	return nil
}

func (f failTx) ScopedTxOptsLocked(context.Context, *sql.TxOptions, string, string, func(*sql.Tx) error) error {
	f.t.Fatal("locked transaction opened")
	return nil
}

// Without an actor the preview is refused before any read (the audit row needs one).
func TestPreviewGL_NoActor(t *testing.T) {
	s := NewService(failTx{t}, nil)
	if _, err := s.PreviewGL(context.Background(), Query{CompanyID: 1, YYMM: 202701, Division: "SOLO"}); !errors.Is(err, ErrNoActor) {
		t.Fatalf("err = %v, want ErrNoActor", err)
	}
}

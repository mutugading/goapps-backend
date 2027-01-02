package glsetup

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

type noTx struct{ t *testing.T }

func (n noTx) ScopedTx(context.Context, func(*sql.Tx) error) error {
	n.t.Fatal("transaction opened")
	return nil
}

func (n noTx) ScopedTxOpts(context.Context, *sql.TxOptions, func(*sql.Tx) error) error {
	n.t.Fatal("transaction opened")
	return nil
}

func (n noTx) ScopedTxOptsLocked(context.Context, *sql.TxOptions, string, string, func(*sql.Tx) error) error {
	n.t.Fatal("transaction opened")
	return nil
}

func codeOf(err error) apperr.Code {
	var ae *apperr.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

// T256: a rejection without a note and a caller without identity are refused before any transaction.
func TestDecideByID_RefusedBeforeTx(t *testing.T) {
	s := NewService(noTx{t}, nil)
	sc, err := scope.New(1, "SOLO")
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: "u1", Scopes: []scope.Scope{sc}})
	if _, err := s.DecideByID(ctx, 1, false, " ", nil); codeOf(err) != apperr.CodeValidation {
		t.Fatalf("reject without note: %v", err)
	}
	if _, err := s.DecideByID(context.Background(), 1, true, "", nil); !errors.Is(err, scope.ErrNoIdentity) {
		t.Fatalf("no identity: %v", err)
	}
	blank := scope.WithIdentity(context.Background(), scope.Identity{UserID: " ", Scopes: []scope.Scope{sc}})
	if _, err := s.DecideByID(blank, 1, true, "", nil); !errors.Is(err, scope.ErrNoIdentity) {
		t.Fatalf("blank actor: %v", err)
	}
	if _, err := s.ProposeChecked(blank, Proposal{CompanyID: 1, Action: ActDisable, Effective: 202701, Reason: "r",
		Key: Key{Division: "SOLO", Journal: "GAJI", Group: "G", Kind: KindPayable}}, "", nil); !errors.Is(err, scope.ErrNoIdentity) {
		t.Fatalf("propose blank actor: %v", err)
	}
}

func TestMapDecideErr(t *testing.T) {
	for state, want := range map[string]apperr.Code{
		"P0002": apperr.CodeNotFound, "42501": apperr.CodePermissionDenied, "22023": apperr.CodeValidation,
	} {
		if got := codeOf(mapDecideErr(&pgconn.PgError{Code: state, Message: "gl setup: x"}, 1)); got != want {
			t.Errorf("%s: %s, want %s", state, got, want)
		}
	}
	if got := codeOf(mapDecideErr(&pgconn.PgError{Code: "P0001", Message: "gl setup: pengajuan 1 sudah APPLIED"}, 1)); got != apperr.CodeConflict {
		t.Errorf("already decided: %s", got)
	}
	if got := codeOf(mapDecideErr(&pgconn.PgError{Code: "P0001", Message: "gl setup: periode efektif 202601 harus sesudah"}, 1)); got != apperr.CodeBusinessRule {
		t.Errorf("period rule: %s", got)
	}
}

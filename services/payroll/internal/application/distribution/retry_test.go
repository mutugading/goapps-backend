package distribution

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

func TestCheckReason(t *testing.T) {
	for in, ok := range map[string]bool{
		"":                       false,
		"abcd":                   false,
		"   abcd   ":             false,
		"abcde":                  true,
		"  salah periode  ":      true,
		"ééééé":                  true, // runes, not bytes
		strings.Repeat("x", 500): true,
		strings.Repeat("x", 501): false,
	} {
		got, err := CheckReason(in)
		if (err == nil) != ok {
			t.Errorf("%q: err %v, want ok=%v", in, err, ok)
		}
		if err != nil {
			var ae *apperr.Error
			if !errors.As(err, &ae) || ae.Code != apperr.CodeValidation {
				t.Errorf("%q: %v is not VALIDATION", in, err)
			}
		} else if got != strings.TrimSpace(in) {
			t.Errorf("%q trimmed to %q", in, got)
		}
	}
}

// queueErr turns only the plain refusals of the CLI use cases into BUSINESS_RULE; everything else passes unchanged.
func TestQueueErr(t *testing.T) {
	code := func(err error) apperr.Code {
		var ae *apperr.Error
		if errors.As(err, &ae) {
			return ae.Code
		}
		return ""
	}
	if queueErr(nil) != nil {
		t.Fatal("nil")
	}
	plain := fmt.Errorf("item NIK %s masih %s; rcpt a.b@example.test", "N1", StQueued)
	got := queueErr(plain)
	if code(got) != apperr.CodeBusinessRule || strings.Contains(got.Error(), "a.b@") {
		t.Fatalf("plain refusal: %v", got)
	}
	wrapped := fmt.Errorf("read batch: %w", errors.New("conn reset"))
	if got := queueErr(wrapped); got != wrapped {
		t.Fatalf("wrapped error changed: %v", got)
	}
	nf := errBatchNotFound()
	if got := queueErr(nf); code(got) != apperr.CodeNotFound {
		t.Fatalf("domain error changed: %v", got)
	}
	for _, e := range []error{context.Canceled, report.ErrPeriodNotApproved, ErrNoTemplate} {
		if got := queueErr(e); !errors.Is(got, e) || code(got) != "" {
			t.Fatalf("%v mapped to %v", e, got)
		}
	}
}

// busy rewords only RUN_IN_PROGRESS (40001 from a REPEATABLE READ conflict) for the queue; other errors pass unchanged.
func TestBusy(t *testing.T) {
	got := busy(apperr.New(apperr.CodeRunInProgress, "periode ini baru saja diubah proses lain; ulangi", nil))
	var ae *apperr.Error
	if !errors.As(got, &ae) || ae.Code != apperr.CodeRunInProgress || !strings.Contains(ae.Message, "batch distribusi") {
		t.Fatalf("busy: %v", got)
	}
	nf := errBatchNotFound()
	if busy(nf) != nf || busy(nil) != nil {
		t.Fatal("other errors must pass unchanged")
	}
}

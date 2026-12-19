package grpc

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/runprogress"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

const (
	reqOwner = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	reqOther = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
)

func progressCtx(t *testing.T, user, division string, perms ...string) context.Context {
	t.Helper()
	sc, err := scope.New(1, division)
	if err != nil {
		t.Fatal(err)
	}
	ctx := scope.WithIdentity(context.Background(), scope.Identity{UserID: user, Scopes: []scope.Scope{sc}})
	return context.WithValue(ctx, AuthPermissionsKey, perms)
}

func wantPayrollCode(t *testing.T, name string, err error, want apperr.Code) {
	t.Helper()
	if got, ok := CodeFromError(err); !ok || got != want {
		t.Fatalf("%s: err = %v, want %s", name, err, want)
	}
}

func TestCancelRun_PermissionMapped(t *testing.T) {
	for _, m := range []string{"CancelRun", "WatchRunProgress"} {
		if rpcPermissions["/payroll.v1.PayrollService/"+m] != permRunDry {
			t.Fatalf("%s must need %s (D-122 (4))", m, permRunDry)
		}
	}
}

func TestCancelRun_OwnerOtherCommitHolderPersist(t *testing.T) {
	reg := runprogress.New()
	h := (&RunHandler{}).WithProgress(reg, nil)
	ownerCtx := progressCtx(t, "owner", "SOLO", permRunDry)
	otherCtx := progressCtx(t, "other", "SOLO", permRunDry)
	commitCtx := progressCtx(t, "checker", "SOLO", permRunDry, permRunCommit)
	jktCtx := progressCtx(t, "owner", "JAKARTA", permRunDry, permRunCommit)

	runCtx, _, err := reg.Register(context.Background(), reqOwner, runprogress.Owner{UserID: "owner", CompanyID: 1, Division: "SOLO", YYMM: 203501})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.CancelRun(otherCtx, &payrollv1.CancelRunRequest{RequestId: reqOwner})
	wantPayrollCode(t, "other user", err, apperr.CodePermissionDenied)
	_, err = h.CancelRun(jktCtx, &payrollv1.CancelRunRequest{RequestId: reqOwner})
	wantPayrollCode(t, "outside scope", err, apperr.CodeNotFound)
	_, err = h.CancelRun(ownerCtx, &payrollv1.CancelRunRequest{RequestId: reqOther})
	wantPayrollCode(t, "unknown", err, apperr.CodeNotFound)

	resp, err := h.CancelRun(ownerCtx, &payrollv1.CancelRunRequest{RequestId: reqOwner})
	if err != nil || resp.GetData().GetState() != payrollv1.RunProgressState_RUN_PROGRESS_STATE_CANCELLED {
		t.Fatalf("owner cancel: %v %v", resp, err)
	}
	if !errors.Is(runCtx.Err(), context.Canceled) {
		t.Fatal("the run context must be cancelled")
	}

	// A commit holder may cancel another user's run; PERSIST is refused (FAILED_PRECONDITION).
	_, tr, err := reg.Register(context.Background(), reqOther, runprogress.Owner{UserID: "owner", CompanyID: 1, Division: "SOLO", Commit: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.Persist(); err != nil {
		t.Fatal(err)
	}
	_, err = h.CancelRun(commitCtx, &payrollv1.CancelRunRequest{RequestId: reqOther})
	wantPayrollCode(t, "persist", err, apperr.CodeBusinessRule)
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("persist grpc code = %s, want FailedPrecondition", status.Code(err))
	}
}

func TestCancelRun_CommitHolderCancelsOther(t *testing.T) {
	reg := runprogress.New()
	h := (&RunHandler{}).WithProgress(reg, nil)
	if _, _, err := reg.Register(context.Background(), reqOwner, runprogress.Owner{UserID: "owner", CompanyID: 1, Division: "SOLO"}); err != nil {
		t.Fatal(err)
	}
	resp, err := h.CancelRun(progressCtx(t, "checker", "SOLO", permRunDry, permRunCommit), &payrollv1.CancelRunRequest{RequestId: reqOwner})
	if err != nil || resp.GetData().GetState() != payrollv1.RunProgressState_RUN_PROGRESS_STATE_CANCELLED {
		t.Fatalf("commit holder cancel: %v %v", resp, err)
	}
}

func TestCancelRun_NoRegistryUnimplemented(t *testing.T) {
	_, err := (&RunHandler{}).CancelRun(context.Background(), &payrollv1.CancelRunRequest{RequestId: reqOwner})
	if status.Code(err) != codes.Unimplemented {
		t.Fatalf("err = %v", err)
	}
}

type fakeStream struct {
	grpc.ServerStream
	ctx  context.Context
	sent []*payrollv1.WatchRunProgressResponse
}

func (f *fakeStream) Context() context.Context { return f.ctx }
func (f *fakeStream) Send(m *payrollv1.WatchRunProgressResponse) error {
	f.sent = append(f.sent, m)
	return nil
}

func TestWatchRunProgress_StreamsUntilFinished(t *testing.T) {
	reg := runprogress.New()
	ctx := progressCtx(t, "owner", "SOLO", permRunDry)
	auth := func(context.Context, string, any) (context.Context, error) { return ctx, nil }
	h := (&RunHandler{}).WithProgress(reg, auth)
	_, tr, err := reg.Register(context.Background(), reqOwner, runprogress.Owner{UserID: "owner", CompanyID: 1, Division: "SOLO"})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		tr.Calc(2)
		tr.Done()
		time.Sleep(300 * time.Millisecond)
		tr.Done()
		tr.Finish(nil)
	}()
	fs := &fakeStream{ctx: context.Background()}
	if err := h.WatchRunProgress(&payrollv1.WatchRunProgressRequest{RequestId: reqOwner}, fs); err != nil {
		t.Fatal(err)
	}
	last := fs.sent[len(fs.sent)-1].GetData()
	if len(fs.sent) < 2 || last.GetState() != payrollv1.RunProgressState_RUN_PROGRESS_STATE_DONE || last.GetDone() != 2 || last.GetTotal() != 2 {
		t.Fatalf("events = %v", fs.sent)
	}

	// Unknown id = NOT_FOUND; a refused auth refuses the stream; no auth configured = fail closed.
	err = h.WatchRunProgress(&payrollv1.WatchRunProgressRequest{RequestId: reqOther}, &fakeStream{ctx: context.Background()})
	wantPayrollCode(t, "unknown", err, apperr.CodeNotFound)
	deny := (&RunHandler{}).WithProgress(reg, func(context.Context, string, any) (context.Context, error) {
		return nil, status.Error(codes.PermissionDenied, "no")
	})
	if err := deny.WatchRunProgress(&payrollv1.WatchRunProgressRequest{RequestId: reqOwner}, &fakeStream{ctx: context.Background()}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("denied auth = %v", err)
	}
	none := (&RunHandler{}).WithProgress(reg, nil)
	if err := none.WatchRunProgress(&payrollv1.WatchRunProgressRequest{RequestId: reqOwner}, &fakeStream{ctx: context.Background()}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("no auth = %v", err)
	}
}

func TestUnaryAsStreamAuth_RunsPermissionCheck(t *testing.T) {
	inject := func(perms ...string) grpc.UnaryServerInterceptor {
		return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
			return h(context.WithValue(ctx, AuthPermissionsKey, perms), req)
		}
	}
	method := methodWatchRunProgress
	if _, err := UnaryAsStreamAuth(inject(), PermissionInterceptor())(context.Background(), method, nil); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("missing permission = %v", err)
	}
	ctx, err := UnaryAsStreamAuth(inject(permRunDry), PermissionInterceptor())(context.Background(), method, nil)
	if err != nil || !HasPermission(ctx, permRunDry) {
		t.Fatalf("allowed = %v", err)
	}
}

package grpc

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/rs/zerolog/log"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	commonv1 "github.com/mutugading/goapps-backend/gen/common/v1"
	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/runprogress"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
)

// T220 (D-122): CancelRun + WatchRunProgress over the in-process registry of runs started with a request_id.
const (
	methodWatchRunProgress = "/payroll.v1.PayrollService/WatchRunProgress"
	statusRunCancelled     = "499" // D-122 (3): client closed request, the UI shows "dibatalkan"
	msgRunCancelled        = "run dibatalkan"
	progressInterval       = 250 * time.Millisecond // at most 4 events per second (D-122 (4))
	fieldRequestID         = "request_id"
)

func init() {
	const svc = "/payroll.v1.PayrollService/"
	// Same permission as CreateRun (D-122 (4)); canceling another user's run additionally needs permRunCommit.
	rpcPermissions[svc+"CancelRun"] = permRunDry
	rpcPermissions[methodWatchRunProgress] = permRunDry
}

// StreamAuthFunc authenticates and authorizes a server-streaming call (the unary interceptor chain does not run
// for streams) and returns the context carrying the caller identity.
type StreamAuthFunc func(ctx context.Context, fullMethod string, req any) (context.Context, error)

// UnaryAsStreamAuth runs the given unary interceptors (auth, permission, validation) in order for a stream
// request, so a stream gets exactly the checks of a unary RPC (fail closed: any error refuses the stream).
func UnaryAsStreamAuth(ics ...grpc.UnaryServerInterceptor) StreamAuthFunc {
	return func(ctx context.Context, fullMethod string, req any) (context.Context, error) {
		info := &grpc.UnaryServerInfo{FullMethod: fullMethod}
		var out context.Context
		final := func(c context.Context, _ any) (any, error) {
			out = c
			return nil, nil //nolint:nilnil // only the context is needed
		}
		h := grpc.UnaryHandler(final)
		for i := len(ics) - 1; i >= 0; i-- {
			ic, next := ics[i], h
			h = func(c context.Context, r any) (any, error) { return ic(c, r, info, next) }
		}
		if _, err := h(ctx, req); err != nil {
			return nil, err
		}
		if out == nil {
			return nil, status.Error(codes.Unauthenticated, "authentication required")
		}
		return out, nil
	}
}

// WithProgress wires the run registry and the stream authentication (T220). Without a registry request_id is
// ignored and CancelRun/WatchRunProgress answer UNIMPLEMENTED.
func (h *RunHandler) WithProgress(reg *runprogress.Registry, auth StreamAuthFunc) *RunHandler {
	h.progress, h.streamAuth = reg, auth
	return h
}

// register adds the run to the registry when the request carries a request_id (D-122 (2)); otherwise ctx is
// returned unchanged with a nil tracker (previous behavior).
func (h *RunHandler) register(ctx context.Context, r *payrollv1.CreateRunRequest, company int16, commit bool) (context.Context, *runprogress.Tracker, error) {
	id := r.GetRequestId()
	if id == "" || h.progress == nil {
		return ctx, nil, nil
	}
	user, _ := identityOf(ctx)
	rctx, t, err := h.progress.Register(ctx, id, runprogress.Owner{UserID: user, CompanyID: company, Division: r.GetDivision(),
		YYMM: int(r.GetYymm()), Commit: commit})
	if errors.Is(err, runprogress.ErrDuplicate) {
		return ctx, nil, apperr.New(apperr.CodeConflict, "request_id sudah dipakai", map[string]string{keyField: fieldRequestID})
	}
	return rctx, t, err
}

// progressOf adapts a tracker to run.Progress (a nil tracker must stay a nil interface).
func progressOf(t *runprogress.Tracker) run.Progress {
	if t == nil {
		return nil
	}
	return t
}

// finishRun ends the tracker and reports whether the run was cancelled (D-122 (3)).
func finishRun(t *runprogress.Tracker, err error) bool {
	if t == nil {
		return false
	}
	return t.Finish(err) == runprogress.StateCancelled
}

// cancelledBase is the response base of a cancelled run: HTTP 499, nothing persisted (D-122 (3)).
func cancelledBase() *commonv1.BaseResponse {
	return &commonv1.BaseResponse{IsSuccess: false, StatusCode: statusRunCancelled, Message: msgRunCancelled}
}

// CancelRun cancels an in-flight run (D-122 (3)): the owner (same JWT subject) or a holder of
// payroll.run.salary.commit; the run must be inside the caller scope (outside = NOT_FOUND, like GetRun). PERSIST is
// refused with FAILED_PRECONDITION. A cancelled commit writes one RUN_CANCEL audit row.
func (h *RunHandler) CancelRun(ctx context.Context, r *payrollv1.CancelRunRequest) (*payrollv1.CancelRunResponse, error) {
	if h.progress == nil {
		return nil, status.Error(codes.Unimplemented, "run progress not configured")
	}
	t, err := h.lookupRun(ctx, r.GetRequestId())
	if err != nil {
		return nil, fail(ctx, err)
	}
	id, _ := scope.FromContext(ctx)
	snap, first, err := h.progress.Cancel(r.GetRequestId(), id, HasPermission(ctx, permRunCommit)) // no SUPER_ADMIN bypass (D-79 (4))
	if err != nil {
		return nil, fail(ctx, cancelErr(err))
	}
	if o := t.Owner(); first && o.Commit {
		if err := h.runs.AuditCancel(ctx, run.CancelAudit{CompanyID: o.CompanyID, Division: o.Division,
			YYMM: o.YYMM, RequestID: snap.RequestID, Done: snap.Done, Total: snap.Total, IP: caller(ctx).IP}); err != nil {
			log.Error().Err(err).Str("request_id", snap.RequestID).Msg("RUN_CANCEL audit failed")
		}
	}
	return &payrollv1.CancelRunResponse{Base: ok("Run dibatalkan"), Data: progressPB(snap)}, nil
}

// lookupRun finds the run and hides a run outside the caller scope (NOT_FOUND, no existence leak).
func (h *RunHandler) lookupRun(ctx context.Context, requestID string) (*runprogress.Tracker, error) {
	notFound := apperr.New(apperr.CodeNotFound, "request_id tidak dikenal", map[string]string{keyField: fieldRequestID})
	t, err := h.progress.Lookup(requestID)
	if err != nil {
		return nil, notFound
	}
	o := t.Owner()
	if err := requireDivision(ctx, o.CompanyID, o.Division); err != nil {
		return nil, notFound
	}
	return t, nil
}

func cancelErr(err error) error {
	switch {
	case errors.Is(err, runprogress.ErrForbidden):
		return apperr.New(apperr.CodePermissionDenied, "hanya pemilik run atau pemegang "+permRunCommit+" yang boleh membatalkan", nil)
	case errors.Is(err, runprogress.ErrPersist):
		return apperr.New(apperr.CodeBusinessRule, "run sedang menyimpan hasil (PERSIST); tidak dapat dibatalkan", nil)
	case errors.Is(err, runprogress.ErrFinished):
		return apperr.New(apperr.CodeConflict, "run sudah selesai", nil)
	case errors.Is(err, runprogress.ErrNotFound):
		return apperr.New(apperr.CodeNotFound, "request_id tidak dikenal", map[string]string{keyField: fieldRequestID})
	default:
		return err
	}
}

// WatchRunProgress streams the progress of a run: the current snapshot, then changes at most every 250 ms, then
// the final event, after which the stream ends (D-122 (4)).
func (h *RunHandler) WatchRunProgress(r *payrollv1.WatchRunProgressRequest, stream grpc.ServerStreamingServer[payrollv1.WatchRunProgressResponse]) error {
	if h.progress == nil {
		return status.Error(codes.Unimplemented, "run progress not configured")
	}
	if h.streamAuth == nil {
		return status.Error(codes.Unauthenticated, "authentication required") // fail closed
	}
	ctx, err := h.streamAuth(stream.Context(), methodWatchRunProgress, r)
	if err != nil {
		return err
	}
	t, err := h.lookupRun(ctx, r.GetRequestId())
	if err != nil {
		return ToStatusError(err)
	}
	return watch(ctx, t, progressInterval, func(s runprogress.Snapshot) error {
		return stream.Send(&payrollv1.WatchRunProgressResponse{Data: progressPB(s)})
	})
}

// watch sends the first snapshot, every change at most once per interval, and the final snapshot.
func watch(ctx context.Context, t *runprogress.Tracker, interval time.Duration, send func(runprogress.Snapshot) error) error {
	last := t.Snapshot()
	if err := send(last); err != nil {
		return err
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return status.FromContextError(ctx.Err()).Err()
		case <-t.Finished():
			return send(t.Snapshot())
		case <-tick.C:
			if s := t.Snapshot(); s != last {
				if err := send(s); err != nil {
					return err
				}
				last = s
			}
		}
	}
}

func progressPB(s runprogress.Snapshot) *payrollv1.RunProgress {
	return &payrollv1.RunProgress{RequestId: s.RequestID, Phase: string(s.Phase), Done: clampInt32(s.Done),
		Total: clampInt32(s.Total), State: statePB(s.State)}
}

func statePB(s runprogress.State) payrollv1.RunProgressState {
	switch s {
	case runprogress.StateRunning:
		return payrollv1.RunProgressState_RUN_PROGRESS_STATE_RUNNING
	case runprogress.StateDone:
		return payrollv1.RunProgressState_RUN_PROGRESS_STATE_DONE
	case runprogress.StateCancelled:
		return payrollv1.RunProgressState_RUN_PROGRESS_STATE_CANCELLED
	case runprogress.StateFailed:
		return payrollv1.RunProgressState_RUN_PROGRESS_STATE_FAILED
	default:
		return payrollv1.RunProgressState_RUN_PROGRESS_STATE_UNSPECIFIED
	}
}

func clampInt32(v int) int32 {
	if v > math.MaxInt32 {
		return math.MaxInt32
	}
	if v < 0 {
		return 0
	}
	return int32(v) //nolint:gosec // bounds checked above
}

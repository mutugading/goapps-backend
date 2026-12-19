package grpc

import (
	"context"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/attendance"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// Attendance snapshot read RPCs (D-103, T149). Mapped to payroll.report.data.view (D-103 (2)); no salary nominals. Scope and
// RLS decide which snapshots are visible; a snapshot outside the scope is NOT_FOUND. Rows carry NIK and name: nothing of
// them is logged or audited.

func init() {
	const svc = "/payroll.v1.PayrollService/"
	for _, m := range []string{"ListAttSnapshots", "GetAttSnapshot", "ListAttSnapshotRows", "CompareAttendance"} {
		rpcPermissions[svc+m] = permReportView
	}
}

// AttendanceReader reads attendance snapshots (attendance.Service).
type AttendanceReader interface {
	ListSnapshots(ctx context.Context, f attendance.SnapshotFilter) ([]attendance.Snapshot, string, error)
	GetSnapshot(ctx context.Context, id int64) (attendance.Snapshot, error)
	ListRows(ctx context.Context, f attendance.RowFilter) ([]attendance.Row, string, error)
	Compare(ctx context.Context, q attendance.CompareQuery) (attendance.CompareResult, error)
}

// WithAttendance wires the attendance snapshot read RPCs (T149); without it they answer INTERNAL "not configured".
func (h *RunHandler) WithAttendance(a AttendanceReader) *RunHandler {
	h.att = a
	return h
}

func (h *RunHandler) attReady() error {
	if h.att == nil {
		return apperr.New(apperr.CodeInternal, "attendance read is not configured", nil)
	}
	return nil
}

// ListAttSnapshots lists snapshots of a company (newest id first, keyset cursor): validation → service (scope).
func (h *RunHandler) ListAttSnapshots(ctx context.Context, r *payrollv1.ListAttSnapshotsRequest) (*payrollv1.ListAttSnapshotsResponse, error) {
	if err := h.attReady(); err != nil {
		return nil, fail(ctx, err)
	}
	switch {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return nil, fail(ctx, companyBad())
	case len(r.GetDivision()) > 30:
		return nil, fail(ctx, distBad(keyDivision))
	case r.GetYymm() < 0 || r.GetYymm() > 999912:
		return nil, fail(ctx, distBad("yymm"))
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return nil, fail(ctx, distBad("limit"))
	case len(r.GetCursor()) > 100:
		return nil, fail(ctx, distBad("cursor"))
	}
	out, next, err := h.att.ListSnapshots(ctx, attendance.SnapshotFilter{CompanyID: i16(r.GetCompanyId()), Division: r.GetDivision(),
		YYMM: int(r.GetYymm()), Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListAttSnapshotsResponse{Base: ok("OK"), NextCursor: next}
	for _, s := range out {
		resp.Data = append(resp.Data, attSnapshotPB(s))
	}
	return resp, nil
}

// GetAttSnapshot returns one snapshot's meta; outside the scope = NOT_FOUND.
func (h *RunHandler) GetAttSnapshot(ctx context.Context, r *payrollv1.GetAttSnapshotRequest) (*payrollv1.GetAttSnapshotResponse, error) {
	if err := h.attReady(); err != nil {
		return nil, fail(ctx, err)
	}
	if r.GetId() <= 0 {
		return nil, fail(ctx, distBad("id"))
	}
	s, err := h.att.GetSnapshot(ctx, r.GetId())
	if err != nil {
		return nil, fail(ctx, err)
	}
	return &payrollv1.GetAttSnapshotResponse{Base: ok("OK"), Data: attSnapshotPB(s)}, nil
}

// ListAttSnapshotRows lists the rows of one snapshot (ascending kind, NIK; keyset cursor).
func (h *RunHandler) ListAttSnapshotRows(ctx context.Context, r *payrollv1.ListAttSnapshotRowsRequest) (*payrollv1.ListAttSnapshotRowsResponse, error) {
	if err := h.attReady(); err != nil {
		return nil, fail(ctx, err)
	}
	switch {
	case r.GetId() <= 0:
		return nil, fail(ctx, distBad("id"))
	case !inSet(r.GetKind(), "", "REKAP", "ADD", "SCH"):
		return nil, fail(ctx, distBad("kind"))
	case len(r.GetNik()) > 15:
		return nil, fail(ctx, distBad("nik"))
	case r.GetLimit() < 0 || r.GetLimit() > 200:
		return nil, fail(ctx, distBad("limit"))
	case len(r.GetCursor()) > 100:
		return nil, fail(ctx, distBad("cursor"))
	}
	out, next, err := h.att.ListRows(ctx, attendance.RowFilter{ID: r.GetId(), Kind: r.GetKind(), NIK: r.GetNik(),
		Limit: int(r.GetLimit()), Cursor: r.GetCursor()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.ListAttSnapshotRowsResponse{Base: ok("OK"), NextCursor: next}
	for _, x := range out {
		row := &payrollv1.AttSnapshotRow{Kind: x.Kind, Nik: x.NIK, Nama: x.Nama, Data: x.Data}
		if x.PremiFail != nil {
			v := int32(*x.PremiFail) //nolint:gosec // 0/1 flag
			row.PremiFail = &v
		}
		if x.BerasFail != nil {
			v := int32(*x.BerasFail) //nolint:gosec // 0/1 flag
			row.BerasFail = &v
		}
		resp.Data = append(resp.Data, row)
	}
	return resp, nil
}

func attSnapshotPB(s attendance.Snapshot) *payrollv1.AttSnapshot {
	counts := make(map[string]int32, len(s.RowCounts))
	for k, n := range s.RowCounts {
		counts[k] = int32(n) //nolint:gosec // row count per snapshot is small
	}
	return &payrollv1.AttSnapshot{Id: s.ID, CompanyId: int32(s.CompanyID), Yymm: int32(s.YYMM), Division: s.Division, Source: s.Source, //nolint:gosec // YYYYMM small
		RowCounts: counts, Locked: s.Locked, Checksum: s.Checksum, CreatedBy: s.CreatedBy, CreatedAt: s.CreatedAt, RunIds: s.RunIDs}
}

// attCategories maps the service categories to the proto enum (05§9; NIK_CHANGED deferred).
var attCategories = map[string]payrollv1.AttCompareCategory{
	attendance.CatNewInHRIS:        payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_NEW_IN_HRIS,
	attendance.CatMissingInHRIS:    payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_MISSING_IN_HRIS,
	attendance.CatChanged:          payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_CHANGED,
	attendance.CatDivisionMismatch: payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_DIVISION_MISMATCH,
	attendance.CatDerivedDiff:      payrollv1.AttCompareCategory_ATT_COMPARE_CATEGORY_DERIVED_DIFF,
}

// CompareAttendance compares staging, the active master and the newest SYNC snapshot of one period (05§9, T150). Read only;
// one group per category in enum order, at most 2000 items each.
func (h *RunHandler) CompareAttendance(ctx context.Context, r *payrollv1.CompareAttendanceRequest) (*payrollv1.CompareAttendanceResponse, error) {
	if err := h.attReady(); err != nil {
		return nil, fail(ctx, err)
	}
	switch y := r.GetYymm(); {
	case r.GetCompanyId() <= 0 || r.GetCompanyId() > 32767:
		return nil, fail(ctx, companyBad())
	case y < 190001 || y > 999912 || y%100 < 1 || y%100 > 12:
		return nil, fail(ctx, distBad("yymm"))
	case r.GetDivision() == "" || len(r.GetDivision()) > 30:
		return nil, fail(ctx, distBad(keyDivision))
	}
	res, err := h.att.Compare(ctx, attendance.CompareQuery{CompanyID: i16(r.GetCompanyId()), YYMM: int(r.GetYymm()), Division: r.GetDivision()})
	if err != nil {
		return nil, fail(ctx, err)
	}
	resp := &payrollv1.CompareAttendanceResponse{Base: ok("OK"), SnapshotId: res.SnapshotID}
	for _, g := range res.Groups {
		pg := &payrollv1.AttCompareGroup{Category: attCategories[g.Category], Count: int32(g.Count), Truncated: g.Truncated} //nolint:gosec // NIK count per division
		for _, it := range g.Items {
			pi := &payrollv1.AttCompareItem{Nik: it.NIK, Nama: it.Nama, OtherDivision: it.OtherDivision}
			for _, d := range it.Diffs {
				pi.Diffs = append(pi.Diffs, &payrollv1.AttColumnDiff{Column: d.Column, OldValue: d.Old, NewValue: d.New})
			}
			pg.Items = append(pg.Items, pi)
		}
		resp.Groups = append(resp.Groups, pg)
	}
	return resp, nil
}

package grpc

import (
	"context"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/attendance"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeAtt struct {
	calls int
	sf    attendance.SnapshotFilter
	rf    attendance.RowFilter
	snaps []attendance.Snapshot
	rows  []attendance.Row
	next  string
	err   error
}

func (f *fakeAtt) ListSnapshots(_ context.Context, sf attendance.SnapshotFilter) ([]attendance.Snapshot, string, error) {
	f.calls++
	f.sf = sf
	return f.snaps, f.next, f.err
}

func (f *fakeAtt) GetSnapshot(_ context.Context, _ int64) (attendance.Snapshot, error) {
	f.calls++
	if len(f.snaps) == 0 {
		return attendance.Snapshot{}, f.err
	}
	return f.snaps[0], f.err
}

func (f *fakeAtt) ListRows(_ context.Context, rf attendance.RowFilter) ([]attendance.Row, string, error) {
	f.calls++
	f.rf = rf
	return f.rows, f.next, f.err
}

func TestAttendanceRPCs_Mapped(t *testing.T) {
	for _, m := range []string{"ListAttSnapshots", "GetAttSnapshot", "ListAttSnapshotRows"} {
		if p := rpcPermissions["/payroll.v1.PayrollService/"+m]; p != permReportView {
			t.Errorf("%s mapped to %q", m, p)
		}
	}
}

func TestAttendanceRPCs_Rejects(t *testing.T) {
	f := &fakeAtt{}
	h := (&RunHandler{}).WithAttendance(f)
	ctx := glCtx(t, permReportView)
	code := func(err error) apperr.Code { c, _ := CodeFromError(err); return c }
	for name, c := range map[string]struct {
		call func() error
		want apperr.Code
	}{
		"list no company": {func() error { _, e := h.ListAttSnapshots(ctx, &payrollv1.ListAttSnapshotsRequest{}); return e }, apperr.CodeValidation},
		"list bad limit": {func() error {
			_, e := h.ListAttSnapshots(ctx, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1, Limit: 201})
			return e
		}, apperr.CodeValidation},
		"list bad yymm": {func() error {
			_, e := h.ListAttSnapshots(ctx, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1, Yymm: 1000000})
			return e
		}, apperr.CodeValidation},
		"get no id":  {func() error { _, e := h.GetAttSnapshot(ctx, &payrollv1.GetAttSnapshotRequest{}); return e }, apperr.CodeValidation},
		"rows no id": {func() error { _, e := h.ListAttSnapshotRows(ctx, &payrollv1.ListAttSnapshotRowsRequest{}); return e }, apperr.CodeValidation},
		"rows bad kind": {func() error {
			_, e := h.ListAttSnapshotRows(ctx, &payrollv1.ListAttSnapshotRowsRequest{Id: 1, Kind: "X"})
			return e
		}, apperr.CodeValidation},
		"rows long nik": {func() error {
			_, e := h.ListAttSnapshotRows(ctx, &payrollv1.ListAttSnapshotRowsRequest{Id: 1, Nik: "1234567890123456"})
			return e
		}, apperr.CodeValidation},
		"list unwired": {func() error {
			_, e := (&RunHandler{}).ListAttSnapshots(ctx, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1})
			return e
		}, apperr.CodeInternal},
		"rows unwired": {func() error {
			_, e := (&RunHandler{}).ListAttSnapshotRows(ctx, &payrollv1.ListAttSnapshotRowsRequest{Id: 1})
			return e
		}, apperr.CodeInternal},
	} {
		if err := c.call(); code(err) != c.want {
			t.Errorf("%s = %v, want %q", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("service reached %d times by refused requests", f.calls)
	}
}

func TestAttendanceRPCs_Map(t *testing.T) {
	one := 1
	f := &fakeAtt{
		snaps: []attendance.Snapshot{{ID: 7, CompanyID: 1, YYMM: 202701, Division: "SOLO", Source: "SYNC", RowCounts: map[string]int{"REKAP": 3, "ADD": 1},
			Locked: true, Checksum: "c", CreatedBy: "u", CreatedAt: "2027-01-02T03:04:05Z", RunIDs: []int64{9, 4}}},
		rows: []attendance.Row{{Kind: "REKAP", NIK: "N1", Nama: "Satu", Data: map[string]string{"MPAR_DAY_WORK": "25.50"}, PremiFail: &one}},
		next: "9",
	}
	h := (&RunHandler{}).WithAttendance(f)
	ctx := glCtx(t, permReportView)
	l, err := h.ListAttSnapshots(ctx, &payrollv1.ListAttSnapshotsRequest{CompanyId: 1, Division: "SOLO", Yymm: 202701, Limit: 5, Cursor: "20"})
	if err != nil || len(l.GetData()) != 1 || l.GetNextCursor() != "9" {
		t.Fatalf("list: %v %v", l, err)
	}
	if f.sf.CompanyID != 1 || f.sf.Division != "SOLO" || f.sf.YYMM != 202701 || f.sf.Limit != 5 || f.sf.Cursor != "20" {
		t.Fatalf("filter %+v", f.sf)
	}
	if x := l.GetData()[0]; x.GetId() != 7 || x.GetSource() != "SYNC" || x.GetRowCounts()["REKAP"] != 3 || !x.GetLocked() || len(x.GetRunIds()) != 2 || x.GetCreatedAt() == "" {
		t.Fatalf("snapshot fields %v", x)
	}
	g, err := h.GetAttSnapshot(ctx, &payrollv1.GetAttSnapshotRequest{Id: 7})
	if err != nil || g.GetData().GetChecksum() != "c" {
		t.Fatalf("get: %v %v", g, err)
	}
	r, err := h.ListAttSnapshotRows(ctx, &payrollv1.ListAttSnapshotRowsRequest{Id: 7, Kind: "REKAP", Nik: "N1"})
	if err != nil || len(r.GetData()) != 1 || f.rf.ID != 7 || f.rf.Kind != "REKAP" || f.rf.NIK != "N1" {
		t.Fatalf("rows: %v %v", r, err)
	}
	if x := r.GetData()[0]; x.GetNik() != "N1" || x.GetNama() != "Satu" || x.GetData()["MPAR_DAY_WORK"] != "25.50" || x.PremiFail == nil || x.GetPremiFail() != 1 || x.BerasFail != nil {
		t.Fatalf("row %v", x)
	}
	f.err = apperr.New(apperr.CodeNotFound, "snapshot absensi tidak ditemukan", nil)
	if _, err = h.GetAttSnapshot(ctx, &payrollv1.GetAttSnapshotRequest{Id: 9}); (func() apperr.Code { c, _ := CodeFromError(err); return c })() != apperr.CodeNotFound {
		t.Fatalf("not found: %v", err)
	}
}

package grpc

import (
	"context"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

type fakeGLLayout struct {
	calls int
	jt    string
	in    report.GLLayout
	out   report.GLLayout
	err   error
}

func (f *fakeGLLayout) GetGLExportLayout(_ context.Context, jt string) (report.GLLayout, error) {
	f.calls++
	f.jt = jt
	return f.out, f.err
}

func (f *fakeGLLayout) UpdateGLExportLayout(_ context.Context, jt string, cols report.GLLayout, _ string) (report.GLLayout, error) {
	f.calls++
	f.jt, f.in = jt, cols
	return f.out, f.err
}

func layoutCols(mut func([]*payrollv1.GLExportLayoutColumn)) []*payrollv1.GLExportLayoutColumn {
	var cols []*payrollv1.GLExportLayoutColumn
	for _, c := range report.DefaultGLLayout() {
		cols = append(cols, &payrollv1.GLExportLayoutColumn{FieldKey: c.Key, Header: c.Header})
	}
	if mut != nil {
		mut(cols)
	}
	return cols
}

func TestGLExportLayout_Mapped(t *testing.T) {
	const svc = "/payroll.v1.PayrollService/"
	if p := rpcPermissions[svc+"GetGLExportLayout"]; p != permReportView {
		t.Fatalf("GetGLExportLayout mapped to %q", p)
	}
	if p := rpcPermissions[svc+"UpdateGLExportLayout"]; p != permGLSetup {
		t.Fatalf("UpdateGLExportLayout mapped to %q", p)
	}
}

// Permission first, then validation; nothing reaches the service for a refused request; an unwired handler fails closed.
func TestGLExportLayout_Rejects(t *testing.T) {
	f := &fakeGLLayout{}
	h := (&RunHandler{}).WithGLLayout(f)
	reader := glCtx(t, permReportView)
	writer := glCtx(t, permGLSetup)
	dupKey := layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[12].FieldKey = "no" })
	longHdr := layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].Header = strings.Repeat("x", 61) })
	blankHdr := layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].Header = "  " })
	nulHdr := layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].Header = "a\x00b" })
	ctlHdr := layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].Header = "a\tb" })
	unknown := layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].FieldKey = "zzz" })
	for name, c := range map[string]struct {
		call func() error
		want apperr.Code
	}{
		"get no perm": {func() error {
			_, e := h.GetGLExportLayout(writer, &payrollv1.GetGLExportLayoutRequest{JournalType: "GAJI"})
			return e
		}, apperr.CodePermissionDenied},
		"update no perm": {func() error {
			_, e := h.UpdateGLExportLayout(reader, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: layoutCols(nil)})
			return e
		}, apperr.CodePermissionDenied},
		"duplicate key": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: dupKey})
			return e
		}, apperr.CodeValidation},
		"missing column": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: layoutCols(nil)[:12]})
			return e
		}, apperr.CodeValidation},
		"header too long": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: longHdr})
			return e
		}, apperr.CodeValidation},
		"header blank": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: blankHdr})
			return e
		}, apperr.CodeValidation},
		"header NUL": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: nulHdr})
			return e
		}, apperr.CodeValidation},
		"header control": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: ctlHdr})
			return e
		}, apperr.CodeValidation},
		"header =formula": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].Header = "=HYPERLINK(1)" })})
			return e
		}, apperr.CodeValidation},
		"header +": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].Header = " +1" })})
			return e
		}, apperr.CodeValidation},
		"header -": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].Header = "-1" })})
			return e
		}, apperr.CodeValidation},
		"header @": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: layoutCols(func(c []*payrollv1.GLExportLayoutColumn) { c[0].Header = "@SUM" })})
			return e
		}, apperr.CodeValidation},
		"unknown key": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: unknown})
			return e
		}, apperr.CodeValidation},
		"journal type THR": {func() error {
			_, e := h.UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "THR", Columns: layoutCols(nil)})
			return e
		}, apperr.CodeValidation},
	} {
		if err := c.call(); glCode(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	if f.calls != 0 {
		t.Fatalf("a refused request reached the service (%d calls)", f.calls)
	}
	if _, err := (&RunHandler{}).GetGLExportLayout(reader, &payrollv1.GetGLExportLayoutRequest{JournalType: "GAJI"}); glCode(err) != apperr.CodeInternal {
		t.Errorf("unwired get: %v", err)
	}
	if _, err := (&RunHandler{}).UpdateGLExportLayout(writer, &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: layoutCols(nil)}); glCode(err) != apperr.CodeInternal {
		t.Errorf("unwired update: %v", err)
	}
}

// A valid call reaches the service with the columns in list order (position of the request is ignored).
func TestGLExportLayout_Calls(t *testing.T) {
	f := &fakeGLLayout{out: report.DefaultGLLayout()}
	h := (&RunHandler{}).WithGLLayout(f)
	cols := layoutCols(func(c []*payrollv1.GLExportLayoutColumn) {
		c[0], c[12] = c[12], c[0]
		c[0].Position, c[12].Position = 99, -1
	})
	resp, err := h.UpdateGLExportLayout(glCtx(t, permGLSetup), &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI", Columns: cols})
	if err != nil || f.jt != "GAJI" || len(f.in) != 13 || f.in[0].Key != "lc" || f.in[12].Key != "no" || len(resp.GetData()) != 13 {
		t.Fatalf("update: %v %+v %+v", err, f.in, resp)
	}
	g, err := h.GetGLExportLayout(glCtx(t, permReportView), &payrollv1.GetGLExportLayoutRequest{JournalType: "GAJI"})
	if err != nil || len(g.GetData()) != 13 || g.GetData()[0].GetPosition() != 1 || g.GetData()[12].GetPosition() != 13 || g.GetData()[0].GetFieldKey() != "no" {
		t.Fatalf("get: %v %+v", err, g)
	}
}

// Multibyte headers count characters, not bytes: 60 runes pass, 61 are refused; the 13 default headers pass the
// formula/control rules (nothing legitimate is refused).
func TestGLLayout_ValidateEdit(t *testing.T) {
	if err := report.DefaultGLLayout().ValidateEdit("GAJI"); err != nil {
		t.Fatalf("default layout: %v", err)
	}
	l := report.DefaultGLLayout()
	l[0].Header = strings.Repeat("é", 60) // 120 bytes
	if err := l.ValidateEdit("GAJI"); err != nil {
		t.Fatalf("60 runes: %v", err)
	}
	l[0].Header = strings.Repeat("é", 61)
	if err := l.ValidateEdit("GAJI"); err == nil || !strings.Contains(err.Error(), "1..60") {
		t.Fatalf("61 runes: %v", err)
	}
}

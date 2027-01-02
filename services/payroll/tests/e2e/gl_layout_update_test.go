package e2e

import (
	"context"
	"strings"
	"sync"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T209 (D-116 (5)): Get/UpdateGLExportLayout against PG18 as payroll_app. The table stays without IUD for payroll_app;
// the only write path is the SECURITY DEFINER function payroll.fn_update_gl_export_layout (EXECUTE for payroll_app only).
// The export through the new order is checked in glLayoutE2E (TestReport_GLAPI owns the seeded GL period).
const glLayoutSeedSQL = `SELECT string_agg(pgl_field_key || '=' || pgl_header, '|' ORDER BY pgl_position) FROM payroll.pyr_gl_export_layout WHERE pgl_journal_type = 'GAJI'`

func restoreGLLayoutSeed(t *testing.T) {
	t.Helper()
	for _, q := range []string{`DELETE FROM payroll.pyr_gl_export_layout WHERE pgl_journal_type = 'GAJI'`,
		`INSERT INTO payroll.pyr_gl_export_layout (pgl_journal_type, pgl_position, pgl_field_key, pgl_header) VALUES
		  ('GAJI',1,'no','No.'),('GAJI',2,'yymm','Processing Month'),('GAJI',3,'dept','Dept'),('GAJI',4,'status','Status'),
		  ('GAJI',5,'level','Level Status'),('GAJI',6,'cost','MGT MB Contract'),('GAJI',7,'main','Main Account'),
		  ('GAJI',8,'sub','Sub Account'),('GAJI',9,'drcr','Dr / Cr'),('GAJI',10,'desc','Description'),
		  ('GAJI',11,'fc','FC Amount'),('GAJI',12,'rate','Exchange Rate'),('GAJI',13,'lc','LC Amount')`} {
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("restore layout: %v", err)
		}
	}
}

func layoutReq(order []string, hdr func(i int, key string) string) *payrollv1.UpdateGLExportLayoutRequest {
	r := &payrollv1.UpdateGLExportLayoutRequest{JournalType: "GAJI"}
	for _, k := range order {
		h := k
		if hdr != nil {
			h = hdr(len(r.Columns), k)
		}
		r.Columns = append(r.Columns, &payrollv1.GLExportLayoutColumn{FieldKey: k, Header: h})
	}
	return r
}

func TestGLExportLayoutUpdate(t *testing.T) {
	restoreGLLayoutSeed(t)
	t.Cleanup(func() {
		restoreGLLayoutSeed(t)
		if _, err := ownDB.Exec(`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_export_layout'`); err != nil {
			t.Errorf("cleanup audit: %v", err)
		}
	})
	svc := report.NewService(appDB, auditinfra.NewWriter())
	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithGLLayout(svc)
	const permRead, permSetup = "payroll.report.data.view", "payroll.gl.setup.update"
	reader := ctxFor(t, userRW, permRead)
	writer := ctxFor(t, userRW, permSetup)
	both := ctxFor(t, userBoth, permRead, permSetup)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	audits := func() string {
		return scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_export_layout' AND pal_action = 'UPDATE'`)
	}
	seed := scalar(t, glLayoutSeedSQL)

	// Read: 13 columns in position order (seed = SALARY001).
	g, err := h.GetGLExportLayout(reader, &payrollv1.GetGLExportLayoutRequest{JournalType: "GAJI"})
	if err != nil || len(g.GetData()) != 13 || g.GetData()[0].GetFieldKey() != "no" || g.GetData()[0].GetPosition() != 1 ||
		g.GetData()[12].GetFieldKey() != "lc" || g.GetData()[12].GetHeader() != "LC Amount" {
		t.Fatalf("get: %v %+v", err, g)
	}
	if _, err = h.GetGLExportLayout(writer, &payrollv1.GetGLExportLayoutRequest{JournalType: "GAJI"}); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("get without report.data.view: %v", err)
	}

	newOrder := []string{"lc", "no", "yymm", "dept", "status", "level", "cost", "main", "sub", "drcr", "desc", "fc", "rate"}
	ok := layoutReq(newOrder, func(_ int, k string) string { return "H-" + k })

	// Without payroll.gl.setup.update: PERMISSION_DENIED, nothing changes.
	if _, err = h.UpdateGLExportLayout(reader, ok); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("update without permission: %v", err)
	}
	// Duplicate / missing / unknown key, bad header: INVALID_ARGUMENT (handler layer), nothing changes, no audit.
	dup := layoutReq([]string{"no", "no", "yymm", "dept", "status", "level", "cost", "main", "sub", "drcr", "desc", "fc", "rate"}, nil)
	missing := layoutReq(newOrder[:12], nil)
	unknown := layoutReq([]string{"lc", "no", "yymm", "dept", "status", "level", "cost", "main", "sub", "drcr", "desc", "fc", "zzz"}, nil)
	longHdr := layoutReq(newOrder, func(i int, k string) string {
		if i == 0 {
			return strings.Repeat("x", 61)
		}
		return k
	})
	blank := layoutReq(newOrder, func(i int, k string) string {
		if i == 0 {
			return "   "
		}
		return k
	})
	for name, r := range map[string]*payrollv1.UpdateGLExportLayoutRequest{"duplicate": dup, "missing": missing, "unknown": unknown, "long header": longHdr, "blank header": blank} {
		if _, err = h.UpdateGLExportLayout(writer, r); code(err) != apperr.CodeValidation {
			t.Errorf("%s: %v, want VALIDATION", name, err)
		}
	}
	if got := scalar(t, glLayoutSeedSQL); got != seed || audits() != "0" {
		t.Fatalf("a refused edit changed the layout or wrote an audit row: %s audits=%s", got, audits())
	}

	// The same layout again is a no-op: nothing written, no audit row.
	same := layoutReq([]string{"no", "yymm", "dept", "status", "level", "cost", "main", "sub", "drcr", "desc", "fc", "rate", "lc"}, func(i int, _ string) string {
		return strings.Split(seed, "|")[i][strings.Index(strings.Split(seed, "|")[i], "=")+1:]
	})
	if _, err = h.UpdateGLExportLayout(writer, same); err != nil || audits() != "0" || scalar(t, glLayoutSeedSQL) != seed {
		t.Fatalf("identical layout: %v audits=%s", err, audits())
	}

	// A valid edit: new order + headers (headers trimmed), one audit row with before/after, read back through the RPC.
	resp, err := h.UpdateGLExportLayout(both, layoutReq(newOrder, func(_ int, k string) string { return "  H-" + k + " " }))
	if err != nil || len(resp.GetData()) != 13 || resp.GetData()[0].GetFieldKey() != "lc" || resp.GetData()[0].GetHeader() != "H-lc" || resp.GetData()[12].GetFieldKey() != "rate" {
		t.Fatalf("update: %v %+v", err, resp)
	}
	if got := scalar(t, glLayoutSeedSQL); !strings.HasPrefix(got, "lc=H-lc|no=H-no|yymm=H-yymm|") || !strings.HasSuffix(got, "|fc=H-fc|rate=H-rate") {
		t.Fatalf("stored layout = %s", got)
	}
	if audits() != "1" {
		t.Fatalf("audit rows = %s, want 1", audits())
	}
	if got := scalar(t, `SELECT (pal_before->0->>'layout_key') || '/' || (pal_before->0->>'layout_header') || '>' || (pal_after->0->>'layout_key') || '/' || (pal_after->0->>'layout_header')
	  || '/' || jsonb_array_length(pal_before) || '/' || jsonb_array_length(pal_after) FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_export_layout'`); got != "no/No.>lc/H-lc/13/13" {
		t.Fatalf("audit before/after = %s", got)
	}
	g, err = h.GetGLExportLayout(reader, &payrollv1.GetGLExportLayoutRequest{JournalType: "GAJI"})
	if err != nil || g.GetData()[0].GetFieldKey() != "lc" || g.GetData()[12].GetPosition() != 13 {
		t.Fatalf("get after update: %v %+v", err, g)
	}

	// Two saves in a row: the audit row of the second one carries the first save as "before". Then two concurrent saves
	// (the advisory lock serialises them): two more audit rows, the chain before/after has no gap, the table stays valid.
	second := layoutReq([]string{"no", "yymm", "dept", "status", "level", "cost", "main", "sub", "drcr", "desc", "fc", "rate", "lc"},
		func(_ int, k string) string { return strings.Repeat("é", 60) }) // multibyte, exactly 60 characters
	if _, err = h.UpdateGLExportLayout(both, second); err != nil {
		t.Fatalf("second save (60 multibyte chars): %v", err)
	}
	if got := scalar(t, `SELECT (pal_before->0->>'layout_key') || '>' || (pal_after->0->>'layout_key') FROM payroll.pyr_audit_log
	  WHERE pal_entity = 'pyr_gl_export_layout' ORDER BY pal_id DESC LIMIT 1`); got != "lc>no" {
		t.Fatalf("second audit before>after = %s, want lc>no (the first save is the before)", got)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, ord := range [][]string{newOrder, {"yymm", "no", "dept", "status", "level", "cost", "main", "sub", "drcr", "desc", "fc", "rate", "lc"}} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = h.UpdateGLExportLayout(both, layoutReq(ord, func(_ int, k string) string { return "C-" + k }))
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent saves: %v / %v", errs[0], errs[1])
	}
	// Chain: every audit row's "before" is the "after" of the previous row (ordered by id), so no save was lost or audited
	// against a stale before.
	if got := scalar(t, `SELECT count(*)::text FROM (SELECT pal_before, lag(pal_after) OVER (ORDER BY pal_id) AS prev FROM payroll.pyr_audit_log
	  WHERE pal_entity = 'pyr_gl_export_layout') x WHERE prev IS NOT NULL AND pal_before IS DISTINCT FROM prev`); got != "0" {
		t.Fatalf("audit chain broken in %s rows", got)
	}
	if got := scalar(t, `SELECT count(*)::text FROM payroll.pyr_audit_log WHERE pal_entity = 'pyr_gl_export_layout'`); got != "4" {
		t.Fatalf("audit rows = %s, want 4", got)
	}
	if got := scalar(t, `SELECT count(DISTINCT pgl_field_key)::text || '/' || count(*) FROM payroll.pyr_gl_export_layout WHERE pgl_journal_type = 'GAJI'`); got != "13/13" {
		t.Fatalf("layout after concurrent saves = %s", got)
	}
	// A control character or a leading formula sign in a header is refused (INVALID_ARGUMENT) and writes nothing.
	for _, bad := range []string{"a\x00b", "=1+1", "@x"} {
		if _, err = h.UpdateGLExportLayout(both, layoutReq(newOrder, func(i int, k string) string {
			if i == 0 {
				return bad
			}
			return k
		})); code(err) != apperr.CodeValidation {
			t.Errorf("header %q: %v, want VALIDATION", bad, err)
		}
	}

	// Table privileges: payroll_app still has no IUD; EXECUTE of the function is for payroll_app only.
	for _, q := range []string{`UPDATE payroll.pyr_gl_export_layout SET pgl_header = 'x'`, `DELETE FROM payroll.pyr_gl_export_layout`,
		`INSERT INTO payroll.pyr_gl_export_layout VALUES ('GAJI', 14, 'no', 'x')`} {
		if _, err = appDB.ExecContext(context.Background(), q); err == nil {
			t.Errorf("payroll_app ran %q", q)
		}
	}
	if got := scalar(t, `SELECT (has_function_privilege('payroll_app','payroll.fn_update_gl_export_layout(text,text[],text[])','EXECUTE')
	  AND NOT has_function_privilege('payroll_etl','payroll.fn_update_gl_export_layout(text,text[],text[])','EXECUTE')
	  AND NOT has_function_privilege('payroll_ro','payroll.fn_update_gl_export_layout(text,text[],text[])','EXECUTE')
	  AND (SELECT prosecdef AND proconfig @> ARRAY['search_path=payroll, pg_catalog'] FROM pg_proc WHERE proname = 'fn_update_gl_export_layout'))::text`); got != "true" {
		t.Fatalf("fn_update_gl_export_layout privileges / secdef = %s", got)
	}
	// Second layer: the function itself rejects a bad layout (22023) and leaves the table untouched.
	before := scalar(t, glLayoutSeedSQL)
	for name, q := range map[string]string{
		"duplicate key": `SELECT payroll.fn_update_gl_export_layout('GAJI', ARRAY['no','no','yymm','dept','status','level','cost','main','sub','drcr','desc','fc','rate'], array_fill('h'::text, ARRAY[13]))`,
		"12 keys":       `SELECT payroll.fn_update_gl_export_layout('GAJI', ARRAY['no','yymm','dept','status','level','cost','main','sub','drcr','desc','fc','rate'], array_fill('h'::text, ARRAY[12]))`,
		"blank header":  `SELECT payroll.fn_update_gl_export_layout('GAJI', ARRAY['no','yymm','dept','status','level','cost','main','sub','drcr','desc','fc','rate','lc'], array_fill(' '::text, ARRAY[13]))`,
		"61 chars":      `SELECT payroll.fn_update_gl_export_layout('GAJI', ARRAY['no','yymm','dept','status','level','cost','main','sub','drcr','desc','fc','rate','lc'], array_fill(repeat('x', 61), ARRAY[13]))`,
		"unknown type":  `SELECT payroll.fn_update_gl_export_layout('ZZZ', ARRAY['no','yymm','dept','status','level','cost','main','sub','drcr','desc','fc','rate','lc'], array_fill('h'::text, ARRAY[13]))`,
	} {
		if _, err = appDB.ExecContext(context.Background(), q); err == nil || !strings.Contains(err.Error(), "22023") {
			t.Errorf("%s: %v, want SQLSTATE 22023", name, err)
		}
	}
	if scalar(t, glLayoutSeedSQL) != before {
		t.Fatal("a rejected call of the function changed the layout")
	}
}

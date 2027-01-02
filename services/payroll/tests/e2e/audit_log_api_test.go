package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/auditlog"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T155 (D-104 (2)(3)): ListAuditLogs against PG18 as payroll_app (RLS). Rows are seeded by the owner with an explicit pal_at.
const (
	permAuditView = "payroll.audit.log.view"
	auditEntity   = "ZAUD155"
)

func TestAuditLogAPI(t *testing.T) {
	var otherCo int
	if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_company (pco_code, pco_name) VALUES ('OT155','Other 155') RETURNING pco_company_id`).Scan(&otherCo); err != nil {
		t.Fatal(err)
	}
	if _, err := ownDB.Exec(`INSERT INTO payroll.pyr_division_ref VALUES ($1,'SOLO','Solo')`, otherCo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM payroll.pyr_audit_log WHERE pal_entity = '` + auditEntity + `'`,
			`DELETE FROM payroll.pyr_division_ref WHERE pdr_company_id=` + itoa(otherCo),
			`DELETE FROM payroll.pyr_company WHERE pco_company_id=` + itoa(otherCo),
		} {
			if _, err := ownDB.Exec(q); err != nil {
				t.Logf("cleanup: %v\n%s", err, q)
			}
		}
	})
	now := time.Now().UTC()
	ins := func(company int, div, actor, action, key string, ago time.Duration, before, after string) int64 {
		var id int64
		if err := ownDB.QueryRow(`INSERT INTO payroll.pyr_audit_log (pal_at, pal_actor, pal_action, pal_entity, pal_entity_key, pal_company_id, pal_division, pal_before, pal_after, pal_ip)
		  VALUES ($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8,'')::jsonb,NULLIF($9,'')::jsonb,'10.1.2.3') RETURNING pal_id`,
			now.Add(-ago), actor, action, auditEntity, key, company, div, before, after).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	a1 := ins(1, "SOLO", "alice", "CREATE", "k1", 1*time.Hour, "", `{"nama":"***"}`)
	a2 := ins(1, "SOLO", "bob", "UPDATE", "k1", 2*time.Hour, `{"level":"A"}`, `{"level":"B"}`)
	a3 := ins(1, "JAKARTA", "alice", "UPDATE", "k2", 3*time.Hour, "", "")
	a4 := ins(1, "", "alice", "CREATE", "k3", 4*time.Hour, "", "") // global row (division NULL)
	a5 := ins(1, "SOLO", "alice", "CREATE", "old", 30*24*time.Hour, "", "")
	_ = ins(otherCo, "SOLO", "alice", "CREATE", "other", 1*time.Hour, "", "")

	h := grpcdelivery.NewRunHandler(nil, nil, postgres.NewRunQuery(appDB)).WithAuditLog(auditlog.NewService(appDB))
	rw, both, jk := ctxFor(t, userRW, permAuditView), ctxFor(t, userBoth, permAuditView), ctxFor(t, userJkt, permAuditView)
	code := func(err error) apperr.Code { c, _ := grpcdelivery.CodeFromError(err); return c }
	ids := func(v ...int64) string {
		var s []string
		for _, x := range v {
			s = append(s, fmt.Sprint(x))
		}
		return strings.Join(s, ",")
	}
	idsOf := func(r *payrollv1.ListAuditLogsResponse) string {
		var v []int64
		for _, x := range r.GetData() {
			v = append(v, x.GetId())
		}
		return ids(v...)
	}
	total := func() (n int) {
		if err := ownDB.QueryRow(`SELECT count(*) FROM payroll.pyr_audit_log`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	req := func(mod func(*payrollv1.ListAuditLogsRequest)) *payrollv1.ListAuditLogsRequest {
		r := &payrollv1.ListAuditLogsRequest{CompanyId: 1, Entity: auditEntity}
		if mod != nil {
			mod(r)
		}
		return r
	}
	before := total()

	// Default window = 7 days: a5 (30 days old) is out; newest id first. SOLO-only caller never sees JAKARTA, sees the global row.
	l, err := h.ListAuditLogs(rw, req(nil))
	if err != nil || idsOf(l) != ids(a4, a2, a1) {
		t.Fatalf("userRW default = %s %v", idsOf(l), err)
	}
	l, err = h.ListAuditLogs(jk, req(nil))
	if err != nil || idsOf(l) != ids(a4, a3) {
		t.Fatalf("userJkt (RLS) = %s %v", idsOf(l), err)
	}
	l, err = h.ListAuditLogs(both, req(nil))
	if err != nil || idsOf(l) != ids(a4, a3, a2, a1) {
		t.Fatalf("userBoth = %s %v", idsOf(l), err)
	}
	// Fields: before/after as stored, ip, division, RFC 3339 time.
	l, err = h.ListAuditLogs(rw, req(func(r *payrollv1.ListAuditLogsRequest) { r.Action, r.Actor = "UPDATE", "bob" }))
	if err != nil || len(l.GetData()) != 1 {
		t.Fatalf("action+actor: %v %v", l, err)
	}
	if x := l.GetData()[0]; x.GetId() != a2 || x.GetEntityKey() != "k1" || x.GetDivision() != "SOLO" || x.GetIp() != "10.1.2.3" ||
		!strings.Contains(x.GetBeforeJson(), `"A"`) || !strings.Contains(x.GetAfterJson(), `"B"`) || x.GetAt() == "" || x.GetEntity() != auditEntity {
		t.Fatalf("fields %v", x)
	}
	// Filters: entity_key, action, actor, division.
	for name, c := range map[string]struct {
		mod  func(*payrollv1.ListAuditLogsRequest)
		want string
	}{
		"entity_key": {func(r *payrollv1.ListAuditLogsRequest) { r.EntityKey = "k1" }, ids(a2, a1)},
		"action":     {func(r *payrollv1.ListAuditLogsRequest) { r.Action = "CREATE" }, ids(a4, a1)},
		"actor":      {func(r *payrollv1.ListAuditLogsRequest) { r.Actor = "alice" }, ids(a4, a1)},
		"division":   {func(r *payrollv1.ListAuditLogsRequest) { r.Division = "SOLO" }, ids(a2, a1)},
		"other ent":  {func(r *payrollv1.ListAuditLogsRequest) { r.Entity = "NOPE" }, ""},
	} {
		if l, err = h.ListAuditLogs(rw, req(c.mod)); err != nil || idsOf(l) != c.want {
			t.Fatalf("filter %s = %s %v", name, idsOf(l), err)
		}
	}
	// Date range: explicit window reaching back to a5; a window that excludes a1/a2 (newer than 90 min ago is only a1).
	l, err = h.ListAuditLogs(rw, req(func(r *payrollv1.ListAuditLogsRequest) {
		r.From = now.Add(-31 * 24 * time.Hour).Format(time.RFC3339)
		r.To = now.Add(-29 * 24 * time.Hour).Format(time.RFC3339)
	}))
	if err != nil || idsOf(l) != ids(a5) {
		t.Fatalf("range old = %s %v", idsOf(l), err)
	}
	l, err = h.ListAuditLogs(rw, req(func(r *payrollv1.ListAuditLogsRequest) {
		r.From = now.Add(-90 * time.Minute).Format(time.RFC3339)
	}))
	if err != nil || idsOf(l) != ids(a1) {
		t.Fatalf("range recent = %s %v", idsOf(l), err)
	}
	// Cursor: limit 2 over the SOLO+global rows, then the rest; the last page has no cursor.
	l, err = h.ListAuditLogs(rw, req(func(r *payrollv1.ListAuditLogsRequest) { r.Limit = 2 }))
	if err != nil || idsOf(l) != ids(a4, a2) || l.GetNextCursor() != fmt.Sprint(a2) {
		t.Fatalf("page 1 = %s next=%q %v", idsOf(l), l.GetNextCursor(), err)
	}
	l, err = h.ListAuditLogs(rw, req(func(r *payrollv1.ListAuditLogsRequest) { r.Limit = 2; r.Cursor = fmt.Sprint(a2) }))
	if err != nil || idsOf(l) != ids(a1) || l.GetNextCursor() != "" {
		t.Fatalf("page 2 = %s next=%q %v", idsOf(l), l.GetNextCursor(), err)
	}
	// Scope: other company and a division outside the caller's scope are refused; the other company's rows are never listed.
	if _, err = h.ListAuditLogs(rw, &payrollv1.ListAuditLogsRequest{CompanyId: int32(otherCo), Entity: auditEntity}); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("other company: %v", err)
	}
	if _, err = h.ListAuditLogs(jk, req(func(r *payrollv1.ListAuditLogsRequest) { r.Division = "SOLO" })); code(err) != apperr.CodeDivisionForbidden {
		t.Fatalf("jkt asks SOLO: %v", err)
	}
	// Validation: reversed range, range over 93 days, bad cursor, bad time.
	for name, mod := range map[string]func(*payrollv1.ListAuditLogsRequest){
		"reversed": func(r *payrollv1.ListAuditLogsRequest) {
			r.From, r.To = now.Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339)
		},
		"over 93 days": func(r *payrollv1.ListAuditLogsRequest) { r.From = now.Add(-94 * 24 * time.Hour).Format(time.RFC3339) },
		"bad cursor":   func(r *payrollv1.ListAuditLogsRequest) { r.Cursor = "zz" },
		"bad from":     func(r *payrollv1.ListAuditLogsRequest) { r.From = "kemarin" },
	} {
		if _, err = h.ListAuditLogs(rw, req(mod)); code(err) != apperr.CodeValidation {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// Permission: payroll.report.data.view alone does not read the log.
	if _, err = h.ListAuditLogs(ctxFor(t, userRW, "payroll.report.data.view"), req(nil)); code(err) != apperr.CodePermissionDenied {
		t.Fatalf("no audit.log.view: %v", err)
	}
	// Reading never writes an audit row.
	if n := total(); n != before {
		t.Fatalf("audit rows %d -> %d", before, n)
	}
}

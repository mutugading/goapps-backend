package grpc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
)

// D-79 (4), T033q: SUPER_ADMIN is subject to permissions like any other role. These cover the in-handler checks
// that used to accept the role (commit run, PII reveal) and the idempotency rights hash.

func adminCtx(perms ...string) context.Context {
	ctx := context.WithValue(context.Background(), AuthRolesKey, []string{"SUPER_ADMIN"})
	return context.WithValue(ctx, AuthPermissionsKey, perms)
}

func TestValidateCreateRun_CommitNeedsPermissionForAdmin(t *testing.T) {
	req := &payrollv1.CreateRunRequest{Yymm: 202611, Mode: payrollv1.RunMode_RUN_MODE_COMMIT, ProcessDate: "2026-11-25"}
	_, err := validateCreateRun(adminCtx(permRunDry), req)
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Code != apperr.CodePermissionDenied {
		t.Fatalf("admin without %s: err = %v, want PermissionDenied", permRunCommit, err)
	}
	if _, err := validateCreateRun(adminCtx(permRunDry, permRunCommit), req); err != nil {
		t.Fatalf("admin with %s: %v", permRunCommit, err)
	}
}

func TestCaller_RevealPIINeedsPermissionForAdmin(t *testing.T) {
	if caller(adminCtx(permEmployeeView)).RevealPII {
		t.Fatal("SUPER_ADMIN without employee.update must not see PII")
	}
	if !caller(adminCtx(permEmployeeUpdate)).RevealPII {
		t.Fatal("holder of employee.update must see PII")
	}
}

func TestCallerRightsHash_IgnoresRoles(t *testing.T) {
	plain := context.WithValue(context.Background(), AuthPermissionsKey, []string{permEmployeeView})
	if callerRightsHash(adminCtx(permEmployeeView)) != callerRightsHash(plain) {
		t.Fatal("rights hash must depend on scopes and permissions only, not on the SUPER_ADMIN role")
	}
	if callerRightsHash(adminCtx(permEmployeeView)) == callerRightsHash(adminCtx(permEmployeeView, permEmployeeUpdate)) {
		t.Fatal("a permission change must change the rights hash")
	}
}

// TestIAMSeedCoversPermissions: every permission the payroll service checks must be seeded by the IAM payroll
// migrations (seed_payroll_menu_and_permissions grants SUPER_ADMIN all payroll.* except salary.amount.view; the other three seed_payroll_* grant what they
// insert, as does seed_payroll_employee_sync_permission (T188)), otherwise admins are locked out now that the role bypass is gone (D-79 (4)).
func TestIAMSeedCoversPermissions(t *testing.T) {
	files, err := filepath.Glob("../../../../iam/migrations/postgres/*_seed_payroll_*.up.sql")
	if err != nil || len(files) < 5 {
		t.Fatalf("IAM payroll seeds not found: %v %v", files, err)
	}
	var seed strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // fixed in-repo path
		if err != nil {
			t.Fatal(err)
		}
		seed.Write(b)
	}
	want := map[string]bool{permRunCommit: true, permEmployeeUpdate: true, permSalaryAmount: true}
	for _, p := range rpcPermissions {
		want[p] = true
	}
	for p := range want {
		if !strings.Contains(seed.String(), "'"+p+"'") {
			t.Errorf("%s is checked by payroll but not seeded in IAM seed_payroll_* migrations", p)
		}
	}
}

// TestIAMPayrollAdminRoleSeed (T214, D-119): the PAYROLL_ADMIN role carries exactly the D-119 (2) permission list, every
// code is seeded by the IAM payroll migrations, and no approve/close/reopen/commit right (4-eyes) leaks into it.
func TestIAMPayrollAdminRoleSeed(t *testing.T) {
	b, err := os.ReadFile("../../../../iam/migrations/postgres/20261218080000_seed_payroll_admin_role.up.sql") //nolint:gosec // fixed in-repo path
	if err != nil {
		t.Fatal(err)
	}
	up := string(b)
	if !strings.Contains(up, "'PAYROLL_ADMIN'") || !strings.Contains(up, "FALSE, TRUE, 'seed'") {
		t.Fatal("seed must insert PAYROLL_ADMIN with is_system=false")
	}
	if strings.Count(up, "ON CONFLICT") < 2 {
		t.Fatal("seed must be idempotent (ON CONFLICT on role and role_permissions)")
	}
	_, list, ok := strings.Cut(up, "p.permission_code IN (")
	if !ok {
		t.Fatal("permission_code IN (...) list not found")
	}
	list, _, _ = strings.Cut(list, ")")
	var got []string
	for _, tok := range strings.Split(list, ",") {
		if c := strings.Trim(strings.TrimSpace(tok), "'"); c != "" {
			got = append(got, c)
		}
	}
	want := []string{
		"module.root.view", "master.employee.view", "master.component.view", "master.template.view",
		"master.company.view", "master.currency.view", "master.company.update", "report.data.view",
		"salary.amount.view", "run.dryrun.execute", "slip.file.export", "gl.setup.update",
		"gl.export.execute", "audit.log.view", "employee.sync.view",
	}
	wantSet := map[string]bool{}
	for _, w := range want {
		wantSet["payroll."+w] = true
	}
	if len(got) != len(want) {
		t.Fatalf("role has %d permissions, want %d: %v", len(got), len(want), got)
	}
	files, err := filepath.Glob("../../../../iam/migrations/postgres/*_seed_payroll_*.up.sql")
	if err != nil || len(files) < 5 {
		t.Fatalf("IAM payroll seeds not found: %v %v", files, err)
	}
	var seeded strings.Builder
	for _, f := range files {
		if strings.HasSuffix(f, "_seed_payroll_admin_role.up.sql") {
			continue
		}
		fb, err := os.ReadFile(f) //nolint:gosec // fixed in-repo path
		if err != nil {
			t.Fatal(err)
		}
		seeded.Write(fb)
	}
	for _, c := range got {
		if !wantSet[c] {
			t.Errorf("%s is not in the D-119 (2) list", c)
		}
		if !strings.Contains(seeded.String(), "'"+c+"'") {
			t.Errorf("%s is not seeded as a permission by the IAM payroll migrations", c)
		}
		if strings.HasSuffix(c, ".approve") || strings.HasSuffix(c, ".close") || strings.HasSuffix(c, ".reopen") || strings.HasSuffix(c, ".commit") {
			t.Errorf("%s must not be granted to PAYROLL_ADMIN (4-eyes)", c)
		}
	}
	for _, banned := range []string{"payroll.period.salary.approve", "payroll.period.salary.close", "payroll.period.salary.reopen", permRunCommit} {
		if strings.Contains(up, "'"+banned+"'") {
			t.Errorf("%s must not be in the PAYROLL_ADMIN seed", banned)
		}
	}
	down, err := os.ReadFile("../../../../iam/migrations/postgres/20261218080000_seed_payroll_admin_role.down.sql") //nolint:gosec // fixed in-repo path
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(down), "DELETE FROM role_permissions") || !strings.Contains(string(down), "DELETE FROM mst_role WHERE role_code = 'PAYROLL_ADMIN'") {
		t.Error("down must delete the role_permissions then the role")
	}
}

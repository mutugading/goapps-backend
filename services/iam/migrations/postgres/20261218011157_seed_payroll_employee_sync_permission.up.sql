-- IAM Service Database Migrations
-- 20261218011157: Permission to read the HRIS employee sync history (T188, D-112 (1)).
--
-- Read only (runs and report items of `sync hris-emp`, already masked). Granted explicitly: SUPER_ADMIN only by default (D-12).

INSERT INTO mst_permission (permission_code, permission_name, description, service_name, module_name, action_type, is_active, created_by)
VALUES
    ('payroll.employee.sync.view', 'View Payroll Employee Sync History', 'View runs and report items of the HRIS employee sync (read only)',
     'payroll', 'employee', 'view', true, 'seed')
ON CONFLICT (permission_code) DO NOTHING;

UPDATE mst_permission p
SET menu_id = m.menu_id, updated_by = 'seed', updated_at = NOW()
FROM mst_menu m
WHERE m.menu_code = 'HR_PAYROLL'
  AND p.permission_code = 'payroll.employee.sync.view'
  AND p.menu_id IS NULL;

INSERT INTO role_permissions (role_id, permission_id, assigned_by)
SELECT r.role_id, p.permission_id, 'seed'
FROM mst_role r
CROSS JOIN mst_permission p
WHERE r.role_code = 'SUPER_ADMIN'
  AND p.permission_code = 'payroll.employee.sync.view'
  AND r.is_active = true AND p.is_active = true
ON CONFLICT (role_id, permission_id) DO NOTHING;

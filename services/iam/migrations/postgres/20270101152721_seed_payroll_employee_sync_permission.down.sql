-- IAM Service Database Migrations
-- 20270101152721: Rollback payroll employee sync history permission

DELETE FROM role_permissions
WHERE permission_id IN (SELECT permission_id FROM mst_permission WHERE permission_code = 'payroll.employee.sync.view');

DELETE FROM mst_permission WHERE permission_code = 'payroll.employee.sync.view';

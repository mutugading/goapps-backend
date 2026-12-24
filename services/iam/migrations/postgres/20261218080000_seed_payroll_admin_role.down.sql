-- IAM Service Database Migrations
-- 20261218080000: Rollback role PAYROLL_ADMIN (T214, D-119).
-- Removes the role and its permission grants only (FKs cascade any user assignment).

DELETE FROM role_permissions
WHERE role_id IN (SELECT role_id FROM mst_role WHERE role_code = 'PAYROLL_ADMIN');

DELETE FROM mst_role WHERE role_code = 'PAYROLL_ADMIN';

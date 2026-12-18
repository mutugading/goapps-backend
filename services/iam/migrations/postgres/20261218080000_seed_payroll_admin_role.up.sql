-- IAM Service Database Migrations
-- 20261218080000: Role PAYROLL_ADMIN for payroll operations (T214, D-119).
--
-- Holds the payroll permissions HR needs for the F2 features (calendar, GL layout, reports, dry run).
-- Deliberately WITHOUT: period approve/close/reopen, run.salary.commit, every *.approve (4-eyes),
-- master.*.create, taxstatus.update, loan.*, thr.*, mail.config.*, formula/subsidy/rule.set.*, fx.rate.update.
-- Assigning the role to users is done by an IAM admin in the IAM UI, not here.

INSERT INTO mst_role (role_id, role_code, role_name, description, is_system, is_active, created_by)
VALUES
    (gen_random_uuid(), 'PAYROLL_ADMIN', 'Payroll Admin', 'Payroll operations: master data view, calendar, reports, dry run, slips, GL layout/export (no approve/close/commit)', FALSE, TRUE, 'seed')
ON CONFLICT (role_code) DO NOTHING;

INSERT INTO role_permissions (role_id, permission_id, assigned_by)
SELECT r.role_id, p.permission_id, 'seed'
FROM mst_role r
CROSS JOIN mst_permission p
WHERE r.role_code = 'PAYROLL_ADMIN' AND r.is_active = TRUE AND p.is_active = TRUE
  AND p.permission_code IN (
    'payroll.module.root.view',
    'payroll.master.employee.view',
    'payroll.master.component.view',
    'payroll.master.template.view',
    'payroll.master.company.view',
    'payroll.master.currency.view',
    'payroll.master.company.update',
    'payroll.report.data.view',
    'payroll.salary.amount.view',
    'payroll.run.dryrun.execute',
    'payroll.slip.file.export',
    'payroll.gl.setup.update',
    'payroll.gl.export.execute',
    'payroll.audit.log.view',
    'payroll.employee.sync.view'
  )
ON CONFLICT (role_id, permission_id) DO NOTHING;

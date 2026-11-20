-- IAM 000103 rollback: finance customer menu + permissions.
DELETE FROM role_permissions
WHERE permission_id IN (SELECT permission_id FROM mst_permission WHERE permission_code LIKE 'finance.master.customer.%');
DELETE FROM menu_permissions WHERE menu_id = '00000000-0000-0000-0003-000000000061';
DELETE FROM mst_menu WHERE menu_code = 'FINANCE_CUSTOMER';
DELETE FROM mst_permission WHERE permission_code LIKE 'finance.master.customer.%';

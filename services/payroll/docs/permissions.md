# Payroll — peta permission (spec 07 → IAM, D-05)

Format IAM: `payroll.<modul>.<entitas>.<aksi>` (4 segmen, huruf kecil, tanpa underscore).
Seed: `services/iam/migrations/postgres/20261217080000_seed_payroll_menu_and_permissions.up.sql`
(+ `20261217080001_seed_payroll_master_global_permissions.up.sql` untuk company/currency, D-18).
Aksi `commit` dan `close` ditambahkan ke whitelist `chk_permission_action` di migrasi yang sama.
Kolom role = pemberian default menurut spec 07 (belum di-seed ke role kecuali SUPER_ADMIN, lihat D-12).
O=Officer, S=Supervisor, F=Finance, A=Admin.
Role `PAYROLL_ADMIN` (D-119, seed `20261218080000_seed_payroll_admin_role.up.sql`, `is_system=false`) sudah di-seed; penanda **[PA]** di kolom Role =
kode itu dimiliki `PAYROLL_ADMIN`. Tanpa [PA] = tidak diberi (approve/close/reopen/commit, `*.create`, loan, thr, mail, formula/subsidy/rule, fx).
Penugasan role ke user lewat UI IAM, bukan seed.

| Spec 07 | Kode IAM | Role |
|---|---|---|
| (menu) | `payroll.module.root.view` | semua pengguna payroll [PA] |
| `master.read` | `payroll.master.employee.view` (+ `.component.view`, `.template.view`) | O S F A [PA] |
| `master.write` | `payroll.master.employee.create` / `.update` | O S A |
| `master.write` (company/divisi, D-18) | `payroll.master.company.view` / `.create` / `.update` | A [PA: view, update] |
| `master.write` (currency, D-18) | `payroll.master.currency.view` / `.create` / `.update` | A F [PA: view] |
| koreksi status pajak mundur (D-82 (5), T033n2) | `payroll.master.taxstatus.update` | A (eksplisit; `employee.update` tidak cukup) |
| `employee.gl_write` | `payroll.master.orionaccount.update` | (13§4, belum ada di tabel 07) |
| `rule.write` | `payroll.rule.set.update` | A |
| aktivasi rule set (4-eyes) | `payroll.rule.set.approve` | S |
| `addition.write` | `payroll.input.addition.create` / `.update` | O S |
| `attendance.sync` | `payroll.attendance.data.sync` | O S |
| `loan.write` | `payroll.loan.request.create` / `.update` | O S |
| `loan.approve` | `payroll.loan.request.approve` | S |
| `loan.approve_exception` | `payroll.loan.exception.approve` | S (HR Manager) |
| `loan.inbound` | `payroll.loan.inbound.execute` | service token HRIS |
| `loan.disburse` | `payroll.loan.disbursement.create` | F |
| `loan.product` | `payroll.loan.product.update` / `.approve` | S F A |
| `thr.write` | `payroll.thr.event.create` / `.update`, `payroll.thr.run.execute` | O S |
| `thr.approve` | `payroll.thr.run.approve` | S |
| `thr.close` | `payroll.thr.run.close` | S |
| `thr.scheme` | `payroll.thr.scheme.update` / `.approve` | S F A |
| `slip.send` | `payroll.slip.mail.send` | O S |
| `slip.download` | `payroll.slip.file.export` (+ `payroll.salary.amount.view`) | O S F [PA] |
| `mail.admin` | `payroll.mail.config.update` / `.approve` | S(approve) A |
| `run.dry` | `payroll.run.dryrun.execute` | O S F [PA] |
| `run.commit` | `payroll.run.salary.commit` | O S |
| `period.approve` | `payroll.period.salary.approve` | S |
| `period.close` | `payroll.period.salary.close` | S |
| `period.reopen` | `payroll.period.salary.reopen` | S |
| `report.read` | `payroll.report.data.view` | O S F [PA] |
| `salary.view` | `payroll.salary.amount.view` | O S F (admin TIDAK) [PA] |
| `audit.read` | `payroll.audit.log.view` | S A [PA] |
| `employee.sync.view` | `payroll.employee.sync.view` | S A (baca riwayat sync HRIS, T188; seed 20261218011157 memberi ke SUPER_ADMIN saja, role lain diberi eksplisit; NIK/nama tidak di-mask) [PA] |
| `formula.write` / `.approve` | `payroll.formula.rule.update` / `.approve` | A / S |
| `subsidy.write` / `.approve` | `payroll.subsidy.rule.update` / `.approve` | S F / F S |
| `fx.write` | `payroll.fx.rate.update` | F |
| `gl.setup` | `payroll.gl.setup.update` | A F [PA] |
| `gl.export` | `payroll.gl.export.execute` | F [PA] |

Catatan:
- 4-eyes (pembuat ≠ approver) dicek di API dan constraint DB, bukan oleh IAM.
- Setup GL (T256, D-133 (3)): `Create/Update/CloseGLSetup` hanya mengajukan perubahan (`payroll.gl.setup.update`); approver memakai `ApproveGLSetupChange`/`RejectGLSetupChange` (`payroll.gl.setup.update`) dan butuh juga `payroll.gl.export.execute` + `payroll.report.data.view` untuk melihat daftar pengajuan (`ListGLSetupChanges`). Approver harus user lain dari pengaju.
- Menu: HR > Payroll (`HR_PAYROLL`, `/hr/payroll`), dikunci `payroll.module.root.view`.
- SUPER_ADMIN menerima semua kecuali `payroll.salary.amount.view` (spec 07: admin tidak melihat gaji).
- Tidak ada bypass role (D-79 (4), T033q): SUPER_ADMIN lolos hanya lewat permission yang di-seed di atas, termasuk
  commit run (`payroll.run.salary.commit`) dan buka PII (`payroll.master.employee.update`). Permission dibaca dari
  cache Redis IAM (JWT IAM tidak membawa permission), jadi pencabutan di IAM juga berlaku untuk admin, paling lambat
  setelah entri cache kedaluwarsa (satu TTL access token; IAM belum meng-invalidasi saat role berubah). Redis auth
  mati = semua user, admin juga, ditolak. Permission `payroll.*` baru wajib di-seed ke
  SUPER_ADMIN (atau role lain) di migrasi IAM yang sama, kalau tidak admin ikut terkunci.
- `PAYROLL_ADMIN` (D-119, T214): `module.root.view`, `master.{employee,component,template,company,currency}.view`, `master.company.update`, `report.data.view`,
  `salary.amount.view`, `run.dryrun.execute`, `slip.file.export`, `gl.setup.update`, `gl.export.execute`, `audit.log.view`, `employee.sync.view` (15 kode).
  Role Officer/Supervisor/Finance per jabatan (D-12) tetap belum dibuat.

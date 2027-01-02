# Payroll — runbook go-live (initial load production, gladi 202612, go-live 202701)

Bahan T028i/T028j (D-62 hibrida). Hanya perintah dan placeholder: **tanpa** NIK, nama, nominal, atau password.
Password diambil dari password manager (`goapps/<env>/postgres/<role>`), bukan diketik di berkas.
Setiap baris `payroll-sync|report|mailer|recon|admin <sub> -flag` di berkas ini sudah dicocokkan dengan `-h` CLI (T028v, T244).
`payroll-admin` (T243/T245) = master yang hidup di GoApps tanpa UI (`gl-setup`, `dept-cost-group`), DSN `payroll_app`, `-actor` wajib
`user_id` yang terdaftar di `pyr_user_scope` dengan scope divisinya (T247), pengaju ≠ penyetuju (4-eyes).

Placeholder: `<ENV>` (staging|production), `<NS>` (namespace), `<TAG>` (tag image payroll), `<CID>` (company id
MGT di DB target), `<DUMP>` (folder spool lokal IT), `<N_*>` (jumlah baris dari `check_spool.sh`), `<HOST>`.
Keputusan D-68 (ACCEPTED 2026-11-14): production hanya data riil (dump sesudah close Oracle 202612); gladi 202612 di **staging**
dengan absensi dummy (D-64); recon 202701 di **DB salinan** production. `sync dummy-period`/`dummy-janbase` menolak
`APP_ENV=production` (T028w).

## 0. Prasyarat

- Branch payroll sudah di `main` (T028n), image `ghcr.io/mutugading/payroll-service:<TAG>` ada, staging hijau (T028h).
- `<TAG>` sama untuk Deployment dan semua Job CLI (Job membawa `deploy/grants.sql` + `check_ready.sql` dari image).
- `expect_version` = nomor migrasi terakhir di image (`ls services/payroll/migrations/postgres | tail -1`; branch F2 per 2027-01-01:
  `20270101054013`). `check_ready` juga mewajibkan fungsi SECURITY DEFINER `fn_gl_setup_decide` (T243) dan `fn_dept_cost_group_decide` (T245).
- DB dev/kind yang sudah di versi F2 lama (migration 61, 62, 65-68 bernomor 6 digit) wajib di-reset atau `migrate force` ke 64: versi baru F2 berformat timestamp UTC (`2026121801115x`) dan dijalankan ulang (D-115 (4)); production/staging belum punya payroll, tidak terdampak.
- Sesudah merge go-live → F2 (T255, T259): migration go-live T242/T243/T245/T245a/T246 bernama `20261217100000`–`20261217100400`
  (dulu `000065`–`000068`, diganti T259 karena R8, D-115 (1)); lebih kecil dari versi timestamp F2. DB baru menjalankan semuanya
  berurutan; DB dev F2 yang sudah di versi timestamp akan **melewati** `20261217100x00` tanpa pesan, dan DB yang tercatat di versi
  numerik 65–68 tidak punya berkas versi itu lagi: keduanya wajib di-reset (drop DB lalu migrate up dari kosong) atau `migrate force 64`
  lalu `migrate up` oleh pemiliknya (D-115 (4)).
- HRIS: karyawan JAKARTA `sts_payroll=1` (D-59 (1), tindakan tim HRIS). Cek sebelum `sync att` JAKARTA.
- **Dua akun API: maker ≠ checker (D-80 (5), T033o).** Pengguna yang meng-commit run tidak boleh approve/close periode yang
  sama, juga bukan admin: API menjawab 403 `PERMISSION_DENIED` dengan `details.reason = maker_checker` dan menulis audit
  `PERIOD_APPROVE_DENIED` / `PERIOD_CLOSE_DENIED`. Siapkan di staging **dan** production sebelum gladi/go-live: akun **maker**
  (`payroll.run.dryrun.execute`, `payroll.run.salary.commit`) dan akun **checker** (`payroll.period.salary.approve`,
  `payroll.period.salary.close`), keduanya dengan scope divisi yang diproses (`$TOKEN_MAKER` / `$TOKEN_CHECKER` di langkah 4.3
  dan 5.1). Run ulang (supersede) memindahkan maker ke pengguna yang meng-commit terakhir; Reopen tidak mengubahnya.

## 1. Urutan deploy (sekali per environment, `P/docs/database.md` §Urutan)

1. **Secret** (T028s): blok `payroll-db-secret`, `payroll-pii-secret`, `payroll-oracle-sync-secret`,
   `payroll-smtp-secret`, `payroll-report-config` dari `goapps-infra/base/secrets/secrets-template.yaml`.
   `OWNER_USER` **harus `payroll_migrator`** (login; `payroll_owner` NOLOGIN), `OWNER_PASSWORD` = password
   `payroll_migrator` (perbaikan template: T028u2). `APP_PASSWORD` = nilai di userlist `pgbouncer-vps`.
   Kunci PII production dibuat sekali dan disimpan di password manager: kunci hilang = data PII tidak terbaca.
   ```sh
   kubectl get secret -n <NS> payroll-db-secret payroll-pii-secret payroll-oracle-sync-secret payroll-smtp-secret payroll-report-config
   kubectl get secret -n <NS> payroll-db-secret -o jsonpath='{.data.OWNER_USER}' | base64 -d   # harus payroll_migrator
   ```
2. **Bootstrap** (DBA, sekali per cluster): `deploy/bootstrap.sql` sebagai superuser (role, `payroll_db`, schema).
   ```sh
   psql "postgres://<superuser>@<HOST>:5432/postgres?sslmode=require" -v ON_ERROR_STOP=1 -f services/payroll/deploy/bootstrap.sql
   ```
   Lalu set password login role (`payroll_migrator`, `payroll_app`, `payroll_etl`, `payroll_recon`) dari password manager.
   `payroll_ro` adalah grup NOLOGIN (T033g2). Cluster yang di-bootstrap sebelum T033g2 (staging) perlu diubah sekali sebagai DBA:
   `ALTER ROLE payroll_ro NOLOGIN; CREATE ROLE payroll_recon LOGIN INHERIT PASSWORD '<pw>' CONNECTION LIMIT 5 IN ROLE payroll_ro;`
   `ALTER ROLE payroll_recon SET search_path = payroll, pg_catalog; ALTER ROLE payroll_recon SET default_transaction_read_only = on;`
   `GRANT CONNECT ON DATABASE payroll_db TO payroll_recon; REVOKE CONNECT ON DATABASE payroll_db FROM payroll_ro;`, lalu
   sekali `scripts/fix/t033g2_audit_scrub.sql` sebagai `payroll_migrator` sesudah langkah 3 (D-77 (2b), idempoten, tidak bisa
   dibatalkan: `pg_dump -t payroll.pyr_audit_log` dulu). Rilis bersama T033g3 (secret/Job recon & skrip gladi masih `payroll_ro`).
3. **Job `payroll-migrate`** (migrate up + grants.sql, satu Job):
   ```sh
   kustomize build services/payroll-service/overlays/<ENV>/jobs | sed "s|IMAGE_TAG|<TAG>|" \
     | yq 'select(.metadata.name == "payroll-migrate")' | kubectl apply -f -
   kubectl wait -n <NS> --for=condition=complete job/payroll-migrate --timeout=10m
   kubectl logs -n <NS> job/payroll-migrate --all-containers
   ```
   Gagal di grants karena `lock_timeout`: hapus Job lalu jalankan ulang (migrate up jadi no-op).
   **3b. Backfill `pe_npwp_kind`** (hanya deploy yang membawa migrasi `20270101054013`/T248 pada DB yang sudah berisi karyawan; D-134 (1)(6),
   detail dan arti keluaran di bagian "Backfill `pe_npwp_kind`" di bawah). Lewat Job `payroll-sync` (pola 2.3) dengan kunci production,
   per company `<CID>`: dry-run dulu (`["backfill-npwp-kind","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>"]`), baca hitungan "bukan 15/16
   digit" dan "tidak terbaca" (harus 0; kalau tidak, berhenti dan perbaiki master/kunci), baru `-apply`. **Dry-run production juga dijalankan
   sebelum tanggal deploy**, supaya sisa NPWP bukan 15/16 digit sudah diperbaiki HR sebelum deploy. `check_ready` (langkah 5) FAIL bila masih
   ada karyawan **aktif** (`pe_sts_payroll`=2) ber-hash NPWP tanpa jenis; karyawan nonaktif hanya WARN (D-134 (6)).
4. **PgBouncer** (kalau `pgbouncer.ini`/userlist berubah, wajib sebelum rollout):
   `kubectl rollout restart deploy/pgbouncer-vps -n database && kubectl rollout status deploy/pgbouncer-vps -n database`
5. **check_ready** (read-only, image membawa `/app/deploy/check_ready.sql`):
   ```sh
   psql "postgres://payroll_recon@<HOST>:5432/payroll_db?sslmode=require" -v ON_ERROR_STOP=1 \
        -v expect_version=<N> -f services/payroll/deploy/check_ready.sql > /tmp/check_ready.txt
   grep -c '^FAIL' /tmp/check_ready.txt    # harus 0; selain 0 = berhenti
   ```
6. **Rollout** Deployment lewat ArgoCD (production: sync manual, D-62 (8)), lalu `kubectl rollout status -n <NS> deploy/payroll-service`
   dan `/healthz` sehat.
7. **Data referensi** (sekali, API `payroll.*` admin): `POST /api/v1/payroll/currencies` (IDR),
   `POST /api/v1/payroll/companies` (MGT → catat `<CID>`), `POST /api/v1/payroll/companies/<CID>/divisions` (SOLO, JAKARTA).
   Scope user IT/HR di `pyr_user_scope` diisi admin payroll (D-05/T006a), minimal `<CID>:SOLO`, `<CID>:JAKARTA`.
7b. **Daftar departemen MB (D-133 (2), T245; sesudah langkah 7, sebelum §2.4).** Seed migrasi 20261217100000 tidak jalan di environment
   baru (company dibuat sesudah migrate), dan sync karyawan dengan daftar kosong tidak menebak grup Permanent (`MB_LIST_EMPTY`).
   Isi sekali lewat `payroll-admin` (audit + 4-eyes), isi awal = dump 2026-12-22: SOLO `MB`. `<USER_A>` (pengaju) dan `<USER_B>`
   (penyetuju) = dua `user_id` IAM berbeda yang punya scope `<CID>:SOLO` di `pyr_user_scope`. Job = template `payroll-report` dengan
   command diganti (DSN `payroll_app`; secret laporan dibuang):
   ```sh
   adm() {  # adm '<args JSON>': satu perintah payroll-admin sebagai Job; log ke stdout; gagal = exit non-nol
     kubectl delete job -n <NS> payroll-admin --ignore-not-found --wait=true
     kustomize build services/payroll-service/overlays/<ENV>/jobs/templates | sed "s|IMAGE_TAG|<TAG>|" \
       | yq "select(.kind == \"Job\" and .metadata.name == \"payroll-report\") | .metadata.name = \"payroll-admin\"
             | del(.spec.template.spec.containers[0].envFrom)
             | .spec.template.spec.containers[0].command = [\"/app/payroll-admin\"]
             | .spec.template.spec.containers[0].args = $1" | kubectl apply -f -
     kubectl wait -n <NS> --for=jsonpath='{.status.conditions[0].status}'=True job/payroll-admin --timeout=5m
     kubectl logs -n <NS> job/payroll-admin
     [ "$(kubectl get job -n <NS> payroll-admin -o jsonpath='{.status.succeeded}')" = 1 ]
   }
   adm '["dept-cost-group","add","-company","<CID>","-division","SOLO","-dept","MB","-reason","seed D-133 (2) dump 2026-12-22","-actor","<USER_A>"]'
   adm '["dept-cost-group","approve","-company","<CID>","-division","SOLO","-id","<ID dari baris pengajuan #ID>","-actor","<USER_B>"]'
   adm '["dept-cost-group","list","-company","<CID>","-division","SOLO","-actor","<USER_A>"]'    # harus "SOLO MB MB ..." + "1 departemen"
   ```
   Akun jurnal GL (`pyr_gl_setup`) **tidak** diisi di sini: seed sekali dari dump lewat `sync gl-seed` di skrip §2.3 (D-133 (3)).
8. **Akun email + Reply-To HR per divisi** (T028g4, D-69; sesudah langkah 7 karena butuh `<CID>`; sebelum email slip/uji).
   Sebagai `payroll_migrator` (`payroll_app` hanya SELECT pada `pyr_mail_account`, D-62). Alamat nyata dari HR/IT
   lewat variabel, tidak ada di repo. `secret_ref` = NAMA secret SMTP, bukan kredensialnya. Idempoten: ulang = update
   (satu baris aktif per company+divisi). Variabel wajib kosong/hilang = skrip berhenti (exit non-nol, tidak ada perubahan).
   ```sh
   psql "postgres://payroll_migrator@<HOST>:5432/payroll_db?sslmode=require" \
        -v company_id=<CID> -v host=<SMTP_HOST> -v from_address=<FROM> -v secret_ref=<NAMA_SECRET> \
        -v reply_to_solo=<HR_SOLO> -v reply_to_jakarta=<HR_JAKARTA> \
        [-v port=587] [-v from_name='HR MGT'] -f services/payroll/deploy/seed_mail_account.sql
   ```
   Tanpa langkah ini email tetap jalan: Reply-To jatuh ke env `PAYROLL_SMTP_REPLY_TO` (D-69 (3)), jadi langkah ini
   tidak memblokir go-live. Cek: Job `payroll-mailer` dengan `-test-to` (§4.5) → Reply-To di email uji SOLO ≠ JAKARTA.

## 2. Initial load histori (Job `payroll-sync`)

### 2.1 Dump Oracle (IT, read-only, SQL*Plus ≥ 12.2)

**Waktu dump (D-68 (1)(2))**: `salary-legacy` menutup (CLOSED) **setiap** periode yang ada di MAIN/DETAIL dump. Dump
**production** diambil **sesudah close Oracle 202612** (202612 masuk sebagai LEGACY CLOSED; YTD/JAN_BASE 202701 dari LEGACY).
Dump **staging** (gladi) memakai dump yang sudah ada s.d. 202610, sehingga 202611/202612 tetap OPEN untuk engine. Dari folder `<DUMP>`
berisi `spool_one.sql`:
```sh
sqlplus -s <oracle_ro>@<ezconnect> @scripts/oracle-spool/spool_recon_open.sql   # EMP, COMPNT_*, input, IM_VS_STATIC_VALUE (PAYROLLSETUP/EMPTAX), MAIN/DETAIL, rekap, THR, DONE
sqlplus -s <oracle_ro>@<ezconnect> @scripts/oracle-spool/spool_t009d2_e2.sql    # + MGT_PAYROLL_SETUP, FM_EXCHANGE_RATE (FM_DEPARTMENT ikut ter-spool, tidak dipakai)
scripts/oracle-spool/check_spool.sh <DUMP> open             # semua OK, tanpa KOLOM-RUSAK; catat baris=<N_*>
for t in MGT_PAYROLL_SETUP FM_EXCHANGE_RATE IM_VS_STATIC_VALUE; do echo "$t $(( $(wc -l < <DUMP>/$t.psv) - 1 ))"; done
```
`fx-rate` membandingkan `-expect-rows` dengan baris **terpilih** (IDR→USD BOOK), bukan seluruh berkas: hitung dulu
(`awk -F'|'` pada kolom itu) atau jalankan tanpa flag, lalu cocokkan keluaran. `FM_DEPARTMENT` tidak dimuat lagi (D-133).
Spool SQL*Plus Windows ber-CRLF: buang `\r` dulu (`awk -F'|' '{sub(/\r$/,"")} ...'`), kalau tidak kolom terakhir (`DEPT_FIELD_01`)
tidak cocok dan hitungan salah. Cara hitung yang teruji: `infra/scripts/local/payroll-initload-gladi.sh` (`N_FX_BOOK`).

### 2.2 Urutan load (dependensi di kode, diuji `tests/etl`)

| # | Langkah | Butuh | Bukti di kode/tes |
|---|---|---|---|
| 1 | `migrate` (master + template + legacy_map) | — | `employees`/`gl-setup`/`salary-legacy` memetakan via `pyr_component_legacy_map` (`component.go` "jalankan master dulu") |
| 2 | `employees` (+ COMPNT_EMP, HM_EMP_DATA opsional) | 1 | FK `pec_*`→`pyr_employee`; `TestETL_Employees` |
| 3 | `inputs` (rule_set 1, static value, attd_days, subsidi, tax_adj, holiday, addition, abnormal, batal) | 1 | P000 wajib ada (`input.go`); **sebelum** 5: baris periode CLOSED yang belum dimuat jadi exception (`TestETL_InputsAfterSalaryLegacyClosed`) |
| 4 | `att-legacy` (snapshot LEGACY) | — | **sebelum** 5: `salary-legacy` menolak periode tanpa snapshot LEGACY (`salary_legacy.go`, `TestETL_SalaryLegacyRuns`) |
| 5 | `salary-legacy` (run LEGACY + periode CLOSED) | 1, 4 | `TestETL_SalaryLegacyRuns` |
| 6 | `att-legacy-fail` (PF/BF dari DETAIL) | 4, 5 | usage "setelah salary-legacy"; `TestETL_AttLegacyFailSkipsPeriodWithActiveRun` |
| 7 | `thr-legacy` | 1, 2 | THR head → `pyr_employee`; `TestETL_ThrLegacy` |
| 8 | `gl-seed` (seed sekali `pyr_gl_setup` dari dump 2026-12-22, D-133 (3)) | 1 | guard tetap 1335 baris + 4 exception P74; `TestETL_GlSetup*` |
| 9 | `fx-rate` | — | `TestETL_FxRate` |
| — | `hris-emp` (status kerja + `pe_cost_group`, D-133 (1)) | 2, §1 langkah 7b | **di luar skrip** (baca HRIS live): §2.4; `TestSyncHRISEmp_EmploymentAndCostGroup` |

`sync gl-setup` dan `sync cost-group` (baca ulang `MGT_PAYROLL_SETUP`/`FM_DEPARTMENT`) **tidak** dipakai go-live: alat seed/arsip saja
(D-133 (3)). Sesudah seed, akun jurnal diubah lewat `payroll-admin gl-setup` (4-eyes) dan daftar MB lewat `payroll-admin dept-cost-group`.

Catatan T033h/T033h3:
- **`grants.sql` wajib di-apply (Job `migrate`) sebelum** `salary-legacy`/`thr-legacy` versi ini: ETL membaca
  `pr_input_hash`/`ptr_input_hash` (checksum sumber per periode/event). Re-run dengan sumber berbeda = exception per periode.
- `att-legacy-fail` wajib `-company`. BF dibalik dengan nominal beras **periode itu** (`PD_BASIS_AMOUNT`), bukan
  COMPNT_EMP saat dump; baris tanpa basis memakai COMPNT_EMP dan dihitung di "A dari COMPNT_EMP" (harus 0 pada dump produksi).
- `gl-seed`/`gl-setup`: baris Salary/THR Payables tidak lagi dikunci per `MPS_DEPT` (legacy join hanya jabatan+divisi). Beda akun
  antar dept dalam satu grup = exception. Migrasi 000051 menghapus baris PAYABLE ETL lama yang ber-cost group, dan ekspor GL
  hanya membaca PAYABLE tanpa cost group. Environment baru tidak terpengaruh (`gl-seed` sekali). DB lama (staging) yang dimuat
  sebelum 000051: `sync gl-seed` dari dump 2026-12-22 sebelum ekspor GL (kalau tidak, hasilnya `GL_PAYABLE_UNMAPPED`).
- Grup biaya GL dibekukan per run (T246, D-138): Commit menyimpan `pe_cost_group` ke `psh_cost_group`, dan ekspor GL/bank/reco membaca
  nilai itu. Perubahan status HRIS atau daftar MB sesudah Commit baru berlaku di run berikutnya (periode OPEN: Commit ulang), dan
  ekspor ulang periode CLOSED tetap sama. Run LEGACY hasil ETL dan run sebelum migrasi `20261217100400` tidak punya snapshot
  (`psh_cost_group` NULL) dan tetap membaca grup live.
- Selama `sync att`/`att-snapshot`/`dummy-*` berjalan pada satu periode, approve/close/reopen/Commit periode itu
  gagal cepat `RUN_IN_PROGRESS` (run lock): ulangi sesudah sync selesai.
- `att-snapshot` menolak jendela harian yang tanggal terakhirnya < 25. Untuk divisi yang memang tanpa jadwal tanggal 25,
  operator boleh menambah `-allow-no-day25`. Override ini hanya lolos kalau batch daily OK terakhir dimulai sesudah
  26 00:00 WIB. Itu bukti waktu sync, bukan bukti isi HRIS, jadi cek dulu dengan HRIS bahwa tanggal 25 memang kosong.

`prune-excluded` tidak dipakai (cakupan D-35.1/D-43 sudah di `salary-legacy`). `dummy-*` **dilarang** di staging/production.
Rotasi kunci PII (`PAYROLL_PII_KEY`/HMAC) sesudah go-live: `P/docs/runbook-pii-rotation.md` (`sync rotate-pii`/`verify-pii`, D-75).

**`sync employees` dan attachment COMPNT_EMP (D-86 (2), T067a/T067b).** Kepemilikan baris dibaca dari `updated_by`:
- Upsert ETL selalu menulis `updated_by='ETL'`. Baris aplikasi (user id) dengan kunci (company, NIK, divisi, komponen) yang sama
  dengan baris sumber **direbut** ETL: nilainya ditimpa dan barisnya kembali milik ETL (pola sama dengan input, D-77).
- Baris yang tidak ada di sumber di-prune hanya bila `updated_by` = `ETL`/NULL. Baris yang sudah disentuh aplikasi (Put, ganti level)
  jadi milik user dan **tidak pernah di-prune**, walau dihapus di Oracle; HR harus menghapusnya dari aplikasi.
- Lapor saja: jalankan `sync employees ... -dry` lebih dulu. Seluruh load jalan di transaksi yang di-rollback; baris basi
  (contoh nik/sysid ≤10) dilaporkan sebagai `WARN`, termasuk yang melewati `-max-prune` (run nyata gagal tanpa `-allow-prune`).
  Tidak ada yang tersimpan (tanpa audit, tanpa upsert). Jalankan `-dry` sebelum run produksi dan periksa daftarnya.
- `-dry` **selalu exit 0** walau run nyata akan gagal: baca baris `WARN DRY: akan gagal tanpa -allow-prune`, bukan exit code. Keluaran
  `dst=` juga tercetak seolah tersimpan; yang berlaku hanya baris `DRY: tidak ada perubahan`. Dry tetap meng-upsert ±118k baris
  lalu rollback (dead tuples, row lock sementara): jalankan di luar jam commit run.
- Run nyata gagal + rollback bila baris basi > `-max-prune` (default 50 per divisi) **atau** satu karyawan kehilangan semua
  attachment ETL (walau di bawah 50; mis. HR sah menghapus semua komponen satu NIK di Oracle): periksa daftarnya, lalu `-allow-prune`.
- Audit `ETL_PRUNE_COMPNT_EMP` menyimpan jumlah + sampel ≤10 `nik/sysid` (`pal_after`); daftar lengkap hanya di keluaran WARN, simpan lognya.
- `sync employees` tidak boleh jalan bersamaan dengan commit run gaji/THR: DELETE tidak memakai advisory lock run (belum ada).
- `check_ready`: policy `pyr_employee_component` 1 → 4 (`p_etl_sel/ins/upd/del`). `expect_policies` tidak dipakai di runbook ini
  (jumlahnya berubah tiap migrasi; gladi 2027-01-01 di migrasi 68 (sekarang `20261217100300`, T259) mencatat 198).
Semua langkah idempoten (ulang = no-op/sumber harus sama); setiap langkah satu transaksi, gagal = rollback langkah itu saja.

### 2.3 Menjalankan di cluster

Job `payroll-sync` membawa `PAYROLL_ETL_DSN` + kunci PII; root filesystem read-only, hanya `/out` yang bisa ditulis.
Render dengan `command` diganti skrip yang menunggu dump disalin lalu menjalankan langkah 1–9 §2.2 berurutan (`set -e`:
berhenti pada error pertama). `<DUMP>` = dump sesudah close Oracle 202612; `MGT_PAYROLL_SETUP` di dalamnya harus 1335 baris (isi
dump 2026-12-22, D-132). Jumlah lain: `gl-seed` berhenti (guard tetap) → **berhenti dan tanya** (jangan menukar berkas di `<DUMP>` sendiri).
```sh
cat > /tmp/initial-load.sh <<'EOF'
set -eu
until [ -f /out/dump/DONE.LST ]; do sleep 5; done
S=/app/payroll-sync; D=/out/dump; C=<CID>
$S migrate         -dir $D -dsn "$PAYROLL_ETL_DSN" -company $C -expect-master <N_MASTER> -expect-template <N_TEMPLATE>
$S employees       -dir $D -dsn "$PAYROLL_ETL_DSN" -company $C -expect-emp <N_EMP> -expect-compe <N_COMPE>
$S inputs          -dir $D -dsn "$PAYROLL_ETL_DSN" -company $C -expect-addition <N_ADDITION> -expect-abnormal <N_ABNORMAL>
$S att-legacy      -dir $D -dsn "$PAYROLL_ETL_DSN" -company $C -expect-rekap <N_REKAP> -expect-add <N_REKAP_ADD> -expect-sch <N_SCH>
$S salary-legacy   -dir $D -dsn "$PAYROLL_ETL_DSN" -company $C -expect-main <N_MAIN> -expect-detail <N_DETAIL>
$S att-legacy-fail -dir $D -dsn "$PAYROLL_ETL_DSN" -company $C
$S thr-legacy      -dir $D -dsn "$PAYROLL_ETL_DSN" -company $C -expect-main <N_THR_MAIN> -expect-detail <N_THR_DETAIL>
$S gl-seed         -dir $D -dsn "$PAYROLL_ETL_DSN" -company $C
$S fx-rate         -dir $D -dsn "$PAYROLL_ETL_DSN" -expect-rows <N_FX_BOOK>
echo INITIAL-LOAD-OK
EOF
kustomize build services/payroll-service/overlays/<ENV>/jobs | sed "s|IMAGE_TAG|<TAG>|" \
  | yq 'select(.metadata.name == "payroll-sync") | .spec.activeDeadlineSeconds = 14400
        | .spec.template.spec.containers[0].resources.limits.memory = "4Gi"
        | .spec.template.spec.containers[0].command = ["/bin/sh","-c"]
        | .spec.template.spec.containers[0].args = [load_str("/tmp/initial-load.sh")]' | kubectl apply -f -
POD=$(kubectl get pod -n <NS> -l job-name=payroll-sync -o name | head -1)
kubectl exec -n <NS> $POD -- mkdir -p /out/dump
kubectl cp <DUMP>/. <NS>/${POD#pod/}:/out/dump      # salin semua .psv; DONE.LST ikut, jadi load mulai sesudah cp selesai
kubectl logs -n <NS> -f job/payroll-sync > /tmp/initial-load.log  # simpan lokal; log berisi jumlah & checksum, tanpa NIK
kubectl delete job -n <NS> payroll-sync              # emptyDir (berisi dump gaji) ikut terhapus
```
Limit memori 4Gi khusus initial load: `salary-legacy` memuat seluruh MAIN/DETAIL (±2,4 jt baris) dan kena OOMKilled pada limit template 1Gi (gladi T028i2a).
`DONE.LST` (ditulis spool paling akhir) harus tersalin **terakhir**: kalau ragu, salin dulu tanpa DONE.LST lalu `kubectl exec ... touch /out/dump/DONE.LST`.
**Exception ETL = berhenti, kecuali tepat tiga jumlah `yymm kotor` di dump sesudah close 202612 (D-137 (1)):**
`MGT_PAYROLL_ATTD_DAYS` 1, `MGT_PAYROLL_ADDITION` 9, `MGT_PAYROLL_ATT_REKAP` 1 (kolom YYMM sumber berisi bukan yymm, mis. `2027`,
`102026`, `1`; ETL melewati barisnya, exit 0, load lanjut). `MGT_PAYROLL_SETUP` dikecualikan (dijaga `gl-seed` di bawah). Hitung dari log:
```sh
awk '/^  EXCEPTION /{t=$2; if (t!="MGT_PAYROLL_SETUP") c[t]++} END{for (t in c) print t"="c[t]}' /tmp/initial-load.log | LC_ALL=C sort
#   harus persis: MGT_PAYROLL_ADDITION=9 / MGT_PAYROLL_ATTD_DAYS=1 / MGT_PAYROLL_ATT_REKAP=1 (tiga baris, tanpa tabel lain)
grep -Ec '^  EXCEPTION MGT_PAYROLL_(ATTD_DAYS|ADDITION|ATT_REKAP) baris [0-9]+: [A-Z_]+ ".*" bukan yymm$' /tmp/initial-load.log   # harus 11
```
(skrip gladi memakai gate yang sama, ditambah ringkasan `exc=<N>` per tabel). Tabel lain yang punya exception, jumlah tiga tabel itu
berbeda (kurang maupun lebih), atau pesan selain `bukan yymm` = **berhenti**. Arti berhenti: langkah ETL yang sudah selesai tetap
ter-commit (runbook ini tidak punya prosedur rollback per langkah); **jangan** lanjut ke §2.4, §3, run 202701, atau GL, laporkan
jumlah per tabel (tanpa NIK) ke pemilik proyek, dan ikuti keputusannya. `-allow-exceptions`
pada `thr-legacy`/`salary-legacy`/`fx-rate` belum punya keputusan, jadi jangan dipakai.

**`gl-seed` dan 4 baris Potongan 74 JAKARTA (D-133 (3), D-114 (2), D-132).** Tanpa flag: guard di kode menerima **tepat** 1335 baris
dan tepat 4 exception `komponen POTONGAN 74 (JAKARTA) tanpa peta sysid di pyr_component_legacy_map` (Staff HO, Driver HO, Solo Asmen,
Staff Bandung). Keluaran yang benar: `MGT_PAYROLL_SETUP src=1335 ... exc=4`, empat baris `EXCEPTION` P74, lalu
`seed selesai; 4 exception P74 JAKARTA dilewati`, exit 0. Jumlah baris atau exception lain (mis. `akun tidak terurai`) = rollback penuh +
exit non-nol = **berhenti**. Ulang = no-op (idempoten); ditolak bila master sudah diubah lewat `payroll-admin gl-setup` (APPLIED).
Syarat D-114 (2), `salary-legacy` `exc=0` (P74 tanpa transaksi), dijaga urutan skrip (`set -eu`): cek barisnya di log.
Simpan log `gl-seed` sebagai bukti seed.
Perilaku ETL yang perlu diketahui operator (T033h4):
- `inputs`: rule subsidi ETL yang tak lagi diturunkan dari MPSP (YN jadi N, baris hilang, spool terpotong) **membuat load gagal + rollback**; kosong total juga gagal. Pakai `-allow-retire` hanya setelah memastikan perubahannya memang di sumber.
- `thr-legacy`: baris DETAIL dengan `TD_YYMM`/`TD_TYPE`/`TD_DIVISION` rusak bersifat wildcard pada bagian kuncinya: semua event **baru** NIK itu ditahan (exception) sampai sumber diperbaiki. Event yang sudah dimuat (CLOSED) tidak terpengaruh.
- Level template yang pernah disunting di aplikasi tercatat di `pyr_component_template_owner` dan **tidak lagi diisi ETL**; tidak ada jalur melepasnya lewat ETL (ubah di aplikasi).
Langkah gagal → perbaiki penyebab, ulangi seluruh skrip (langkah yang sudah sukses jadi no-op).

### 2.4 Status kerja HRIS dan grup biaya (D-133 (1)(5), sesudah `INITIAL-LOAD-OK` dan §1 langkah 7b, sebelum run 202701)

`pe_cost_group` tidak lagi dari `FM_DEPARTMENT`: `sync hris-emp` mengisi `pe_employment_status` dari HRIS live dan menurunkan grup
(CONTRACT bila status Contract, MB bila dept ada di daftar MB, selain itu MGT). Job `payroll-sync` (akun Oracle `oracle-credentials`):
1. Pra-cek daftar MB (read-only `payroll_recon`): `SELECT count(*) FROM payroll.pyr_dept_cost_group WHERE pdcg_company_id = <CID> AND
   pdcg_division = 'SOLO';` harus ≥ 1. 0 = kerjakan §1 langkah 7b dulu (sync melaporkan `MB_LIST_EMPTY` dan grup Permanent tidak diisi).
2. Dry-run: args `["hris-emp","-company","<CID>","-out","/out/hris-emp-dry.json"]`. Catat `update=<U> draft=<D>` dari ringkasan.
3. Apply dengan batas **eksplisit**: sync pertama mengisi `pe_employment_status` ±1.000 karyawan, default `-max-update 50` pasti gagal
   + rollback. `["hris-emp","-company","<CID>","-out","/out/hris-emp.json","-apply","-max-update","<U+D dari dry-run>"]`. Angka jauh
   di atas jumlah karyawan aktif (±1.070) = berhenti dan periksa laporan dulu.
4. Cek pasca-sync (read-only `payroll_recon`), keduanya **harus 0**:
```sh
psql "postgres://payroll_recon@<HOST>:5432/payroll_db?sslmode=require" -v ON_ERROR_STOP=1 <<'SQL2'
-- (d) karyawan aktif tanpa grup biaya: laporan GL gagal GL_COSTGROUP_MISSING
SELECT pe_division, count(*) AS aktif_tanpa_cost_group FROM payroll.pyr_employee
 WHERE pe_company_id = <CID> AND pe_sts_payroll = 2 AND coalesce(pe_cost_group, '') = '' GROUP BY 1;
-- (e) D-133 (5)/D-132, D-137 (2): CONTRACT aktif dengan attachment aktif P34/T57 (pyr_employee_component frz_flag 2); setup CONTRACT
--     untuk P34/T57 sudah tidak ada, jadi setiap orang di sini membuat laporan GL 202701 gagal seluruh run.
--     Dicocokkan lewat pec_component_sysid -> pyr_component_legacy_map: pec_type/pec_id nullable sejak migrasi 000023 dan tidak diisi
--     aplikasi (AttachmentRepository.Upsert), sedangkan sysid selalu terisi (baris ETL juga), jadi tidak perlu cabang type/id
SELECT e.pe_division, count(*) AS contract_p34_t57 FROM payroll.pyr_employee e
 WHERE e.pe_company_id = <CID> AND e.pe_sts_payroll = 2 AND e.pe_cost_group = 'CONTRACT'
   AND EXISTS (SELECT 1 FROM payroll.pyr_employee_component c
                WHERE c.pec_company_id = e.pe_company_id AND c.pec_nik = e.pe_nik AND c.pec_division = e.pe_division AND c.pec_frz_flag = 2
                  AND c.pec_component_sysid IN (SELECT m.pclm_sysid FROM payroll.pyr_component_legacy_map m
                       WHERE m.pclm_company_id = e.pe_company_id
                         AND ((m.pclm_legacy_type = 'Potongan' AND m.pclm_legacy_id = 34) OR (m.pclm_legacy_type = 'Tunjangan' AND m.pclm_legacy_id = 57))))
 GROUP BY 1;
SQL2
```
   (d) > 0: departemen HRIS orang itu belum punya grup biaya (atau NIK tidak ditemukan di HRIS; lihat laporan `hris-emp`). Serahkan
   daftar ke HR/Finance lewat kanal internal, koreksi di HRIS atau tambahkan grup lewat 7b, lalu ulangi langkah 2–4 sampai 0.
   (e) > 0: ambil daftar NIK-nya (query yang sama, `SELECT e.pe_nik` dengan `\copy ... TO '<berkas lokal>'`), serahkan ke HR lewat
   kanal internal, **bukan** log/tiket/repo. HR menonaktifkan attachment P34/T57 orang itu atau mengoreksi status kerja di HRIS, lalu ulangi langkah 2–4
   sampai (e) = 0 sebelum run 202701 (alternatif D-133 (5): kembalikan baris setup CONTRACT lewat `payroll-admin gl-setup`, 4-eyes).
   Keluaran: hanya jumlah. Sesudah go-live, CronJob `payroll-hris-emp-dryrun` melaporkan perubahan bulanan; apply tetap manual.

## 3. Cek pasca-load (read-only, `payroll_recon`)

```sh
psql "postgres://payroll_recon@<HOST>:5432/payroll_db?sslmode=require" -v ON_ERROR_STOP=1 <<'SQL'
SELECT set_config('app.scopes', '<CID>:SOLO,<CID>:JAKARTA', false);
-- (a) D-65: baris MAIN sintetis D-35.2 ber-psh_emp_type numerik. HARUS 0. Skrip d65_emptype.sql TIDAK dijalankan di sini.
SELECT count(*) AS d65_numerik FROM payroll.pyr_salary_head
 WHERE psh_remarks = '[ETL:SYNTHETIC_MAIN D-35.2]' AND psh_emp_type ~ '^[0-9]+$';
-- (b) log ETL terakhir per tabel: src = dst, ok = true; src dibandingkan dengan <N_*> dari check_spool.sh
SELECT DISTINCT ON (pml_table) pml_table, pml_src_rows, pml_dst_rows, pml_ok, pml_run_at
  FROM payroll.pyr_migration_log WHERE pml_company_id = <CID> ORDER BY pml_table, pml_id DESC;
-- (c) periode LEGACY: semua CLOSED dengan run LEGACY ACTIVE (tanpa nominal)
SELECT pp_division, min(pp_yymm), max(pp_yymm), count(*) FILTER (WHERE pp_status <> 'CLOSED') AS bukan_closed
  FROM payroll.pyr_period WHERE pp_company_id = <CID> GROUP BY 1;
SQL
```
Kriteria: (a) = 0; (b) setiap tabel `pml_ok = t` dan `pml_src_rows` = `<N_*>` (tabel yang di-skip D-35.1 tercatat sebagai
SkippedRows di log Job, bukan selisih); (c) `bukan_closed` = 0 dan `max` = 202612. Hasil (agregat) → ACCEPTANCE L.3.

Validator agregat (T032a, D-72, 08§6 sisi Postgres; read-only, hanya agregat, tanpa NIK/nama/nominal per orang):

```sh
recon validate -company <CID> -yymm-from 201712 -yymm-to 202612 -out validate.json -dsn "postgres://payroll_recon@<HOST>:5432/payroll_db?sslmode=require"
```

JSON memuat Σ detail per (yymm, divisi, T/P) dan Σ tot_tunjangan/tot_potongan/net head per (yymm, divisi), NIK aktif per level,
baris detail LEGACY tanpa `pyr_component_legacy_map`, karyawan tanpa `birth_date`, dan kolom PII non-ciphertext di
`information_schema`. Exit 0 = `unmapped_legacy_lines` = 0 dan `plaintext_pii_columns` kosong; exit 1 = salah satunya dilanggar
(lihat `failures`); exit 2 = salah pakai/koneksi. Id alias D-36 (100/200/101/201 → T70/T71/P70/P71) dihitung terpetakan bila
targetnya punya baris map, dan dilaporkan terpisah di `aliased_d36_components`.

Pembanding dump (T032b, D-72; langkah sesudah query (c)): tambah `-dump <DUMP>` (folder berisi `MGT_PAYROLL_MAIN.psv` dan
`MGT_PAYROLL_DETAIL.psv`, **dump yang sama** dengan yang dimuat `salary-legacy`, bukan dump yang lebih lama/baru):

```sh
recon validate -company <CID> -yymm-from 201712 -yymm-to 202612 -dump <DUMP> -out validate.json -dsn "postgres://payroll_recon@<HOST>:5432/payroll_db?sslmode=require"
```
Dijalankan sebagai Job `payroll-recon` (dump disalin ke `/out/dump` seperti §2.3): naikkan `resources.limits.memory` ke `4Gi`
(template 1Gi mati tanpa keluaran saat membaca MAIN/DETAIL penuh; gladi T028i2a, ±1 menit).

Dump dibaca dengan parser, filter skip D-35.1, dan MAIN sintetis D-35.2 yang sama dengan loader, lalu dibandingkan per (yymm, divisi)
pada Σ detail T/P, jumlah baris detail, Σ head tunjangan/potongan/net (net = tunj - pot - rounding), dan jumlah baris head.
`dump_compare` di JSON: `diffs` (HARUS kosong; satu entri per angka yang beda, `where` = `db_only`/`dump_only` bila periode hanya di satu sisi),
`skipped_d35_1` (periode di luar cakupan D-35.1, dilaporkan sendiri, bukan selisih), `synthetic_main_d35_2` (jumlah MAIN sintetis per periode).
Selisih apa pun membuat exit 1. Keluaran tetap agregat (tanpa NIK/nama/nominal per orang).

## 4. Gladi end-to-end 202612 (staging, ACCEPTANCE L.2)

**Staging saja, bukan production (D-68 (2))**: initial load 2.3 menutup setiap periode di dump sebagai LEGACY CLOSED,
sedangkan run engine menolak periode CLOSED. Maka staging di-load dari dump s.d. 202610 (bukan dump sesudah close 202612),
dan periode 202611 (bila belum riil) + 202612 dibuat sebagai **dummy** klon 202610 (D-64 amandemen D-68). Hasil gladi
membuktikan alur dan Σ bank = Σ net_pay, **bukan** nominal (D-64 (6)). `sync dummy-*` ditolak di `APP_ENV=production`.
Langkah (staging, namespace `<NS>` staging, `APP_ENV` bukan production):

0. **Guard fail-closed (T033a).** `dummy-period`, `dummy-janbase`, dan purge menolak (di fungsi `etl.RunDummy*`, bukan hanya CLI)
   kecuali `current_database()` ada di allowlist **dan** `APP_ENV` bukan production. Isi env Job staging/salinan
   `PAYROLL_DUMMY_DB_ALLOW=<nama DB staging>` (koma untuk lebih dari satu); kosong/tidak diset = semua DB ditolak. Jangan pernah
   mengisinya di Job production. **Awas:** nama DB staging dan production sama (`payroll_db`), jadi allowlist saja tidak
   membedakan keduanya; pembeda kedua adalah `APP_ENV`, yang harus salah satu `development|local|test|staging` (whitelist,
   huruf besar/spasi dinormalisasi; `production`, `prod`, atau nilai lain ditolak). `sync-job.yaml` belum mengeset `APP_ENV`
   (jatuh ke `development`), jadi **set `APP_ENV` Job dari namespace dulu (T028i2c)**. Tambahkan juga
   `PAYROLL_DUMMY_DB_ALLOW=<nama DB staging>` hanya pada Job/overlay **staging** (env container Job `payroll-sync`). Purge default **dry-run** (cetak jumlah snapshot/rows/addition/attd_days, tidak menghapus
   dan tidak menulis audit); hapus sungguhan hanya dengan `-apply`.
1. Absensi dummy dari 202610, berurutan 202611 lalu 202612, per divisi (SOLO dan JAKARTA; `-workdays-delta` bila hari kerja beda):
   ```sh
   # args Job payroll-sync (pola header sync-job.yaml); DSN payroll_etl
   ["dummy-period","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-from","202610","-to","202611","-division","SOLO"]
   ["dummy-period","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-from","202611","-to","202612","-division","SOLO"]
   ["dummy-janbase","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-yymm","202701"]   # hanya bila gladi menjangkau Januari (D-64 (4))
   ```
   Klon snapshot + attd_days + addition (tanpa THR); tanpa konek HRIS, jadi tidak ada `att`/`snapshot` di gladi. Ulangi untuk `JAKARTA`.
   Bersihkan dummy sesudah gladi: jalankan dulu dry-run `dummy-period -purge -owner-dsn "$(PAYROLL_OWNER_DSN)" -to <YYMM> -division <DIV>`,
   periksa jumlahnya, lalu ulangi dengan `-apply` untuk menghapus.
2. Input periode (addition dsb.) tidak perlu diulang: sudah ikut terklon pada langkah 1.
3. Run lewat API. **Maker** (`$TOKEN_MAKER`: `payroll.run.dryrun.execute`, `payroll.run.salary.commit`) menghitung dan commit;
   **checker** (`$TOKEN_CHECKER`, pengguna lain: `payroll.period.salary.approve`) approve. Pengguna yang sama ditolak 403
   `maker_checker` (D-80 (5)):
   ```sh
   curl -sf -X POST "$API/api/v1/payroll/runs" -H "Authorization: Bearer $TOKEN_MAKER" \
     -d '{"yymm":202612,"division":"SOLO","company_id":<CID>,"mode":"RUN_MODE_DRY"}'          # cek warnings & total
   curl -sf -X POST "$API/api/v1/payroll/runs" -H "Authorization: Bearer $TOKEN_MAKER" \
     -d '{"yymm":202612,"division":"SOLO","company_id":<CID>,"process_date":"<YYYY-MM-DD>","mode":"RUN_MODE_COMMIT"}'
   curl -sf "$API/api/v1/payroll/runs?yymm=202612&division=SOLO" -H "Authorization: Bearer $TOKEN_MAKER"   # catat <RUN_ID>
   curl -sf -X POST "$API/api/v1/payroll/periods/202612/SOLO:approve" -H "Authorization: Bearer $TOKEN_CHECKER" -d '{}'
   ```
4. Laporan (Job `payroll-report`, `PAYROLL_APP_DSN` dari Job; keluaran ke `/out`, `kubectl cp` sebelum TTL 1 jam):
   ```sh
   ["recon-komponen","-yymm","202612","-division","SOLO","-company","<CID>","-out","/out/recon_komponen.xlsx"]
   ["reco","-yymm","202612","-division","SOLO","-company","<CID>","-out","/out/reco.xlsx"]
   ["bank","-yymm","202612","-division","SOLO","-company","<CID>","-transfer-date","<YYYY-MM-DD>","-out","/out/bank.xlsx"]
   ["gl","-yymm","202612","-division","SOLO","-company","<CID>","-out","/out/gl.xlsx"]
   ["slip","-yymm","202612","-division","SOLO","-company","<CID>","-out","/out/slip"]
   ```
   Periode belum APPROVED → ditolak; `-allow-open` hanya untuk gladi parsial (tercatat di audit).
   Bukti L.2: Σ bank = Σ net_pay run (dibaca dari workbook, agregat), workbook dibandingkan dengan versi manual HR.
5. Email uji (Job `payroll-mailer`; `-test-to` mengirim semua ke satu alamat uji, status item tidak berubah):
   ```sh
   ["create","-yymm","202612","-division","SOLO","-company","<CID>"]                       # catat batch=<BATCH>
   ["send","-batch","<BATCH>","-yymm","202612","-division","SOLO","-company","<CID>","-test-to","<alamat-uji>","-limit","3"]
   ["cancel","-batch","<BATCH>","-yymm","202612","-division","SOLO","-company","<CID>","-reason","gladi 202612 selesai"]
   ```
6. Ulangi 3–5 untuk JAKARTA. Simpan berkas keluaran di lokasi aman IT (data gaji nyata, tidak dikomit).

## 5. Go-live 202701 (production, T028j) dan rollback

1. Hari proses: absensi **riil** dari HRIS (D-58, D-61: ambil pada hari close legacy, sebelum periode dikunci), per divisi;
   `snapshot` menolak bila staging harian kosong (D-59 (1)):
   ```sh
   ["att","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-yymm","202701","-division","SOLO"]
   ["snapshot","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-yymm","202701","-division","SOLO"]
   ```
   Lalu `inputs` dari dump 202701 OPEN (pola 2.3: `inputs -dir /out/dump -dsn "$PAYROLL_ETL_DSN" -company <CID>`), run dry →
   commit oleh maker → approve oleh checker (pola 4.3, `yymm` 202701; `close` juga oleh bukan maker). Bagian 5.2 (recon) dikerjakan di DB salinan; tanpa dummy.
2. **Recon vs Oracle (syarat bayar D-62 (2b), D-68 (3))** di **DB salinan**, bukan production: `recon diff -target run:<RUN_ID>`
   butuh run LEGACY 202701 ACTIVE dan run ENGINE di DB yang sama, padahal satu periode hanya punya satu run ACTIVE dan
   `salary-legacy` menolak periode yang sudah dibuat engine. Alur: (a) `pg_dump` production → DB recon terpisah (mis.
   `payroll_recon`); (b) di salinan: `att` + `snapshot` + `inputs` 202701 (absensi **riil**, HRIS), run engine dry → commit
   (`<RUN_ID>`); (c) sesudah Oracle menghitung 202701: dump `salary-legacy` 202701 dimuat sebagai LEGACY di salinan;
   (d) `recon diff` di bawah, `PAYROLL_RECON_DSN` menunjuk salinan; (e) `DROP DATABASE` salinan sesudah keputusan bayar.
   Production tidak diubah oleh langkah ini. Perintahnya:
   ```sh
   ["diff","-yymm","202701","-division","SOLO","-company","<CID>","-target","run:<RUN_ID>","-out","/out/recon_202701_SOLO.json","-xlsx","/out/recon_202701_SOLO.xlsx"]
   ```
   (Job `payroll-recon`, `PAYROLL_RECON_DSN`; Job infra beralih di T033g3.) Kriteria: selisih 0 per komponen di luar D-47/D-50, Σ net_pay sama.
3. **Lulus** → laporan + email (pola 4.4–4.5 tanpa `-test-to`):
   ```sh
   ["send","-batch","<BATCH>","-yymm","202701","-division","SOLO","-company","<CID>","-wait"]
   ["report","-batch","<BATCH>","-yymm","202701","-division","SOLO","-company","<CID>","-out","/out/mail_report.xlsx"]
   ```
   Kirim ulang satu orang: `["resend","-batch","<BATCH>","-yymm","202701","-division","SOLO","-company","<CID>","-nik","<NIK>","-reason","<alasan>"]`.
4. **Rollback (gagal salah satu syarat D-62 (2))**: 202701 dibayar dari Oracle seperti biasa. Di GoApps: **jangan**
   jalankan `bank`, `slip`, atau `mailer send`; batch yang sudah dibuat di-`cancel` (pola 4.5). Periode GoApps 202701
   dibiarkan APPROVED/tidak dipakai bayar (reopen untuk run ulang bila perlu, D-68 tidak mengubah ini); hasil recon salinan menjadi bahan task selisih.
   Catat keputusan + tanggal di ACCEPTANCE L.4 (agregat, tanpa NIK), buat task selisih `T028jN`, go-live geser ke 202702
   (ulangi bagian 5 dengan `yymm` 202702).

## 6. Sync master karyawan bulanan (`sync hris-emp`, D-109, sesudah go-live)

Sumber identitas karyawan = `MGTHRIS.HM_EMP_DATA` (D-109). Kolom payroll (level, status pajak, sub-akun Orion, komponen,
dept/section, `pe_sts_payroll`) tidak diubah sync. Default CLI dry-run; laporan JSON berisi NIK (PII di-mask), jadi simpan
hanya di `/out` Job lalu serahkan ke HR dan hapus. **Jangan** dikomit atau ditempel ke tiket.

**Prasyarat (sekali per instance Oracle):**
- Delta grant `scripts/oracle/11_sysdba_grant_sync_delta.sql` sudah dijalankan SYSDBA di instance **production**
  `mgtoradb-scan.mutugading.com:1521/althara` (S5: `HM_EMP_DATA`, `HM_DIVISION`, `HM_BANK`). Cek sebagai `PAYROLL_SYNC_RO`:
  `SELECT COUNT(*) FROM mgthris.hm_bank;` harus jalan (bukan ORA-00942).
- **`PAYROLL_SYNC_ORACLE_HOST` harus menunjuk host production** (`mgtoradb-scan.mutugading.com`, sama dengan instance tempat
  delta 11 dijalankan). Temuan T184: `.env` dev menunjuk `192.168.0.7` (instance ALTHARA di server `mgtracdb`), yang tidak punya
  grant `HM_BANK`; gejalanya ORA-00942 pada `HM_BANK` padahal `HM_EMP_DATA` terbaca. Cek isi `payroll-oracle-sync-secret`
  (`HOST`/`SERVICE`) sebelum Job jalan.
- Kunci PII Job = kunci production (`payroll-pii-secret`). Kunci salah → `sqlstate 39000` saat membaca `pyr_employee`.

**Jadwal:** setiap bulan **sebelum hitung run** (sebelum `att`/`snapshot` periode itu), sesudah HR menutup mutasi karyawan
bulan berjalan di HRIS. Karyawan baru menjadi draft `pe_sts_payroll`=1 (D-109 (6)); HR melengkapi level/status pajak dan
mengaktifkan lewat UI sebelum run dihitung. KTP/NPWP draft yang di HRIS terenkripsi (`ENCRYPTED_HRIS` dengan `emp_id` 0)
tetap kosong: HR mengisinya lewat UI sebelum aktivasi.

**CronJob dry-run otomatis (T190, D-112 (2)):** infra `services/payroll-service/overlays/<env>/jobs/cronjobs`
(`payroll-hris-emp-dryrun`, repo infra `feat/payroll-deploy`). Jadwal: **tanggal 25 setiap bulan 06:00 Asia/Jakarta**
(`concurrencyPolicy: Forbid`, `activeDeadlineSeconds` 30 menit); ubah `spec.schedule` di base kalau HR menutup mutasi pada tanggal lain.
Isinya hanya `hris-emp -company 1` **tanpa `-apply`**; `-apply` tetap manual (langkah 3). Satu CronJob per company: salin
manifest dan ubah nama + `-company` kalau company kedua go-live. Staging dibuat `suspend: true` sampai go-live
(`kubectl -n goapps-staging patch cronjob payroll-hris-emp-dryrun -p '{"spec":{"suspend":false}}'`). Terapkan manual (tidak lewat ArgoCD):
`kustomize build services/payroll-service/overlays/<env>/jobs/cronjobs | sed "s|IMAGE_TAG|<tag>|" | kubectl apply -f -`.
Secret Oracle `payroll-oracle-sync-secret` harus menunjuk `mgtoradb-scan` (lihat prasyarat). Berkas `-out` hanya di emptyDir dan
hilang bersama pod; **hasil dibaca di layar laporan sync (T189, izin `payroll.employee.sync.view`) atau tabel
`pyr_emp_sync_run`/`pyr_emp_sync_item` (T187)**, bukan dari pod. Run gagal: `kubectl -n <ns> logs job/<nama>`; stdout hanya hitungan.
Cek: `kubectl -n <ns> get cronjob payroll-hris-emp-dryrun` (LAST SCHEDULE) dan baris run terbaru di layar.

**Retensi riwayat (T191):** `pyr_emp_sync_run`/`_item` append-only dan CronJob menimbunnya tiap bulan. Hapus yang lebih tua dari 24 bulan
(item ikut lewat cascade) dengan `sync prune-emp-sync -dsn <payroll_etl dsn> [-keep-months 24]` (default dry-run: hanya menghitung;
tambah `-apply` untuk menghapus). Delete lewat fungsi `fn_purge_emp_sync_run` (SECURITY DEFINER, minimal 30 hari); role ETL/app tetap tanpa DELETE.
Jalankan manual sesekali (mis. tiap kuartal); tidak perlu CronJob.

**Purge salinan PDF slip (T212, D-116 (6), D-118):** hanya relevan bila `PAYROLL_SLIP_RETAIN_PDF` aktif; salinan di `pyr_slip_pdf`
disimpan 90 hari (`psf_expires_at`) lalu tidak dipakai lagi, tetapi barisnya baru hilang lewat purge. Hapus yang kedaluwarsa dengan
`sync prune-slip-pdf -dsn <payroll_etl dsn> -company <CID> [-apply]` (default dry-run: hanya menghitung; `-apply` menghapus dan menulis
satu baris audit `ETL_PURGE_SLIP_PDF` berisi company, batas waktu, dan jumlah, tanpa NIK). Delete lewat `fn_purge_slip_pdf`
(SECURITY DEFINER; EXECUTE hanya `payroll_etl`), role app/ETL tetap tanpa DELETE di tabelnya. Satu company per panggilan. Jadwal: manual
sesudah tiap siklus slip (mis. bulanan, sebelum rotasi PII supaya ciphertext lama tidak ikut dirotasi); CronJob menyusul di infra, bukan
bagian task ini. **Salinan basi karena fingerprint berbeda (D-118; mis. tanggal lahir/kebijakan password dikoreksi HR) tidak dihapus
purge**: salinan itu tetap ada sampai `psf_expires_at`, dan selama itu slip NIK tersebut dirender ulang setiap kali diunduh atau dikirim ulang
(salinan lama tidak dipakai, salinan baru tidak disimpan karena baris untuk (company, run, NIK) masih ada). Tidak ada tindakan yang
diperlukan selain menunggu kedaluwarsa atau menjalankan purge sesudah itu.

**Backfill `pe_ktp_hash` (T193, D-108 (2)(a); sekali, sesudah migrasi 20261218011155 di production F2):** kolom `pe_ktp_hash` (kunci YTD cadangan)
kosong untuk semua karyawan lama sampai diisi. Jalankan SEKALI, **sebelum ETL/`hris-emp` pertama dan sebelum `rotate-pii` pertama**
sesudah migrasi, dengan kunci production (`PAYROLL_PII_KEY`, `PAYROLL_PII_HMAC_KEY`):
```sh
["backfill-ktp-hash","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>"]            # dry-run: hanya hitung
["backfill-ktp-hash","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-apply"]    # tulis, per batch 500 baris
```
Keluaran hanya hitungan (karyawan ber-KTP, akan diisi, sudah terisi, KTP tidak valid, tidak terbaca, hash tidak cocok). Dekripsi lalu
aturan `CleanKTP` (16 digit, bukan satu digit berulang) lalu HMAC; KTP tidak valid tetap NULL. Idempoten (run kedua mengisi 0) dan satu baris
audit `ETL_BACKFILL_KTP_HASH` per run berisi jumlah saja. Backfill **tidak** menaikkan `pe_version` dan tidak mengubah `updated_by`.
`-apply` ditolak sebelum menulis apa pun bila ada ciphertext tidak terbaca atau hash yang sudah ada tidak cocok (hampir pasti kunci salah);
perbaiki kunci, jangan paksa. Periode CLOSED tidak terkait (yang berubah master karyawan, bukan run).
- **ETag UI basi sekali:** ETL pertama sesudah migrasi 20261218011155 mengisi `pe_ktp_hash` (dari NULL) dan menaikkan `pe_version` baris yang hash KTP-nya
  berubah, sehingga ETag yang sedang dipegang UI basi sekali (412 pada simpan; muat ulang). Menjalankan backfill lebih dulu mencegahnya: ETL
  lalu melihat hash sudah sama dan tidak menaikkan versi.
- **`rotate-pii` abort** bila `pe_ktp_hash` terisi tetapi `pe_ktp_enc` NULL (hash tanpa KTP; tidak bisa diverifikasi). Backfill melaporkan
  jumlahnya sebagai "hash tanpa KTP"; selesaikan (kosongkan hash atau isi KTP lewat UI) sebelum rotasi kunci. Karena itu backfill dijalankan sebelum rotasi.

**Backfill `pe_npwp_kind` (T248, D-134 (1); sekali, sesudah migrasi 20270101044646 di production F2, sesudah backfill KTP):** migrasi hanya
mengisi `16` bila hash NPWP = hash KTP; sisanya NULL (diperlakukan NPWP 16 digit, jadi NPWP 15 digit lama + NPWP16=KTP baru dihitung dua
NPWP 16 digit: subjek dipecah per penempatan, warning `YTD_ID_CONFLICT`, A1 CEK TAX, D-134 (5), sampai diisi). `check_ready.sql` baris
`npwp_kind` FAIL selama masih ada hash NPWP tanpa jenis. Jalankan dengan kunci production, sebelum run Desember/A1 memakai F2:
```sh
["backfill-npwp-kind","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>"]            # dry-run: hanya hitung
["backfill-npwp-kind","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-apply"]    # tulis, satu transaksi
["backfill-npwp-kind","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-apply","-skip-bad"]  # tulis yang valid saja, exit ≠ 0
```
Keluaran hanya hitungan (ber-hash NPWP, akan diisi 15/16, sudah terisi, bukan 15/16 digit, tidak terbaca, tidak cocok). `-apply` ditolak
sebelum menulis bila ada ciphertext tidak terbaca atau HMAC(NPWP) ≠ hash tersimpan (kunci salah); `-skip-bad` (hanya bila kunci sudah
dipastikan benar dan sisanya data rusak per baris) menulis baris valid, melaporkan jumlah yang dilewati, dan tetap keluar ≠ 0. Idempoten, satu baris audit
`ETL_BACKFILL_NPWP_KIND`, `pe_version` tidak naik. ETL/master/`hris-emp`/`rotate-pii` mengisi kolom ini sendiri sesudahnya.

**Urutan:**
1. Dry-run per divisi (Job `payroll-sync`, pola 2.3):
   ```sh
   ["hris-emp","-dsn","$(PAYROLL_ETL_DSN)","-company","<CID>","-division","SOLO","-out","/out/hris_emp_<YYMM>_SOLO.json"]
   ```
   stdout hanya hitungan per kategori; simpan log.
2. Tinjau laporan bersama HR (kategori di `empsync/plan.go`): `STATUS_DIFF` (HRIS ≠ payroll, tidak diubah sync; HR yang memutuskan
   lewat UI), `NO_HRIS_PAIR`, `NIK_DUP_HRIS`/`SYSID_DUP_HRIS` (perbaiki di HRIS), `VALUE_DIFF` (NPWP/KTP/rekening beda, tidak
   ditimpa; nama bank dibandingkan lewat kode `HM_BANK.HMB_SYS_ID` dengan alias "BANK <nama>", D-111), `INVALID_HRIS`,
   `ENCRYPTED_HRIS` (KTP/NPWP HRIS terenkripsi: tidak diisi dan tidak dibandingkan, hanya dihitung, D-111; KTP/NPWP payroll
   tetap salinan legacy D-109 (3)), `RESIGN_CLEARED`, dan
   **`NIK_CHANGE_HELD`**: perubahan NIK HRIS **tidak** diterapkan (D-110 ACCEPTED: `sync hris-emp` tidak mengubah `pe_nik`, NIK masih bagian kunci `pyr_employee`
   dan komponen); kolom lain karyawan itu tetap disinkron. Perubahan NIK ditangani saat cutover NIK HRIS fase 3 (D-110).
   Operator: catat NIK lama → NIK baru dari laporan; tidak ada tindakan di payroll sampai cutover (D-110).
3. `-apply` hanya sesudah tinjauan disetujui, per divisi, dengan argumen yang sama + `"-apply"`. `-max-update` (default 50)
   membatasi karyawan diubah+dibuat; lebih → gagal + rollback. Sync **pertama** mengisi `pe_hris_sys_id` semua karyawan
   (dry-run T184: ±2.900 update), jadi naikkan `-max-update` sesuai hitungan dry-run langkah 1, hanya untuk run pertama.
4. Ulangi dry-run: kategori perubahan harus 0 (kecuali yang memang hanya dilaporkan). Audit `ETL_HRIS_EMP_UPDATE|CREATE`
   di `pyr_audit_log`.

Dept/section **tidak** dibandingkan: kode HRIS (`HMDEP`/`HMSEC`) dan kode GL payroll beda sistem dan belum ada peta kodenya
(D-111), jadi dept/section tidak disinkron.

Acuan dry-run T186 (prod vs DB dev, company 3): `ENCRYPTED_HRIS` ±2.900 (KTP+NPWP), `VALUE_DIFF` hanya rekening/nama rekening
(satuan), `INVALID_HRIS` hanya baris HRIS tanpa SYS_ID/NIK, tidak ada `DEPT_CHANGED`/`SECTION_CHANGED`. Angka jauh berbeda
(mis. `VALUE_DIFF` bank ratusan, atau KTP/NPWP muncul di `INVALID_HRIS` ratusan) → berhenti, cek format HRIS sebelum `-apply`.

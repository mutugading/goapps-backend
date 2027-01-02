# Payroll — runbook rotasi kunci PII (T094/T094a, D-75)

Merotasi `PAYROLL_PII_KEY` (enkripsi pgcrypto NPWP/KTP/rekening/NPWP company) dan, opsional, `PAYROLL_PII_HMAC_KEY` (`pe_npwp_hash`).
Hanya perintah dan placeholder: **tanpa** NIK, nama, nominal, atau nilai kunci. Kunci diambil dari password manager dan diberikan lewat
**env** (bukan argumen: argv terlihat di daftar proses dan riwayat shell). Rotasi = satu transaksi di koneksi **owner**; tidak ada
fallback dua kunci (D-75 (1)), jadi semua pemakai kunci harus berhenti selama jendela rotasi.

Placeholder: `<ENV>` (staging|production), `<NS>` (namespace), `<TAG>` (tag image payroll).
Kolom yang dirotasi: `pyr_employee.pe_npwp_enc/pe_ktp_enc/pe_bank_acnt_enc`, `pyr_company.pco_npwp_enc`, `pyr_slip_pdf.psf_pdf` (salinan PDF slip
`retain_pdf`, varian `pgp_sym_encrypt_bytea`, T211/D-116 (6)); `pe_npwp_hash` dihitung ulang bila HMAC dirotasi;
`pyr_idempotency_key` dikosongkan (ciphertext respons lama tidak terbaca kunci baru).
**`psf_pdf` dengan kunci salah = unduhan/kirim slip gagal keras** (tidak ada fallback render ulang): bila `PAYROLL_SLIP_RETAIN_PDF=true`, salinan yang
belum dirotasi membuat `ExportReport` PAYSLIP dan `mailer send` error ("Wrong key or corrupt data") untuk run itu. Karena itu `psf_pdf` ikut dirotasi
di transaksi yang sama, dan `verify-pii` harus melaporkan `psf_pdf gagal=0` sebelum service dinyalakan.

## 0. Prasyarat

- Jendela perawatan disepakati. Rotasi pertama dicoba di **staging** (data sintetis/gladi) sebelum production.
- Koneksi **owner** (`payroll_owner`/`payroll_migrator`, `PAYROLL_OWNER_DSN`). `payroll_etl`/`payroll_app` tidak cukup: tanpa hak
  `UPDATE pyr_company`/`pyr_idempotency_key`, dan RLS menyembunyikan baris. `verify-pii` juga wajib owner: koneksi non-owner
  melapor `Partial` dan exit != 0 (bukan bukti apa pun).
- Matikan logging parameter di Postgres sebelum rotasi: `log_statement=all` dan `log_min_duration_statement` mencetak nilai bind
  (kunci) ke log server; DSN dengan `default_query_exec_mode=simple_protocol` menaruh kunci di teks SQL. Periksa `SHOW log_statement;
  SHOW log_min_duration_statement;` dan DSN; ubah dulu bila perlu (dan kembalikan sesudahnya).
- Kunci baru: enkripsi **dan** HMAC masing-masing >= 32 byte acak (mis. `openssl rand -base64 48`), bukan nilai contoh, dan
  **kunci enkripsi baru != kunci HMAC aktif** (di luar development). Simpan di password manager sebelum dipakai; kunci lama jangan dimusnahkan dulu.
- `APP_ENV` di shell operator sama dengan lingkungan target (`production`/`staging`): CLI meneruskannya ke aturan kunci
  (`config.ValidatePIIKey`); kosong/tidak di-set di luar development = aturan ketat.

## 1. Hentikan semua pemakai kunci

Semua proses yang membaca `PAYROLL_PII_KEY`/HMAC harus berhenti (kalau tidak, mereka menulis/membaca dengan kunci lama di tengah rotasi):

```sh
kubectl -n <NS> scale deploy/payroll-service --replicas=0
kubectl -n <NS> patch cronjob <nama-cronjob-sync|report|mailer> -p '{"spec":{"suspend":true}}'   # tiap CronJob payroll-sync/report/mailer
kubectl -n <NS> get jobs,pods | grep payroll   # pastikan tidak ada Job sync/report/mailer yang berjalan; tunggu selesai atau hapus
```

Backup sebelum menyentuh data: `pg_dump -Fc` DB `payroll` ke tempat aman (rollback = restore ini, lihat 6).

## 2. Dry-run

Env (nilai dari password manager, jangan diketik di berkas/riwayat):

```sh
export PAYROLL_OWNER_DSN=...   PAYROLL_PII_KEY_OLD=...   PAYROLL_PII_KEY_NEW=...
export PAYROLL_PII_HMAC_KEY_OLD=...   PAYROLL_PII_HMAC_KEY_NEW=...   # hanya bila HMAC ikut dirotasi (keduanya atau tidak sama sekali)
payroll-sync rotate-pii            # default dry-run: semua dijalankan dan diverifikasi, lalu rollback
```

Keluaran hanya jumlah per kolom. Syarat lanjut: `gagal=0` di semua kolom, `kunci lama masih terbaca=0`. Gagal dekripsi kunci lama
(error menyebut nama kolom + jumlah) = `PAYROLL_PII_KEY_OLD` salah atau ada data korup: **berhenti**, jangan `-apply`.
Dry-run tidak menulis audit. Flag `-actor <nama>` (maks 64 karakter) mengisi aktor audit; default `rotate-pii`.

## 3. Terapkan

```sh
payroll-sync rotate-pii -apply -actor <nama-operator>
```

Satu transaksi (lock tabel, timeout 30 detik): semua ciphertext dibaca dengan kunci lama, ditulis ulang dengan kunci baru, hash NPWP
dihitung ulang (bila HMAC dirotasi), `pyr_idempotency_key` dikosongkan, diverifikasi, lalu satu audit `PII_KEY_ROTATE` per company
ber-ciphertext. Gagal di mana pun = rollback penuh, data tetap kunci lama.

- `idempotency_deleted_total` di audit adalah angka **global** yang diulang per baris audit: jangan dijumlah antar baris.
- **Commit gagal / koneksi putus (status ambigu)**: jangan ulangi `-apply` dulu. Jalankan `verify-pii` dengan kunci **lama dan baru**
  (langkah 4, dua kali). Yang lolos menunjukkan kunci yang sedang berlaku di data; baru sesudah itu putuskan ulang `-apply` atau lanjut.

## 4. Verifikasi dengan kunci baru

```sh
export PAYROLL_PII_KEY=<kunci enkripsi baru> PAYROLL_PII_HMAC_KEY=<kunci HMAC baru atau yang aktif>
payroll-sync verify-pii            # baca saja, koneksi owner (PAYROLL_OWNER_DSN); tanpa HMAC dicek: kosongkan PAYROLL_PII_HMAC_KEY
```

Wajib `verify-pii: OK` (exit 0). Exit != 0 berarti ada ciphertext tak terbaca atau hash tidak cocok, atau koneksi bukan owner (`Partial`).
Opsional: `verify-pii` dengan kunci **lama** harus gagal di semua kolom ber-ciphertext (bukti kunci lama tak lagi dipakai).

## 5. Ganti secret, nyalakan, uji

1. Ubah secret `PAYROLL_PII_KEY` (+ `PAYROLL_PII_HMAC_KEY` bila dirotasi) per lingkungan di secret store/cluster, untuk Deployment **dan** semua Job/CronJob
   sync/report/mailer.
2. `kubectl -n <NS> scale deploy/payroll-service --replicas=<N>`; lepas suspend CronJob.
3. `verify-pii` sekali lagi (kunci aktif yang baru) dan satu `payroll-sync employees ... ` (dry atau normal sesuai `-dir` terbaru) untuk membuktikan
   ETL membaca/menulis dengan kunci baru. Cek UI: tampilan karyawan (NPWP/rekening ter-mask) dan satu unduhan slip.
4. Dampak yang diketahui: cache idempotency 24 jam hilang, sehingga request yang di-retry klien dalam jendela itu diproses ulang.
5. Setelah verifikasi lolos dan satu siklus normal berjalan: musnahkan kunci lama dari password manager dan semua tempat penyimpanan. Pulihkan
   `log_statement`/`log_min_duration_statement` yang tadi dimatikan sesuai standar lingkungan.

## 6. Rollback

- Sebelum `-apply` atau `-apply` gagal: tidak ada perubahan; nyalakan service dengan secret lama.
- Sesudah `-apply` berhasil tetapi bermasalah: restore backup `pg_dump -Fc` (langkah 1) **dan** pakai secret lama. Jangan mencampur
  data kunci baru dengan secret lama (atau sebaliknya): tidak ada fallback dua kunci (D-75 (1)).
- Status ambigu: lihat catatan di langkah 3.

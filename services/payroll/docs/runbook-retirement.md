# Payroll — runbook penghapusan data gaji Oracle legacy (08§7, G3)

Bahan T084 untuk T085–T087 (D-88 (5)). **Langkah 1 dan seterusnya tidak dapat dibatalkan.** Tidak ada langkah di berkas ini
yang dijalankan otomatis, lewat `/batch`, cron, atau pipeline. Hanya perintah dan placeholder: tanpa NIK, nominal, atau password.

Placeholder: `<DB>` (DB_NAME Oracle production), `<ARSIP>` (folder spool arsip T085 berisi `TABLES.lst` + `MANIFEST.json`),
`<OUT>` (folder kerja kosong baru), `<CID>` (company id MGT di `payroll_db`), `<TGL>` (YYYYMMDD).

## Skrip (`services/payroll/scripts/oracle/`)

| Berkas | Isi | Mengubah Oracle? |
|---|---|---|
| `retire_00_scope.sql` | cakupan bersama: owner `MGTDAT`, tabel `^MGT_(PAYROLL\|THR)_` (sama dengan arsip T082, termasuk junk 08§3), kode PRC/FNC/TRG payroll 08§4, `keep_re` (tabel dipertahankan, default tidak ada) | tidak (DEFINE saja) |
| `retire_00_names.sql` | saringan nama katalog: semua nama yang bisa ditulis (owner, tabel, kolom, grantee, synonym, perujuk, recyclebin, ...) wajib `^[A-Z0-9_$#]+$`; selain itu ditulis hanya sebagai `X\|NAMA-ANEH\|<jenis>\|hex=` di `NAMES.lst` dan check/generate berhenti sebelum menulis apa pun | tidak (SELECT saja) |
| `retire_00_extdep.sql` | rujukan dari luar cakupan (dependensi, lewat synonym, FK masuk, teks `DBA_SOURCE`, job); dipakai check (bagian C) **dan** generate (`EXTDEP.lst`) | tidak (SELECT saja) |
| `retire_00_tables.sql` | kelas tiap tabel (DROP / HELD:KEEP\|FDA\|MVIEW\|EXTERNAL / SECONDARY) + jumlah baris + sidik isi (`ORA_HASH` per baris, dijumlah); dipakai check (`FINGERPRINT.lst`) dan generate (cek isi + DROP di `retire_03_drop.sql`) | tidak (SELECT dinamis, menulis teks) |
| `retire_01_check.sql` | laporan A–G + `Z\|SUMMARY`, `FINGERPRINT.lst` | tidak (SELECT saja) |
| `retire_02_generate.sql` | menulis TEKS `retire_02_revoke.sql` (T086) dan `retire_03_drop.sql` (T087) + `RETIRE_TABLES.lst`, `EXTDEP.lst` | tidak (SELECT saja) |
| `retire.sh` | `check` / `generate` / `verify`: kredensial lewat stdin, folder keluaran kosong, menetapkan BERSIH, mencocokkan dengan arsip dan baseline, whitelist baris + `sha256sum -c` | tidak (`verify` tanpa Oracle) |
| `retire_test.sh` | tes bash `retire.sh` dengan sqlplus palsu (`testdata/fake_sqlplus`, `testdata/simulate.sh`); wajib hijau sebelum T085–T087. Dependensi: bash, `python3`, `jq`, gawk, `setsid` (util-linux), GNU coreutils | tidak (tanpa Oracle) |

`retire_02_revoke.sql` dan `retire_03_drop.sql` adalah **keluaran**, bukan berkas repo, dan `retire.sh` tidak pernah
menjalankannya. Keduanya diawali header `DIJALANKAN DBA SETELAH SIGN-OFF 3.8, JANGAN DI-BATCH`, berhenti di error pertama,
menolak DB selain `<DB>` (DB_NAME + DB_UNIQUE_NAME + DBID), dan meminta frasa konfirmasi (`REVOKE-PAYROLL-<DB>` /
`DROP-PAYROLL-<DB>`); jawaban kosong, EOF, atau lain dari frasa = berhenti tanpa menjalankan apa pun.

```sh
set -a; . ./.env; set +a      # ORACLE_HOST ORACLE_PORT ORACLE_SERVICE RETIRE_USERNAME (akun DBA); RETIRE_PASSWORD sebaiknya TIDAK di .env
S=services/payroll/scripts/oracle
bash $S/retire_test.sh                                                              # wajib "SEMUA LULUS" (tanpa Oracle)
$S/retire.sh check    <OUT>/check-<TGL> <ARSIP>/MANIFEST.json                       # 0 = BERSIH + baris = arsip, tulis CHECK.OK
$S/retire.sh generate <OUT>/gen-<TGL>   <OUT>/check-<TGL> <ARSIP>/TABLES.lst      # 0 = siap; 1 = berkas *.DITOLAK
$S/retire.sh verify   <OUT>/gen-<TGL>    <OUT>/check-<TGL>                          # 0 = sha256sum -c + whitelist + semantik
```
Dependensi mesin operator: bash, gawk (`awk` = GNU awk: `match` 3 argumen, `mktime`), `jq`, GNU coreutils (`sha256sum`,
`stat`, `date`, `touch`); tes juga `python3` dan `setsid`. `RETIRE_DB_TZ` (opsional) = zona `SYSDATE` server Oracle bila beda
dari zona mesin operator (mis. `Asia/Jakarta`): `@TS@` di berkas keluaran dibaca dalam zona itu.
Password: bila `RETIRE_PASSWORD` kosong, `retire.sh` memintanya di terminal tanpa gema. Nilai yang diekspor (`set -a; . .env`)
terbaca di `/proc/<pid>/environ` oleh uid yang sama/root selama proses hidup; `retire.sh` meng-unset-nya sebelum menjalankan
sqlplus (password hanya lewat stdin), tetapi proses shell operator yang mengekspornya tetap memuatnya: pakai prompt, atau
`unset RETIRE_PASSWORD` sesudah selesai. Password berisi `"` atau karakter kontrol (LF, CR, TAB, ...) ditolak sebelum baris
`connect` (exit 2): karakter itu bisa mengubah atau menambah perintah sqlplus. (Wallet Oracle / `/@alias` tidak dipakai: butuh konfigurasi sqlnet di mesin operator.)

`check` exit 1 bila ada baris `C|...|keep=N` (rujukan dari luar cakupan), jumlah baris ≠ `MANIFEST.json`, atau salah satu daftar
pembanding kosong; `TABLES.lst` di sebelah `MANIFEST.json` wajib ada dan sha256-nya = `tables_lst_sha256` manifest. Lulus =
`TABLES.lst` disalin ke folder check dan `CHECK.OK` berisi `dbid` + sha256 `MANIFEST.json`, `TABLES.lst`, `FINGERPRINT.lst`,
`retire_01_check.txt` (format T084d; folder check T084c tanpa `check_sha256` = check ulang). `generate` dan `verify`
mewajibkan folder check yang lulus dan memverifikasi sha256 itu (`generate` juga `MANIFEST.json` dari folder `TABLES.lst`
yang diberikan) dan DBID yang sama; `generate` menolak keluarannya bila rujukan luar muncul lagi atau daftar tabel ≠
`TABLES.lst` arsip. Berkas
keluaran yang hilang (`DONE.LST`, `EXTDEP.lst`, `FINGERPRINT.lst`, ...) = berhenti exit 2, bukan dianggap "tidak ada temuan".
Nama katalog tidak pernah dipercaya: Oracle membolehkan LF, `'` dan `;` di identifier berkutip, yang bisa menyelundupkan
perintah ke berkas keluaran. Dua lapis: `retire_00_names.sql` (sumber, lihat tabel) dan whitelist baris `retire.sh` (saat
`generate` dan `verify`, `LC_ALL=C`): **setiap** baris non-komentar dan non-kosong harus cocok persis dengan template
berurutan (header, `DEFINE revoke_*` + `@RETIRE_REVOKE.DONE`, blok prasyarat dari `DECLARE` sampai `/`, blok sidik isi -20036,
blok FK -20035 dengan daftar `sys.odcivarchar2list`, cek akhir, `SPOOL RETIRE_REVOKE.DONE` + SELECT marker, `EXIT`) atau satu
pola perintah tetap di tempatnya (`REVOKE <HAK> ON "MGTDAT"."<ID>" FROM "<ID>";`, `DROP PUBLIC SYNONYM "<ID>";`,
`DROP TABLE "MGTDAT"."<ID>" CASCADE CONSTRAINTS PURGE;`, `PURGE TABLE "MGTDAT"."BIN$...";`, `<ID>` = `[A-Z0-9_$#]+`). Nama tabel
di blok sidik, kedua daftar FK, dan `DROP TABLE` harus sama dan berurutan sama. Huruf kecil, `HOST`, `@`, `!`, `EXEC`, `BEGIN`
lepas, atau dua perintah dalam satu baris = `BADCMD.lst` dan kedua berkas `.DITOLAK`.
**Semantik (T084d)**, sesudah bentuk baris lulus, terhadap folder check: nama tabel di REVOKE/sidik/FK/`DROP TABLE` cocok
`tbl_re` (REVOKE: `tbl_re`/`code_re`) dan tidak cocok `keep_re`; tabel `DROP`/daftar FK ada di `TABLES.lst` folder check;
(grantee, hak, objek) tiap `REVOKE` ada di `B|TABPRIV`/`B|COLPRIV` dan synonym `DROP PUBLIC SYNONYM` ada di `E|PUBLICSYN`
`retire_01_check.txt`, dan tiap `PURGE TABLE` ada di `F|RECYCLEBIN` (type TABLE, nama asal cocok `tbl_re`); REVOKE/DROP/PURGE
dobel ditolak; DBID di semua baris = `dbid` `CHECK.OK`, dan DB_NAME, DB_UNIQUE_NAME, CON_NAME, CON_DBID di semua baris = header
`# retire_01_check` laporan check (`-` hanya sah bila check juga di non-CDB, jadi guard kontainer tidak bisa dimatikan);
`@TS@` sama di semua baris. `generate` mencocokkan `@TS@` dengan jam saat sqlplus jalan (± 10 menit). `verify` hanya mengecek
`@TS@` dalam jendela mtime `SHA256SUMS` (− 2 jam s.d. + 10 menit; salin folder dengan `cp -p`/`rsync -t`): ini menangkap folder
lama/tercampur, bukan pemalsuan, karena mtime bisa diatur siapa pun yang bisa menulis folder. Pengikat nyata berkas ke generate
yang ditinjau = hash `SHA256SUMS` yang dicatat di sign-off 3.8 (langkah 0). `n`/`h` yang **dieksekusi** di tiap blok sidik = komentar `-- FP|` di atasnya = baris
DROP `FINGERPRINT.lst` baseline (tiap baris baseline tepat satu blok; baseline tanpa baris DROP = tolak). Exit awk selain 0,
walau tanpa keluaran, = tolak. Template mengikuti teks SELECT di
`retire_02_generate.sql`/`retire_00_tables.sql`: mengubah salah satunya wajib mengubah `retire.sh` dan `retire_test.sh` juga. `X|NAMA-ANEH` = tinjau manual bersama
IT (hex bisa dibaca dengan `UTL_RAW.CAST_TO_VARCHAR2(HEXTORAW('<hex>'))`); jangan melonggarkan saringan.
Akun `RETIRE_USERNAME` butuh `SELECT_CATALOG_ROLE` (kamus data, `V$DATABASE`, `V$PARAMETER`) dan `SELECT ANY TABLE` atau
SELECT pada tabel MGTDAT (sidik isi).

### Bukti isi Oracle = isi arsip (pilihan yang diambil)

`MANIFEST.json` (T082) mencatat jumlah baris + sha256 berkas `.psv`, bukan sha256 isi Oracle, jadi jumlah baris saja tidak
membuktikan isi tidak berubah sesudah arsip. Pilihan T084: **sidik isi diapit spool arsip**. Di T085, dalam satu jendela:
1. sidik pra-arsip: `retire.sh check <OUT>/fp-pra -no-manifest` (belum ada arsip; jumlah baris tidak dibandingkan, `CHECK.OK`
   tidak ditulis sehingga folder ini tidak pernah bisa menjadi baseline `generate`), yang dipakai hanya
   `<OUT>/fp-pra/FINGERPRINT.lst`;
2. `archive_spool.sh <ARSIP>` (T082) lalu `archive manifest`;
3. `retire.sh check <OUT>/check-arsip <ARSIP>/MANIFEST.json` (wajib exit 0);
4. `diff <OUT>/fp-pra/FINGERPRINT.lst <OUT>/check-arsip/FINGERPRINT.lst` wajib kosong: isi tidak berubah selama spool, jadi
   `check-arsip` = baseline isi arsip. Beda = ada tulisan saat spool; ulangi T085.

Sesudahnya setiap `generate` memakai `<OUT>/check-arsip` sebagai folder check, dan `retire_03_drop.sql` sendiri menghitung
ulang sidik tiap tabel sesaat sebelum DROP. Data berubah di titik mana pun (mis. MGTDAT masih menulis) = ditolak, arsip ulang.
Sidik `ORA_HASH` (32-bit per baris, dijumlah) adalah pendeteksi perubahan, bukan bukti kriptografis; bukti kriptografis isi
arsip tetap sha256 `.psv` + uji restore (T083/T085).

## Syarat (08§7, semua wajib; ACCEPTANCE G3)

| # | Syarat | Bukti | Gerbang |
|---|---|---|---|
| 3.1 | Rule set v2 (D1–D19) aktif, simulasi dampak per divisi, sign-off | B-V2 | G3 |
| 3.2 | Validasi 08§6 lulus 100% **semua** periode, tercatat di `pyr_migration_log` (`VALIDATE:<yymm>:<divisi>:<cek>`) | T081 | syarat 1 |
| 3.3 | Arsip `.psv` terenkripsi GPG AES-256, dua penerima kunci, di storage offline berakses terbatas, **teruji restore** dan checksum cocok | T082, T083, T085 | syarat 3 |
| 3.4 | Minimal 1 periode GoApps CLOSED di production tanpa isu; jalur rollback 08§5 tidak diperlukan lagi | ACCEPTANCE 3.4 | syarat 2 |
| 3.5 | `retire.sh check` = `status=BERSIH` (tidak ada baris C `keep=N`: `DBA_DEPENDENCIES` (= `ALL_DEPENDENCIES`) dari Orion/HRIS/ASMAR, lewat synonym, FK masuk, teks `DBA_SOURCE`, job) dan RDF/Forms lain (bagian G) sudah dialihkan | T084 + laporan check | syarat 4 |
| 3.6 | REVOKE + disable menu, masa tunggu 2 minggu tanpa keluhan | T086 | langkah 1–3 |
| 3.7 | DROP + purge + cek flashback/RMAN, dicatat di `pyr_migration_log` | T087 | langkah 4–6 |
| 3.8 | Sign-off **tertulis** Finance + Supervisor Payroll + IT: sekali sebelum 3.6, **sekali lagi** sebelum 3.7 | dokumen sign-off | 08§7 |

Satu kotak kosong = berhenti. Baris C `keep=N` = alihkan dulu objek/laporan pemakainya (tindakan tim pemilik schema), lalu
`check` ulang. Master tanpa nominal yang memang boleh tetap (mis. HOLIDAY, 08§7 langkah 4) dipertahankan **hanya** lewat
`keep_re` di `retire_00_scope.sql` (perubahan kode yang direview, disetujui Finance + IT di sign-off): tabel `keep_re` tetap
diarsip, grant-nya **tidak** dicabut di T086, tidak di-DROP di T087, dan rujukan ke sana tercatat `keep=Y`.
Tabel lain yang tidak di-DROP otomatis tampil `DITAHAN` di `retire_03_drop.sql` dan bagian D `SPECIAL` check: Flashback Data
Archive (lepas dulu dari FDA, tindakan IT), kontainer materialized view, tabel eksternal; segmen IOT overflow/mapping dan nested
table ikut tabel induknya. Tabel `MGT_PAYROLL_*`/`MGT_THR_*` milik schema selain MGTDAT (bagian A `OTHEROWNER`) di luar cakupan
skrip: tinjau manual bersama IT (salinan data gaji?).

## Urutan eksekusi (08§7 langkah 1–6, sqlplus sebagai DBA, di-log)

**0. Persiapan (T085 selesai dengan baseline `check-arsip`, 3.1–3.5 terisi, sign-off pertama 3.8 ada).**
`retire.sh generate <OUT>/gen-<TGL> <OUT>/check-arsip <ARSIP>/TABLES.lst` (exit 0 = sudah lulus whitelist, semantik, dan
`sha256sum -c SHA256SUMS`), tinjau `retire_01_check.txt`, `retire_02_revoke.sql`, `SHA256SUMS` bersama IT. Simpan laporan check (tanpa data gaji; isinya nama objek dan jumlah) bersama dokumen sign-off.
**Hash `SHA256SUMS` lewat jalur terpisah:** `sha256sum <OUT>/gen-<TGL>/SHA256SUMS` (dan `CHECK.OK` folder check) dicatat
tulisan tangan/di dokumen sign-off 3.8 yang ditandatangani, bukan disalin dari folder yang sama. Sesaat sebelum T086/T087 DBA
menghitung ulang hash `SHA256SUMS` di folder kerjanya dan mencocokkannya dengan angka di sign-off; beda = berhenti. Tanpa ini,
orang yang bisa menulis folder bisa mengganti berkas sekaligus `SHA256SUMS`-nya (`sha256sum -c` dan whitelist tetap lulus).

**1. REVOKE (T086).** DBA menjalankan `retire_02_revoke.sql` hasil generate hari itu. **Langkah wajib** sesaat sebelum
sqlplus, di folder yang sama (berkas bisa berubah antara generate dan eksekusi, mis. saat disalin ke mesin DBA):
```sh
sha256sum <OUT>/gen-<TGL>/SHA256SUMS                       # wajib = hash di sign-off 3.8 (jalur terpisah, langkah 0)
cd <OUT>/gen-<TGL> && sha256sum -c --strict SHA256SUMS     # wajib semua OK; satu FAILED = berhenti, generate ulang
$S/retire.sh verify <OUT>/gen-<TGL> <OUT>/check-arsip      # wajib exit 0 (sha256sum -c + whitelist + semantik)
sqlplus /nolog    # SQL> connect <dba>@//<host>:<port>/<service>   SQL> @retire_02_revoke.sql
```
Isinya: `REVOKE` per grant di `DBA_TAB_PRIVS` (SELECT/DML pada `MGT_PAYROLL_*`/`MGT_THR_*` dan EXECUTE pada PRC/FNC payroll)
untuk user/role aplikasi dan user individual (kecuali tabel `keep_re`), `REVOKE` hak kolom, `DROP PUBLIC SYNONYM` (lokal,
tanpa db_link). Synonym privat dan synonym lewat db_link hanya dicatat. `REVOKE REFERENCES` **tanpa** `CASCADE CONSTRAINTS`:
bila FK schema lain masih memakai hak itu, REVOKE gagal dan skrip berhenti; FK itu dialihkan pemiliknya, tidak dihapus diam-diam.
Akhir berkas: sisa grant = 0 (gagal = error), lalu berkas menulis marker `RETIRE_REVOKE.DONE` (3 baris `DEFINE`: DBID,
CON_DBID atau `-`, SYSDATE saat REVOKE lulus) di folder kerja. **Simpan marker ini** bersama log dan dokumen sign-off; di
langkah 4 marker disalin ke folder kerja T087 (tidak ada lagi ketikan tanggal REVOKE / `ACCEPT tgl_revoke`).
Batas bukti marker (T084b): marker hanya ditulis bila semua REVOKE + cek akhir lulus dan nilainya dari DB, bukan ketikan,
tetapi ia berkas teks biasa: orang yang bisa menulis folder kerja bisa membuatnya sendiri. Marker menahan **kekeliruan**
(DROP sebelum REVOKE, DB lain, < 14 hari), bukan pemalsuan; bukti REVOKE yang sah = log `retire_02_revoke_<TGL>.log` +
baris `RETIRE:REVOKE:<TGL>` di `pyr_migration_log` + sign-off. Cek sisa grant/synonym di prasyarat `retire_03_drop.sql`
tetap dihitung ulang dari katalog saat DROP. Hak sistem `*ANY*` (bagian B `SYSPRIV`) tidak dicabut otomatis: tinjau manual dengan IT.

**2. Disable menu.** Tim Forms/Reports menonaktifkan PAYROLL001, SALATTREKAP, PAYPRINT, LOAN_RECOMENDATION(_ASMEN), dan RDF
payroll (PAYSLIP, SALARY001/003/004/005/011, PPHSLIP01, LOAN_*, THRSLIP, BUKTIPOTONGSLIP; daftar bagian G). Catat tanggal.

**3. Masa tunggu minimal 2 minggu.** Data masih ada, hanya akses dicabut. Pantau keluhan akses (ORA-00942/ORA-01031 di log
aplikasi lain). Ada keluhan sah = alihkan pemakai itu ke GoApps; **jangan** memberi grant baru ke tabel gaji. Tanggal akhir
masa tunggu = tanggal REVOKE + 14 hari, paling cepat. ACCEPTANCE 3.6 diisi sesudah masa tunggu tanpa keluhan.

**4. DROP (T087), sesudah sign-off kedua 3.8.** Generate **ulang** dengan baseline arsip (berkas lama tidak dipakai):
```sh
$S/retire.sh generate <OUT>/gen2-<TGL> <OUT>/check-arsip <ARSIP>/TABLES.lst      # wajib exit 0
cp <OUT>/gen-<TGL-T086>/RETIRE_REVOKE.DONE <OUT>/gen2-<TGL>/                       # marker T086 (langkah 1)
sha256sum <OUT>/gen2-<TGL>/SHA256SUMS                                             # wajib = hash dicatat jalur terpisah (pola langkah 0) sebelum DROP
cd <OUT>/gen2-<TGL> && sha256sum -c --strict SHA256SUMS                            # wajib semua OK
$S/retire.sh verify <OUT>/gen2-<TGL> <OUT>/check-arsip                             # wajib exit 0 (juga format marker)
```
DBA menjalankan `retire_03_drop.sql` dari folder itu (`@RETIRE_REVOKE.DONE` dibaca relatif terhadap folder kerja sqlplus). Sebelum DROP pertama berkas itu memeriksa sendiri, dan berhenti bila salah satu gagal:
DB (nama + unique + DBID), frasa `DROP-PAYROLL-<DB>`, umur berkas ≤ 24 jam sejak generate (lebih = generate ulang,
supaya rujukan luar dan isi tercek ulang), marker `RETIRE_REVOKE.DONE` (ada, format benar, DBID/CON_DBID sama, waktu
REVOKE minimal **14 hari** sebelum SYSDATE; tidak ada = SP2-0310 lalu -20033), sisa grant tabel + kolom (`DBA_TAB_PRIVS` + `DBA_COL_PRIVS`) dan synonym publik pada objek cakupan = 0 (T086 sudah jalan), FK dari luar cakupan = 0, lalu jumlah baris +
sidik isi tiap tabel = saat generate (= baseline arsip). Baru kemudian `DROP TABLE ... CASCADE CONSTRAINTS PURGE` per tabel
kelas DROP (DROP menggantikan TRUNCATE: struktur ikut hilang dan tidak masuk recyclebin; `CASCADE CONSTRAINTS` hanya mengenai
FK antar-tabel DROP karena FK dari luar cakupan dan dari tabel DITAHAN sudah dicek 0, -20035). Baris `DITAHAN` tidak di-DROP.
Objek kode PRC/FNC/TRG payroll menjadi INVALID; menghapusnya bukan bagian 08§7 dan diputuskan terpisah dengan IT.

**5. Purge + jalur pemulihan.** Di berkas yang sama: `PURGE TABLE` per sisa recyclebin tabel cakupan (sisa DROP lama).
**Tidak ada** `PURGE RECYCLEBIN` generik: perintah itu menghapus recyclebin non-payroll milik akun pelaksana. Lalu cek akhir
(tabel tersisa hanya yang DITAHAN, recyclebin cakupan 0, Flashback Data Archive cakupan, `flashback_on`).
Tindakan IT di luar repo (D-88 (6c)), dicentang di sign-off kedua:
- [ ] Flashback Data Archive yang memuat tabel gaji: tidak ada / sudah dilepas dan dipurge (bagian F `FDA`, `FDATABLE`).
- [ ] Flashback database / restore point: tidak ada restore point yang mendahului DROP, atau dihapus sesudah DROP.
- [ ] Undo: tunggu `undo_retention` (bagian F) berlalu sebelum menyatakan data tak terpulihkan lewat flashback query.
- [ ] **Retensi RMAN lama:** backup Oracle historis masih berisi data gaji. IT menetapkan batas retensi (`CONFIGURE RETENTION
      POLICY` / hapus backup lama sesuai kebijakan) atau mengamankan media backup dengan akses setara arsip (2 pemegang kunci).
      Catat keputusan dan tanggal kedaluwarsa backup terakhir yang memuat data gaji.
- [ ] Standby/Data Guard dan salinan DB lain (UAT, clone) yang memuat `MGT_PAYROLL_*`/`MGT_THR_*`: ikut dibersihkan.

**6. Catat di `pyr_migration_log`** (sebagai `payroll_etl`): tanggal, pelaksana, hash arsip, daftar objek. Satu baris per
langkah, `pml_checksum` = sha256 berkas bukti (tanpa data gaji):
```sql
-- REVOKE (T086): checksum = sha256 retire_02_revoke_<TGL>.log; dst_rows = jumlah REVOKE
INSERT INTO payroll.pyr_migration_log (pml_company_id, pml_table, pml_src_rows, pml_dst_rows, pml_checksum, pml_ok)
VALUES (<CID>, 'RETIRE:REVOKE:<TGL>', <N_GRANT>, <N_REVOKE>, '<sha256 log>', true);
-- DROP (T087): checksum = sha256 arsip .gpg (T085); src_rows = tabel di TABLES.lst, dst_rows = tabel di-drop
INSERT INTO payroll.pyr_migration_log (pml_company_id, pml_table, pml_src_rows, pml_dst_rows, pml_checksum, pml_ok)
VALUES (<CID>, 'RETIRE:DROP:<TGL>', <N_TABEL>, <N_DROP>, '<sha256 arsip>', true);
```
Pelaksana, daftar objek (`RETIRE_TABLES.lst`, `SHA256SUMS`), dan log sqlplus disimpan bersama dokumen sign-off; ACCEPTANCE
3.7 merujuk baris `RETIRE:DROP:<TGL>`.

## Batas deteksi rujukan (tinjauan manual bersama IT sebelum 3.5)

`retire_00_extdep.sql` hanya menemukan rujukan yang tercatat di kamus data atau menyebut nama objek utuh. Tidak terdeteksi,
jadi ditinjau manual dan dicentang di sign-off pertama:
- [ ] SQL dinamis dengan nama dirangkai (`'MGT_PAY' || 'ROLL_MAIN'`, nama dari tabel parameter) di `DBA_SOURCE`.
- [ ] Scheduler **programs** dan **chains** (`DBA_SCHEDULER_PROGRAMS.program_action`, `DBA_SCHEDULER_CHAIN_STEPS`): job yang
      memanggil program tidak memuat nama objek di `job_action`.
- [ ] Kode di luar database: Forms/Reports (bagian G), skrip OS/cron, ETL lain, aplikasi yang konek dengan akun MGTDAT sendiri
      (tidak butuh grant, tidak terlihat di bagian B), DB lain lewat db_link ke DB ini.

## Uji di DB uji sebelum T086 (sekali, hasil dicatat di sign-off pertama 3.8)

Skrip belum pernah dijalankan ke Oracle saat ditulis (T084–T084c; `retire_test.sh` memakai sqlplus palsu yang hanya
membaca teks SQL). Sebelum T086 di production, di DB uji/clone (minimal satu non-CDB 11g bila production 11g, dan satu PDB
bila production CDB) dengan beberapa tabel `MGT_PAYROLL_*` tiruan, grant tabel + kolom, synonym publik, satu FK dari schema
lain, satu FK dari tabel DITAHAN, dan satu tabel di recyclebin. Setiap butir dicentang dengan log sqlplus-nya:
- [ ] `retire.sh check` + `generate` + `verify` jalan tanpa galat sintaks (termasuk `DBMS_XMLGEN`/`ORA_HASH`,
      `sys.odcivarchar2list`); `generate` exit 0 dan `BADCMD.lst` kosong pada keluaran Oracle asli (whitelist cocok dengan
      teks yang benar-benar di-spool, termasuk spasi/lebar baris SQL*Plus). Semantik T084d juga lulus pada keluaran asli:
      tiap REVOKE punya baris `B|TABPRIV`/`B|COLPRIV` dan tiap synonym baris `E|PUBLICSYN` di laporan check, dan `@TS@`
      (SYSDATE server) masuk jendela jam operator; zona beda = isi `RETIRE_DB_TZ`, catat nilainya di sign-off.
- [ ] Blok `VARIABLE` + `EXECUTE IMMEDIATE` CON_* (`retire_00_names.sql`) di non-CDB 11g (ORA-02003 ditelan, `con_*` = `-`)
      dan di PDB (CON_NAME/CON_DBID terisi); blok prasyarat keluaran menolak kontainer lain (-20021/-20031).
- [ ] `retire_02_revoke.sql`: jawaban kosong, EOF, salah, dan berisi `'` semuanya berhenti (-20022) tanpa REVOKE; jawaban benar
      mencabut semua grant, cek akhir 0; REVOKE REFERENCES dengan FK luar berhenti (ORA-01981) tanpa menghapus FK.
- [ ] **REVOKE hak kolom:** grantee yang HANYA punya hak kolom (`GRANT UPDATE (kolom) ON ... TO x`, tanpa hak tabel):
      `REVOKE UPDATE ON "MGTDAT"."<T>" FROM "X";` harus sukses dan mencabut hak kolom itu; bila Oracle versi itu memberi
      ORA-01927 (hak tidak diberikan pada tingkat tabel), catat versinya: skrip berhenti di sana dan generate harus diubah
      (task baru) sebelum T086. Hak kolom yang (grantee, hak, tabel)-nya juga punya hak tabel tidak di-REVOKE dua kali.
- [ ] Marker: `RETIRE_REVOKE.DONE` tertulis tepat 3 baris `DEFINE` berkutip (non-CDB `revoke_con_dbid = "-"`, bukan `-`
      telanjang yang menjadi lanjutan baris SQL*Plus) dan dimuat benar oleh `@RETIRE_REVOKE.DONE` di `retire_03_drop.sql`.
- [ ] `retire_03_drop.sql` tanpa `RETIRE_REVOKE.DONE` di folder kerja: SP2-0310 lalu blok prasyarat berhenti -20033 (bukan
      berhenti di `WHENEVER OSERROR`, dan bukan lanjut). Marker DBID lain / < 14 hari / rusak = -20033.
- [ ] `retire_03_drop.sql`: berhenti untuk berkas > 24 jam (-20037), grant/synonym tersisa (-20034), FK dari luar cakupan
      (-20035 prasyarat) dan **FK dari tabel DITAHAN** (F4: tabel `keep_re`/FDA/MV/eksternal yang merujuk tabel DROP; blok
      -20035 kedua dengan daftar `sys.odcivarchar2list`, `CASCADE CONSTRAINTS` tidak boleh menghapus FK itu), dan satu baris
      yang diubah sesudah generate (-20036); lulus semua = DROP berjalan.
- [ ] `sys.odcivarchar2list` dengan **> 999 tabel DROP** (batas ~1000 argumen fungsi; mis. generate dari schema uji berisi
      1.000 tabel kosong): blok -20035 kedua jalan atau gagal sintaks. Gagal = task baru (pecah daftar) sebelum T087; jumlah
      tabel DROP production dicatat di sign-off.
- [ ] **Daftar DROP kosong** (semua tabel cakupan DITAHAN): `odcivarchar2list()` tanpa argumen sah (blok -20035 tidak galat)
      dan berkas tanpa `DROP TABLE` ditolak whitelist (`retire.sh` mewajibkan minimal satu DROP); catat perilakunya.
- [ ] **F7 sidik `TIMESTAMP WITH LOCAL TIME ZONE`:** tabel uji dengan kolom TSLTZ (dan satu `TIMESTAMP WITH TIME ZONE`):
      sidik `check` dari sesi klien `TIME_ZONE` berbeda (mis. `+07:00` dan `+00:00`, `ORA_SDTZ`) harus sama karena `nls_set`
      memasang `TIME_ZONE = '+00:00'` di check/generate dan di blok prasyarat keluaran; lalu blok -20036 di `retire_03_drop.sql`
      lulus dari sesi DBA ber-TZ lain. `TO_CHAR(..., 'SYYYYMMDDHH24MISSFF9')` tanpa `TZR` membuat dua nilai TSTZ yang
      instannya sama tetapi zonanya beda bersidik beda (dan sebaliknya); catat bila ada kolom TSTZ di tabel production.
- [ ] **Wajib (review F5):** `PURGE TABLE "MGTDAT"."BIN$..."` dengan nama recyclebin berkutip dijalankan sekali oleh akun DBA
      pelaksana dan benar menghapus objek dari `DBA_RECYCLEBIN` (sintaks/hak untuk recyclebin milik user lain; D-89).

## Batas

- Jarak REVOKE (langkah 1) ke DROP (langkah 4) **minimal 2 minggu** (D-88 (5)); `retire_03_drop.sql` menolak < 14 hari.
- Satu berkas keluaran = satu langkah = satu sesi DBA; T086 dan T087 tidak pernah digabung atau dijalankan lewat `/batch`.
- Berkas keluaran hanya berlaku untuk `<DB>` dan hari generate-nya; generate ulang bila grant/tabel berubah.

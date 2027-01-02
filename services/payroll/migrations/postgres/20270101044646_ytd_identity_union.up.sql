-- [T248] D-134 (1): identitas pajak = himpunan {NPWP 16 digit, KTP 16 digit, NPWP 15 digit}; union transitif + rantai.
-- * pe_npwp_kind: jenis NPWP di balik pe_npwp_hash (15 = format lama, 16 = NIK/NPWP baru). NPWPHash meng-hash digit saja,
--   jadi 15/16 tidak bisa dibedakan dari hash. Penulis: ETL employees, master Create/UpdateEmployee, sync hris-emp, rotate-pii,
--   backfill `sync backfill-npwp-kind` (dekripsi pe_npwp_enc butuh PAYROLL_PII_KEY, tidak tersedia di migrasi). Di sini hanya
--   baris yang pasti 16 digit diisi: pe_npwp_hash = pe_ktp_hash (KTP hash hanya dari 16 digit). NULL dengan hash terisi =
--   jenis belum diketahui; YTD memperlakukannya sebagai 16 digit (sisi ketat YTD_NPWP_CONFLICT) sampai di-backfill.
-- * fn_ytd_members (signature tetap, grant tetap): anggota subjek per akar = rantai pe_prev_employee_id akar (in_chain, maks
--   depth) lalu ditutup transitif: setiap penempatan company yang berbagi SALAH SATU hash identitas (pe_npwp_hash atau
--   pe_ktp_hash, silang kolom: NPWP 16 digit = KTP) dengan anggota, atau menjadi pe_prev_employee_id anggota. UNION
--   menghentikan rekursi (siklus aman). scoped = setiap anggota juga disaring fn_in_scope (seperti sebelumnya).
--   Konflik (dua NPWP 16 digit atau dua KTP berbeda dalam satu subjek) dihitung pemanggil dari anggota ini (run ytdSQL, A1).
--   fn_ytd_ids_out_of_scope dan fn_ytd_out_of_scope memanggil fungsi ini, jadi ikut berubah tanpa diubah.
ALTER TABLE payroll.pyr_employee ADD COLUMN IF NOT EXISTS pe_npwp_kind smallint;
ALTER TABLE payroll.pyr_employee DROP CONSTRAINT IF EXISTS ck_pe_npwp_kind;
ALTER TABLE payroll.pyr_employee ADD CONSTRAINT ck_pe_npwp_kind
  CHECK (pe_npwp_kind IN (15, 16)); -- dibaca hanya bila pe_npwp_hash terisi
COMMENT ON COLUMN payroll.pyr_employee.pe_npwp_kind IS
  'Jenis NPWP di balik pe_npwp_hash: 15 (lama) / 16 digit (D-134); NULL dengan hash = belum diketahui (diperlakukan 16)';

UPDATE payroll.pyr_employee SET pe_npwp_kind = 16
WHERE pe_npwp_kind IS NULL AND pe_npwp_hash IS NOT NULL AND pe_npwp_hash = pe_ktp_hash;

CREATE OR REPLACE FUNCTION payroll.fn_ytd_members(p_company smallint, p_ids bigint[], p_depth int, p_scoped boolean)
RETURNS TABLE (root_id bigint, m_id bigint, in_chain boolean)
LANGUAGE sql STABLE AS $$
  WITH RECURSIVE chain AS (
    SELECT e.pe_id root, e.pe_id id, e.pe_prev_employee_id prev, 1 depth
    FROM payroll.pyr_employee e WHERE e.pe_id = ANY (p_ids) AND e.pe_company_id = p_company
    UNION ALL
    SELECT c.root, e.pe_id, e.pe_prev_employee_id, c.depth + 1
    FROM chain c JOIN payroll.pyr_employee e ON e.pe_id = c.prev AND e.pe_company_id = p_company
     AND (NOT p_scoped OR payroll.fn_in_scope(e.pe_company_id, e.pe_division))
    WHERE c.depth < p_depth
  ), subj AS (
    SELECT c.root, c.id FROM chain c
    UNION
    SELECT s.root, e.pe_id
    FROM subj s JOIN payroll.pyr_employee x ON x.pe_id = s.id
    JOIN payroll.pyr_employee e ON e.pe_company_id = p_company AND e.pe_id <> x.pe_id
     AND (e.pe_id = x.pe_prev_employee_id
       OR e.pe_npwp_hash IN (x.pe_npwp_hash, x.pe_ktp_hash)
       OR e.pe_ktp_hash IN (x.pe_npwp_hash, x.pe_ktp_hash))
     AND (NOT p_scoped OR payroll.fn_in_scope(e.pe_company_id, e.pe_division))
  )
  SELECT s.root, s.id, EXISTS (SELECT 1 FROM chain c WHERE c.root = s.root AND c.id = s.id) FROM subj s
$$;

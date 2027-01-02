-- [T134] D-98 (6), 11§4.4: layout kolom sheet `upload` (xlsx) dan CSV Orion. Hanya urutan dan teks header yang bisa
-- diubah (field_key tetap 13 kunci, masing-masing tepat sekali; divalidasi aplikasi: GL_LAYOUT_INVALID). Tabel referensi
-- global (tanpa company/division, tanpa RLS; allowlist I20). payroll_app hanya SELECT (deploy/grants.sql); edit oleh DBA.
-- PK dan UNIQUE DEFERRABLE (INITIALLY IMMEDIATE) supaya DBA bisa menukar urutan dalam satu transaksi (SET CONSTRAINTS ALL DEFERRED).
-- Seed = 13 kolom SALARY001 apa adanya, sehingga keluaran tidak berubah.
CREATE TABLE payroll.pyr_gl_export_layout (
  pgl_journal_type varchar(5) NOT NULL CHECK (pgl_journal_type IN ('GAJI','THR','BONUS')),
  pgl_position smallint NOT NULL CHECK (pgl_position BETWEEN 1 AND 13),
  pgl_field_key varchar(10) NOT NULL
    CHECK (pgl_field_key IN ('no','yymm','dept','status','level','cost','main','sub','drcr','desc','fc','rate','lc')),
  pgl_header varchar(100) NOT NULL CHECK (btrim(pgl_header) <> ''),
  PRIMARY KEY (pgl_journal_type, pgl_position) DEFERRABLE INITIALLY IMMEDIATE,
  UNIQUE (pgl_journal_type, pgl_field_key) DEFERRABLE INITIALLY IMMEDIATE
);
INSERT INTO payroll.pyr_gl_export_layout (pgl_journal_type, pgl_position, pgl_field_key, pgl_header) VALUES
  ('GAJI', 1, 'no', 'No.'),
  ('GAJI', 2, 'yymm', 'Processing Month'),
  ('GAJI', 3, 'dept', 'Dept'),
  ('GAJI', 4, 'status', 'Status'),
  ('GAJI', 5, 'level', 'Level Status'),
  ('GAJI', 6, 'cost', 'MGT MB Contract'),
  ('GAJI', 7, 'main', 'Main Account'),
  ('GAJI', 8, 'sub', 'Sub Account'),
  ('GAJI', 9, 'drcr', 'Dr / Cr'),
  ('GAJI', 10, 'desc', 'Description'),
  ('GAJI', 11, 'fc', 'FC Amount'),
  ('GAJI', 12, 'rate', 'Exchange Rate'),
  ('GAJI', 13, 'lc', 'LC Amount');

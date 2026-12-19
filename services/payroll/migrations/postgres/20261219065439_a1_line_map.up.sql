-- [T228] D-124 (3), D-125 (3): peta komponen -> baris formulir 1721-A1 per (company, tahun pajak), data seed (bukan hardcode).
-- * Satu baris per komponen (type + id): tiap komponen masuk tepat satu baris formulir. Tunjangan hanya baris 1..7 dan dijumlah
--   bila baris detailnya masuk bruto (psd_tax = 2, bukan ditanggung perusahaan, bukan id 75; A1-MAP §3). Potongan: baris 10/11
--   (dijumlah tanpa filter flag, seperti YTD.Deduct) atau baris 1..7 dengan tanda -1 (pengurang bruto, mis. P4/P8 bila Tax setuju).
-- * Flag sign-off Tax = kolom pam_signed_off_at/by (D-125 (3)). Company+tahun dianggap disetujui hanya bila SEMUA barisnya
--   punya sign-off; selain itu ekspor berlabel DRAFT. Diisi DBA lewat SQL sesudah Tax menyetujui (MENUNGGU §A5), tanpa RPC.
-- * Seed 2026 untuk company 'MGT' (no-op bila belum ada) dari A1-MAP.md §3: grup R1/R2/R3a-e/R5 (usulan, 78 komponen) + baris 10
--   P14/P18/P22/P23 (rumus engine). Baris TANYA TAX (Q-*, T075, T901, P2, P4/P8, ...) TIDAK di-seed: muncul di kolom
--   "Belum dipetakan" ekspor. pam_group = kode grup A1-MAP (jejak asal), bukan logika.
-- * RLS company-level: payroll_app fn_in_scope(company, NULL), payroll_ro p_ro. grants.sql: payroll_app SELECT saja.
CREATE TABLE IF NOT EXISTS payroll.pyr_a1_line_map (
  pam_company_id    smallint          NOT NULL REFERENCES payroll.pyr_company,
  pam_year          smallint          NOT NULL CHECK (pam_year BETWEEN 2000 AND 2099),
  pam_comp_type     payroll.comp_type NOT NULL,
  pam_comp_id       integer           NOT NULL,
  pam_line          varchar(3)        NOT NULL CHECK (pam_line IN ('1','2','3','4','5','6','7','10','11')),
  pam_sign          smallint          NOT NULL DEFAULT 1 CHECK (pam_sign IN (1, -1)),
  pam_group         varchar(10),
  pam_signed_off_at timestamptz,
  pam_signed_off_by varchar(64),
  created_by        varchar(64)       NOT NULL,
  created_at        timestamptz       NOT NULL DEFAULT now(),
  CONSTRAINT pk_pyr_a1_line_map PRIMARY KEY (pam_company_id, pam_year, pam_comp_type, pam_comp_id),
  CONSTRAINT ck_pam_signoff CHECK ((pam_signed_off_at IS NULL) = (pam_signed_off_by IS NULL)),
  CONSTRAINT ck_pam_line_type CHECK (
    (pam_comp_type = 'Tunjangan' AND pam_line IN ('1','2','3','4','5','6','7') AND pam_sign = 1)
    OR (pam_comp_type = 'Potongan' AND (pam_line IN ('10','11') OR pam_sign = -1)))
);

ALTER TABLE payroll.pyr_a1_line_map ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS p_scope ON payroll.pyr_a1_line_map;
DROP POLICY IF EXISTS p_ro ON payroll.pyr_a1_line_map;
CREATE POLICY p_scope ON payroll.pyr_a1_line_map TO payroll_app
  USING (payroll.fn_in_scope(pam_company_id, NULL)) WITH CHECK (payroll.fn_in_scope(pam_company_id, NULL));
CREATE POLICY p_ro ON payroll.pyr_a1_line_map FOR SELECT TO payroll_ro USING (true);

INSERT INTO payroll.pyr_a1_line_map (pam_company_id, pam_year, pam_comp_type, pam_comp_id, pam_line, pam_group, created_by)
SELECT c.pco_company_id, 2026, v.typ::payroll.comp_type, v.id, v.line, v.grp, 'migration'
FROM payroll.pyr_company c, (VALUES
  ('1','Tunjangan',1,'R1'), ('1','Tunjangan',32,'R1'), ('1','Tunjangan',101,'R1'), ('1','Tunjangan',201,'R1'), ('1','Tunjangan',301,'R1'), ('1','Tunjangan',401,'R1'),
  ('1','Tunjangan',411,'R1'), ('1','Tunjangan',421,'R1'), ('2','Tunjangan',10,'R2'), ('3','Tunjangan',2,'R3a'), ('3','Tunjangan',3,'R3a'), ('3','Tunjangan',4,'R3a'),
  ('3','Tunjangan',5,'R3a'), ('3','Tunjangan',7,'R3a'), ('3','Tunjangan',9,'R3a'), ('3','Tunjangan',43,'R3a'), ('3','Tunjangan',49,'R3a'), ('3','Tunjangan',55,'R3a'),
  ('3','Tunjangan',102,'R3b'), ('3','Tunjangan',103,'R3b'), ('3','Tunjangan',104,'R3b'), ('3','Tunjangan',105,'R3b'), ('3','Tunjangan',107,'R3b'), ('3','Tunjangan',155,'R3b'),
  ('3','Tunjangan',202,'R3b'), ('3','Tunjangan',203,'R3b'), ('3','Tunjangan',204,'R3b'), ('3','Tunjangan',205,'R3b'), ('3','Tunjangan',207,'R3b'), ('3','Tunjangan',255,'R3b'),
  ('3','Tunjangan',402,'R3c'), ('3','Tunjangan',403,'R3c'), ('3','Tunjangan',404,'R3c'), ('3','Tunjangan',405,'R3c'), ('3','Tunjangan',407,'R3c'), ('3','Tunjangan',412,'R3c'),
  ('3','Tunjangan',413,'R3c'), ('3','Tunjangan',414,'R3c'), ('3','Tunjangan',415,'R3c'), ('3','Tunjangan',417,'R3c'), ('3','Tunjangan',422,'R3c'), ('3','Tunjangan',423,'R3c'),
  ('3','Tunjangan',424,'R3c'), ('3','Tunjangan',425,'R3c'), ('3','Tunjangan',427,'R3c'), ('3','Tunjangan',455,'R3c'), ('3','Tunjangan',456,'R3c'), ('3','Tunjangan',457,'R3c'),
  ('3','Tunjangan',6,'R3d'), ('3','Tunjangan',8,'R3d'), ('3','Tunjangan',20,'R3d'), ('3','Tunjangan',21,'R3d'), ('3','Tunjangan',22,'R3d'), ('3','Tunjangan',23,'R3d'),
  ('3','Tunjangan',24,'R3d'), ('3','Tunjangan',25,'R3d'), ('3','Tunjangan',26,'R3d'), ('3','Tunjangan',27,'R3d'), ('3','Tunjangan',28,'R3d'), ('3','Tunjangan',29,'R3d'),
  ('3','Tunjangan',30,'R3d'), ('3','Tunjangan',31,'R3d'), ('3','Tunjangan',37,'R3d'), ('3','Tunjangan',44,'R3d'), ('3','Tunjangan',34,'R3e'), ('3','Tunjangan',35,'R3e'),
  ('3','Tunjangan',36,'R3e'), ('3','Tunjangan',134,'R3e'), ('3','Tunjangan',135,'R3e'), ('3','Tunjangan',136,'R3e'), ('3','Tunjangan',38,'R3e'), ('3','Tunjangan',40,'R3e'),
  ('3','Tunjangan',45,'R3e'), ('5','Tunjangan',11,'R5'), ('5','Tunjangan',12,'R5'), ('5','Tunjangan',15,'R5'), ('5','Tunjangan',19,'R5'), ('5','Tunjangan',46,'R5'),
  ('10','Potongan',14,'P10'), ('10','Potongan',18,'P10'), ('10','Potongan',22,'P10'), ('10','Potongan',23,'P10')
) v(line, typ, id, grp)
WHERE c.pco_code = 'MGT'
ON CONFLICT DO NOTHING;

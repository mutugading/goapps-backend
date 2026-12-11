-- ============================================================================
-- G-99: post-deploy verification of the GAP_ pack (SELECT only: no DDL, no DML)
-- Purpose        : every GAP_ object exists and is VALID, no compile errors, triggers
--                  and constraints ENABLED. Queries marked "EXPECT 0 ROWS" must be empty.
-- Target schema  : MGTDAT (only USER_* dictionary views)
-- Executed by    : DBA / lead connected as MGTDAT. Order: LAST (G-00 -> G-1a -> G-1c -> G-99)
-- Rollback twin  : none (read-only)
-- sqlplus-only   : WHENEVER / SET / PROMPT lines (commented in the DataGrip copy)
-- ============================================================================
WHENEVER SQLERROR EXIT FAILURE ROLLBACK
SET LINESIZE 250 PAGESIZE 500 TRIMSPOOL ON

PROMPT == 1. Pack objects with STATUS. EXPECT 17 rows: 4 TABLE, 1 SEQUENCE, 2 TRIGGER,
PROMPT ==    8 INDEX, 1 PACKAGE, 1 PACKAGE BODY, all VALID
SELECT OBJECT_NAME, OBJECT_TYPE, STATUS, LAST_DDL_TIME
  FROM USER_OBJECTS
 WHERE OBJECT_NAME LIKE 'GAP\_%' ESCAPE '\'
    OR OBJECT_NAME LIKE 'SEQ\_GAP%' ESCAPE '\'
    OR OBJECT_NAME LIKE 'TRG\_GAP%' ESCAPE '\'
    OR OBJECT_NAME LIKE 'PKG\_GAP%' ESCAPE '\'
 ORDER BY OBJECT_TYPE, OBJECT_NAME;

PROMPT == 1b. Object count per type (expect TABLE 4, SEQUENCE 1, TRIGGER 2, INDEX 8,
PROMPT ==     PACKAGE 1, PACKAGE BODY 1 = 17)
SELECT OBJECT_TYPE, COUNT(*) AS N
  FROM USER_OBJECTS
 WHERE OBJECT_NAME IN ('GAP_STD_BATCH','GAP_STD_COST','GAP_ADJ_LOG','GAP_ADJ_HEAD_LOG',
                       'SEQ_GAP_ADJ_LOG','TRG_GAP_BATCH_GUARD','TRG_GAP_COST_GUARD','PKG_GAP_ADJ',
                       'GAP_PK_STD_BATCH','GAP_UQ_GSB_PERIOD_SEQ','GAP_PK_STD_COST','GAP_IX_GSC_KEY',
                       'GAP_PK_ADJ_LOG','GAP_UQ_GAL_BATCH_ADJI','GAP_IX_GAL_BATCH','GAP_PK_ADJ_HEAD_LOG')
 GROUP BY OBJECT_TYPE
 ORDER BY OBJECT_TYPE;

PROMPT == 2. EXPECT 0 ROWS: any pack object not VALID
SELECT OBJECT_NAME, OBJECT_TYPE, STATUS
  FROM USER_OBJECTS
 WHERE STATUS <> 'VALID'
   AND (OBJECT_NAME LIKE 'GAP\_%' ESCAPE '\' OR OBJECT_NAME LIKE 'SEQ\_GAP%' ESCAPE '\'
     OR OBJECT_NAME LIKE 'TRG\_GAP%' ESCAPE '\' OR OBJECT_NAME LIKE 'PKG\_GAP%' ESCAPE '\');

PROMPT == 3. EXPECT 0 ROWS: compile errors of the package / triggers
SELECT NAME, TYPE, LINE, POSITION, TEXT
  FROM USER_ERRORS
 WHERE NAME IN ('PKG_GAP_ADJ','TRG_GAP_BATCH_GUARD','TRG_GAP_COST_GUARD')
 ORDER BY NAME, TYPE, SEQUENCE;

PROMPT == 4. EXPECT 0 ROWS: guard triggers not ENABLED (or missing: see 4b)
SELECT TRIGGER_NAME, TABLE_NAME, STATUS
  FROM USER_TRIGGERS
 WHERE TRIGGER_NAME LIKE 'TRG\_GAP%' ESCAPE '\'
   AND STATUS <> 'ENABLED';
PROMPT == 4b. Triggers (expect 2 rows ENABLED)
SELECT TRIGGER_NAME, TABLE_NAME, TRIGGERING_EVENT, STATUS
  FROM USER_TRIGGERS
 WHERE TRIGGER_NAME IN ('TRG_GAP_BATCH_GUARD','TRG_GAP_COST_GUARD');

PROMPT == 5. EXPECT 0 ROWS: constraints of GAP_ tables not ENABLED / not VALIDATED
SELECT TABLE_NAME, CONSTRAINT_NAME, CONSTRAINT_TYPE, STATUS, VALIDATED
  FROM USER_CONSTRAINTS
 WHERE TABLE_NAME IN ('GAP_STD_BATCH','GAP_STD_COST','GAP_ADJ_LOG','GAP_ADJ_HEAD_LOG')
   AND (STATUS <> 'ENABLED' OR VALIDATED <> 'VALIDATED');
PROMPT == 5b. Named constraints (expect 9 rows; NOT NULL checks have SYS_ names and are not listed)
SELECT TABLE_NAME, CONSTRAINT_NAME, CONSTRAINT_TYPE, STATUS
  FROM USER_CONSTRAINTS
 WHERE TABLE_NAME IN ('GAP_STD_BATCH','GAP_STD_COST','GAP_ADJ_LOG','GAP_ADJ_HEAD_LOG')
   AND CONSTRAINT_NAME LIKE 'GAP\_%' ESCAPE '\'
 ORDER BY TABLE_NAME, CONSTRAINT_NAME;

PROMPT == 5c. EXPECT 0 ROWS: GAP_ indexes not VALID (e.g. UNUSABLE)
SELECT INDEX_NAME, TABLE_NAME, STATUS
  FROM USER_INDEXES
 WHERE INDEX_NAME LIKE 'GAP\_%' ESCAPE '\'
   AND STATUS <> 'VALID';

-- ----------------------------------------------------------------------------
-- 6. Guard tests: INSTRUCTIONS ONLY, NOT EXECUTED by this script. Staging only, with a
--    throwaway batch id; each statement must fail as noted, then ROLLBACK.
--   a) as any user other than MGTDAT: INSERT into MGTDAT.GAP_STD_BATCH -> ORA-20910
--      (or ORA-01031 if that user has no grant).
--   b) as MGTDAT: UPDATE or DELETE a GAP_STD_COST row -> ORA-20911.
--   c) as MGTDAT: INSERT a GAP_STD_COST row whose batch is not PUSHED -> ORA-20912.
-- ----------------------------------------------------------------------------

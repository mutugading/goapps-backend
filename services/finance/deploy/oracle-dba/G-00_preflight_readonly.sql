-- ============================================================================
-- G-00: preflight for the GAP_ pack (SELECT only: no DDL, no DML)
-- Purpose        : (a) legacy objects used by PKG_GAP_ADJ exist and are VALID;
--                  (b) OT_ADJ_ITEM / OT_ADJ_HEAD column widths match the GAP_ tables;
--                  (c) GATE: none of the names the pack creates is already taken.
--                  >>> If query (c) returns ANY row: STOP. Do not run G-1a / G-1c. <<<
-- Target schema  : MGTDAT (only ALL_* / USER_* dictionary views; no DBA_*)
-- Executed by    : DBA / lead connected as MGTDAT. Order: G-00 -> G-1a -> G-1c -> G-99
-- Rollback twin  : none (read-only)
-- sqlplus-only   : WHENEVER / SET / PROMPT lines (commented in the DataGrip copy)
-- ============================================================================
WHENEVER SQLERROR EXIT FAILURE ROLLBACK
SET LINESIZE 250 PAGESIZE 500 TRIMSPOOL ON

PROMPT == (a) Legacy objects (expect 3 rows, STATUS = VALID)
SELECT OWNER, OBJECT_NAME, OBJECT_TYPE, STATUS
  FROM ALL_OBJECTS
 WHERE OWNER = 'MGTDAT'
   AND OBJECT_NAME IN ('OT_ADJ_HEAD','OT_ADJ_ITEM','OM_ITEM')
   AND OBJECT_TYPE = 'TABLE'
 ORDER BY OBJECT_NAME;

PROMPT == (b) Column widths. Expected: ADJI_ITEM_CODE <= 20, ADJI_GRADE_CODE_1 <= 12,
PROMPT ==     ADJI_GRADE_CODE_2 <= 40, ADJI_ITEM_DESC <= 2000, ADJI_FLEX_xx <= 240,
PROMPT ==     ADJH_APPR_UID <= 240, ADJH_APPR_STATUS NUMBER, OM_ITEM.ITEM_NAME <= 240
SELECT TABLE_NAME, COLUMN_NAME, DATA_TYPE, DATA_LENGTH, DATA_PRECISION, DATA_SCALE, NULLABLE
  FROM ALL_TAB_COLUMNS
 WHERE OWNER = 'MGTDAT'
   AND ((TABLE_NAME = 'OT_ADJ_ITEM'
         AND (COLUMN_NAME IN ('ADJI_SYS_ID','ADJI_ADJH_SYS_ID','ADJI_ITEM_CODE','ADJI_GRADE_CODE_1',
                              'ADJI_GRADE_CODE_2','ADJI_ITEM_DESC','ADJI_RATE','ADJI_VAL','ADJI_QTY_BU')
              OR COLUMN_NAME LIKE 'ADJI\_FLEX\_%' ESCAPE '\'))
     OR (TABLE_NAME = 'OT_ADJ_HEAD'
         AND COLUMN_NAME IN ('ADJH_SYS_ID','ADJH_TXN_CODE','ADJH_DT','ADJH_APPR_STATUS','ADJH_APPR_UID',
                             'ADJH_APPR_DT','ADJH_POST_STATUS'))
     OR (TABLE_NAME = 'OM_ITEM' AND COLUMN_NAME IN ('ITEM_CODE','ITEM_NAME')))
 ORDER BY TABLE_NAME, COLUMN_NAME;

PROMPT == (b2) OM_ITEM.ITEM_CODE duplicates. EXPECT 0 ROWS (VALUATE needs one name per item)
SELECT ITEM_CODE, COUNT(*) AS N
  FROM MGTDAT.OM_ITEM
 GROUP BY ITEM_CODE
HAVING COUNT(*) > 1;

PROMPT == (b3) Unposted ADJ items of the period with NULL grade codes: they can never be
PROMPT ==      valuated (GAP_STD_COST grade/shade are NOT NULL) and show up as not_covered.
-- Edit the period literal '202612' (YYYYMM, twice) below before running.
SELECT h.ADJH_TXN_CODE,
       SUM(CASE WHEN i.ADJI_GRADE_CODE_1 IS NULL THEN 1 ELSE 0 END) AS NULL_GRADE_1,
       SUM(CASE WHEN i.ADJI_GRADE_CODE_2 IS NULL THEN 1 ELSE 0 END) AS NULL_GRADE_2,
       COUNT(*) AS ITEMS
  FROM MGTDAT.OT_ADJ_HEAD h JOIN MGTDAT.OT_ADJ_ITEM i ON i.ADJI_ADJH_SYS_ID = h.ADJH_SYS_ID
 WHERE h.ADJH_TXN_CODE IN ('INVADJ','MBINVADJ','MBINVADJRP')
   AND TRUNC(h.ADJH_DT) BETWEEN TO_DATE('202612'||'01','YYYYMMDD')
                            AND LAST_DAY(TO_DATE('202612'||'01','YYYYMMDD'))
   AND h.ADJH_POST_STATUS IS NULL
 GROUP BY h.ADJH_TXN_CODE
 ORDER BY h.ADJH_TXN_CODE;

PROMPT == (c) GATE: names the pack will create. EXPECT 0 ROWS. Any row -> STOP.
SELECT 'OBJECT' AS KIND, OBJECT_NAME AS NAME, OBJECT_TYPE AS DETAIL
  FROM USER_OBJECTS
 WHERE OBJECT_NAME IN ('GAP_STD_BATCH','GAP_STD_COST','GAP_ADJ_LOG','GAP_ADJ_HEAD_LOG',
                       'SEQ_GAP_ADJ_LOG','TRG_GAP_BATCH_GUARD','TRG_GAP_COST_GUARD','PKG_GAP_ADJ',
                       'GAP_PK_STD_BATCH','GAP_UQ_GSB_PERIOD_SEQ','GAP_PK_STD_COST','GAP_IX_GSC_KEY',
                       'GAP_PK_ADJ_LOG','GAP_UQ_GAL_BATCH_ADJI','GAP_IX_GAL_BATCH','GAP_PK_ADJ_HEAD_LOG')
    OR OBJECT_NAME LIKE 'GAP\_%' ESCAPE '\'
    OR OBJECT_NAME LIKE 'SEQ\_GAP%' ESCAPE '\'
    OR OBJECT_NAME LIKE 'TRG\_GAP%' ESCAPE '\'
    OR OBJECT_NAME LIKE 'PKG\_GAP%' ESCAPE '\'
UNION ALL
SELECT 'CONSTRAINT', CONSTRAINT_NAME, TABLE_NAME
  FROM USER_CONSTRAINTS
 WHERE CONSTRAINT_NAME IN ('GAP_PK_STD_BATCH','GAP_UQ_GSB_PERIOD_SEQ','GAP_CK_GSB_STATUS',
                           'GAP_PK_STD_COST','GAP_FK_GSC_BATCH','GAP_CK_GSC_STD',
                           'GAP_PK_ADJ_LOG','GAP_UQ_GAL_BATCH_ADJI','GAP_PK_ADJ_HEAD_LOG')
    OR CONSTRAINT_NAME LIKE 'GAP\_%' ESCAPE '\'
UNION ALL
SELECT 'INDEX', INDEX_NAME, TABLE_NAME
  FROM USER_INDEXES
 WHERE INDEX_NAME IN ('GAP_PK_STD_BATCH','GAP_UQ_GSB_PERIOD_SEQ','GAP_PK_STD_COST','GAP_IX_GSC_KEY',
                      'GAP_PK_ADJ_LOG','GAP_UQ_GAL_BATCH_ADJI','GAP_IX_GAL_BATCH','GAP_PK_ADJ_HEAD_LOG')
    OR INDEX_NAME LIKE 'GAP\_%' ESCAPE '\'
 ORDER BY 1, 2;

PROMPT == (d) Connected user (expect MGTDAT: the guard triggers allow only MGTDAT)
SELECT USER AS CONNECTED_USER FROM DUAL;

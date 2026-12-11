-- ============================================================================
-- G-1a ROLLBACK
-- Purpose        : rollback of G-1a WITHOUT dropping anything (never-drop rule, D10).
--                  The GAP_* tables, SEQ_GAP_ADJ_LOG and all data are KEPT. Only the
--                  two GAP_ guard triggers are disabled (state change on our own
--                  objects). Removing any object later is a separate change-control
--                  decision by the lead/DBA, outside this pack.
-- Target schema  : MGTDAT
-- Executed by    : DBA / lead connected as MGTDAT
-- Prerequisite   : G-1c rollback already run; GoApps writer_mode = disabled
-- Twin of        : G-1a_gap_tables.sql (re-enable = ALTER TRIGGER ... ENABLE)
-- sqlplus-only   : the WHENEVER line below (commented in the DataGrip copy)
-- ============================================================================
WHENEVER SQLERROR EXIT FAILURE ROLLBACK

ALTER TRIGGER MGTDAT.TRG_GAP_BATCH_GUARD DISABLE;
ALTER TRIGGER MGTDAT.TRG_GAP_COST_GUARD DISABLE;

-- Check (expect both DISABLED; tables still present):
SELECT OBJECT_NAME, OBJECT_TYPE, STATUS FROM USER_OBJECTS
 WHERE OBJECT_NAME IN ('GAP_STD_BATCH','GAP_STD_COST','GAP_ADJ_LOG','GAP_ADJ_HEAD_LOG','SEQ_GAP_ADJ_LOG')
 ORDER BY OBJECT_NAME;
SELECT TRIGGER_NAME, STATUS FROM USER_TRIGGERS
 WHERE TRIGGER_NAME IN ('TRG_GAP_BATCH_GUARD','TRG_GAP_COST_GUARD');

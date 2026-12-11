-- ============================================================================
-- G-1c ROLLBACK
-- Purpose        : drop the new package MGTDAT.PKG_GAP_ADJ only (code, holds no data).
--                  Nothing legacy, no table, no sequence, no trigger is touched.
-- Target schema  : MGTDAT
-- Executed by    : DBA / lead connected as MGTDAT
-- Note           : run only if no ADJ valuation still needs RESTORE_ADJ first.
-- Twin of        : G-1c_pkg_gap_adj.sql
-- sqlplus-only   : the WHENEVER line below (commented in the DataGrip copy)
-- ============================================================================
WHENEVER SQLERROR EXIT FAILURE ROLLBACK
BEGIN EXECUTE IMMEDIATE 'DROP PACKAGE MGTDAT.PKG_GAP_ADJ';
EXCEPTION WHEN OTHERS THEN IF SQLCODE != -4043 THEN RAISE; END IF; END;
/

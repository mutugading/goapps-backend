# Oracle DBA script pack

The DBA executes these scripts. GoApps never runs them and never connects to Oracle with them.
Every script has a header (purpose, target schema MGTDAT, executing role, prerequisite, rollback twin) and starts with `WHENEVER SQLERROR EXIT FAILURE ROLLBACK`.

## Order
`00_preflight_readonly.sql` -> `M-ERP-1a_interface_tables.sql` -> `M-ERP-1b_views.sql` -> `M-ERP-1c_pkg_goapps_adj.sql` -> `M-ERP-2_goapps_if_user.sql` -> `99_verify_readonly.sql`

Cutover only (after the above, in this order): `M-ERP-3_operating_agreement.sql` (comments only) -> `M-ERP-4a_backup_ddl.sql <PERIOD>` -> `M-ERP-4b_repoint.sql` (guided template) -> `M-ERP-4c_disable_legacy_writers.sql`. 4a has no rollback (backups are kept); 4b rollback = `@m_erp_4a_ddl_backup_<PERIOD>.sql`; 4c rollback = ENABLE.

| Script | Kind | Rollback twin |
|---|---|---|
| `00_preflight_readonly.sql` | SELECT only. Run on DEV and PROD and diff (runbook s0) | none |
| `M-ERP-1a_interface_tables.sql` | New tables, guard triggers, ADJ logs | `M-ERP-1a_interface_tables_rollback.sql` |
| `M-ERP-1b_views.sql` | New views (CREATE OR REPLACE) | `M-ERP-1b_views_rollback.sql` |
| `M-ERP-1c_pkg_goapps_adj.sql` | Lead's package, unchanged | `..._rollback.sql` |
| `M-ERP-2_goapps_if_user.sql` | New user GOAPPS_IF, minimal grants | `..._rollback.sql` |
| `M-ERP-3/4a/4b/4c` | Cutover-only (see above) | 4b, 4c have twins |
| `99_verify_readonly.sql` | SELECT only. Objects VALID, triggers ENABLED, grants | none |

Rules: no DML on legacy tables, no COMMIT, plain CREATEs are wrapped to be re-runnable (ORA-00955 ignored), **ABSOLUTE: no `DROP TABLE`, no `DELETE`, no `TRUNCATE` anywhere in this pack, on legacy tables or on the new interface tables, including rollbacks.** Rollbacks never remove tables or data: 1a keeps the CST_GOAPPS_* tables, 2 revokes + locks GOAPPS_IF (no DROP USER). The only DROPs allowed are of the new view/package code objects (`V_GOAPPS_*`, `PKG_GOAPPS_ADJ`), which hold no data. Enforced by `dba_scripts_test.go`.

## Open DBA questions
- T-1: tablespace for the new tables/indexes. Set `DEFINE ts = <TABLESPACE>` in `M-ERP-1a_interface_tables.sql`; candidates are listed by the preflight (section 5).
- T-3: the `VIEW_MARGIN_REPORT_DEV*` margin variants. Not in 1b; handled in M-ERP-4b once answered (flagged for the checklist).

## GAP_ pack (2026-12-11) — current; M-ERP 1a/1b/1c/2/4* SUPERSEDED, never run on MGTDAT (unknown CST_GOAPPS objects exist)

Spec: `docs/superpowers/specs/2026-12-11-erp-push-oracle-spec.md` (workspace root). New objects only, all named `GAP_*` / `SEQ_GAP_*` / `TRG_GAP_*` / `PKG_GAP_*`; nothing `*GOAPPS*` and not `OT_STD_COST_PRODUCTS_MGT` is touched. No `GOAPPS_IF` user: the GoApps writer connects as **MGTDAT**. No TABLESPACE clause (MGTDAT default). Only `ALL_*`/`USER_*` views.

Run order, **staging 192.168.0.7 first, then prod**, in DataGrip connected as user MGTDAT, each file run as a script (`/` terminators; use the copies in `docs/runbooks/dba-erp-install-pack/datagrip-gap/`, where sqlplus-only lines are commented):

1. `G-00_preflight_readonly.sql` — **STOP if the gate query (c) returns any row.**
2. `G-1a_gap_tables.sql` — tables, `SEQ_GAP_ADJ_LOG`, guard triggers (ORA-20910/11/12).
3. `G-1c_pkg_gap_adj.sql` — `PKG_GAP_ADJ` (same signatures/codes 20901–20905 as `PKG_GOAPPS_ADJ`).
4. `G-99_verify_readonly.sql` — every "EXPECT 0 ROWS" query empty, 17 objects VALID.

Rollback: `G-1c_pkg_gap_adj_rollback.sql` (DROP PACKAGE PKG_GAP_ADJ only) -> `G-1a_gap_tables_rollback.sql` (disables the two GAP_ triggers; tables, sequence and data are kept).

Known limitations (GAP_ pack):
- Unposted ADJ items whose `ADJI_GRADE_CODE_1` or `ADJI_GRADE_CODE_2` is NULL cannot be valuated: `GAP_STD_COST` grade/shade are NOT NULL and the match is by equality. They keep their old values and are counted in `adj_items_not_covered`. G-00 (b3) counts them per period; fix the grade in ERP or accept them as not covered.
- VALUATE/APPROVE/RESTORE update period-wide without NOWAIT row locks (lock risk accepted as in M-ERP-1c); run them outside the WMS peak. They do not COMMIT: the GoApps writer commits or rolls back.
- RESTORE_ADJ summary has an extra key `adj_heads_restored`; the Go writer must parse the summary JSON tolerantly.
- APPROVE_ADJ re-run re-approves any head a human un-approved in ERP after the first approve (same batch, items still FLEX_13 = batch). Accepted; do not re-run APPROVE after manual ERP edits.
- `ADJH_APPR_UID` length is not checked in PL/SQL; the GoApps writer validates it (<= 64) before calling APPROVE_ADJ.

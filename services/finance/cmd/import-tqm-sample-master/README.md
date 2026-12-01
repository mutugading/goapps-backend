# import-tqm-sample-master (Q011)

Imports TQM master data from Oracle (`MGTDAT`, **SELECT only** through `oracle.ReadOnlyQuerier`) into
the finance DB (`tqm_sample_*`, migration 000625) and produces the lookup proposal CSV for TQM.

```
import-tqm-sample-master                      # dry-run: counts + anomalies, writes nothing
import-tqm-sample-master --apply              # upsert (idempotent; rerun = 0 inserted / 0 updated)
import-tqm-sample-master --proposal-csv F.csv # Oracle-only: profile free-text columns -> proposal CSV
import-tqm-sample-master --load-mapping A.csv [--apply]
                                              # load TQM-approved rows (approved = Y) into tqm_sample_lookup
```

Env: `ORACLE_HOST/PORT/SERVICE/USER/PASSWORD` and the usual `DATABASE_*` (use a scratch DB for trials).
`--apply` stops before writing anything if a color row is rejected (empty code/name, unknown base, duplicate).
Colors are imported in one transaction (all or nothing); legacy codes are kept verbatim and `last_seq`
moves only for codes matching `<base>\d{3}`.

## Oracle mapping (verified against ALL_TAB_COLUMNS, owner MGTDAT)

| Oracle | -> | Postgres |
|---|---|---|
| `MGT_CDM_BASE_COLOR` (`CDMBC_NO`, `CDMBC_NAME`) | | `tqm_sample_base_color` (code, name) |
| `MGT_CDM_COLOR_MASTER` (`CDMC_BASE_COLOR`, `CDMC_COLOR_ID`, `CDMC_NAME`) | | `tqm_sample_color` via `UpsertLegacy` |
| `MGT_CDM_SUPPLIER` (`CDMS_SYS_ID`, `CDMS_SUPPLIER`) | | `tqm_sample_supplier` (code = sys id, name) |
| `MGT_CDM_FB_STATUS.CDMFB_STATUS` | | lookup `FB_STATUS` (code = `ProposeCode(value)`) |
| `MGT_CDM_FB_COMMERCIALIZED.CDMFB_COMM` | | lookup `COMMERCIAL_STATUS` |
| `FM_CURRENCY` (`CURR_CODE`, `CURR_NAME`, `CURR_DECIMAL`) | | lookup `CURRENCY` with `decimal_places` |

Differences from the brief's assumptions: the FB tables have a single column and no id/name pair
(value is both code and name); suppliers have no code column (`CDMS_SYS_ID` is used); the base color
code column is `CDMBC_NO` (a numeric-like string 1..8); `FM_CURRENCY` has 17 rows (incl. `EURO`, `YEN`, `TRL`).
`FM_CURRENCY.CURR_FRZ_FLAG_NUM` is 2 on every row, so all currencies are imported active.

## Free-text columns profiled for the proposal

`MGT_CDM`: `CDM_MGT_TYPE`->SAMPLE_FORM; `CDM_{CUST,MGT}_POLYMER`->POLYMER; `_LUSTER`->LUSTER;
`_CROSS_SECTION`->CROSS_SECTION; `_FASTNESS`->FASTNESS; `_END_APPLICATION`->END_USE; `_MATCHING`->MATCHING;
`_LIGHT_SOURCE`->LIGHT_SOURCE. `MGT_CDM_SEND_TO_MARKETING.CDMM_SUBJECT`->SEND_SUBJECT;
`MGT_SMA_HEAD.SMAH_REASON_DELIVERY`->SEND_REASON; `MGT_CDM_SEND_TO_DES.STD_COURIER`->COURIER.
(The list is the allow-list `oracle.TqmFreeTextSources`.)

Rows are grouped per category by `groupKey` (L6: case, punctuation, spacing and a trailing plural `S`
ignored); each group gets the most-used spelling as `proposed_name` and `ProposeCode` of it as
`proposed_code` (cut to 30/100 chars). TQM fills `approved` with `Y`/`N`; `--load-mapping` refuses everything else.
Codes are only a proposal: TQM may edit `proposed_code`/`proposed_name` before approving.

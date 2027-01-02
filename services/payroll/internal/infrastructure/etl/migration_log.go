package etl

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"

	"github.com/rs/zerolog/log"
	"github.com/shopspring/decimal"
)

// maxMigrationTable is the width of pyr_migration_log.pml_table (varchar(60), migration 000025).
const maxMigrationTable = 60

// Checks recorded per (yymm, division); the report-wide ones use division "ALL" and a "<from>-<to>" range as period.
const (
	CheckDetail   = "DETAIL"   // Σ detail T/P and line count, DB vs dump
	CheckHead     = "HEAD"     // Σ head tunjangan/potongan/net and head count, DB vs dump
	CheckUnmapped = "UNMAPPED" // legacy detail lines without a component map row (must be 0)
	CheckPII      = "PII"      // PII-looking columns that are not ciphertext (must be 0)
)

// ErrNoDumpCompare rejects a report written without `recon validate -dump`: DB-only aggregates are not 08§6 evidence.
var ErrNoDumpCompare = errors.New("laporan tanpa dump_compare (jalankan recon validate dengan -dump): bukan bukti 08§6")

// ValidateReport is the subset of the `recon validate -out` JSON that T081 records. Aggregates only: the report has no
// NIK, name or per-person amount, and this type could not carry one even if a future report did.
type ValidateReport struct {
	CompanyID           int16               `json:"company_id"`
	YYMMFrom            int                 `json:"yymm_from"`
	YYMMTo              int                 `json:"yymm_to"`
	Periods             []ValidatePeriod    `json:"periods"`
	UnmappedLegacyLines int64               `json:"unmapped_legacy_lines"`
	PlaintextPII        []json.RawMessage   `json:"plaintext_pii_columns"`
	DumpCompare         *ValidateDumpResult `json:"dump_compare"`
}

// ValidatePeriod is one (yymm, division) aggregate of the DB side.
type ValidatePeriod struct {
	YYMM          int             `json:"yymm"`
	Division      string          `json:"division"`
	DetailT       decimal.Decimal `json:"detail_t"`
	DetailP       decimal.Decimal `json:"detail_p"`
	DetailLines   int64           `json:"detail_lines"`
	HeadTunjangan decimal.Decimal `json:"head_tot_tunjangan"`
	HeadPotongan  decimal.Decimal `json:"head_tot_potongan"`
	HeadNet       decimal.Decimal `json:"head_net_pay"`
	HeadRows      int64           `json:"head_rows"`
}

// ValidateDumpResult is the "dump_compare" object: a diff-free period equals the dump on every figure.
type ValidateDumpResult struct {
	Diffs []ValidateDiff `json:"diffs"`
}

// ValidateDiff is one figure that differs between DB and dump (decimal strings; counts are integers).
type ValidateDiff struct {
	YYMM     int    `json:"yymm"`
	Division string `json:"division"`
	Field    string `json:"field"`
	DB       string `json:"db"`
	Dump     string `json:"dump"`
}

// MigrationLogRow is one pyr_migration_log row of a validation check.
type MigrationLogRow struct {
	Table    string // VALIDATE:<yymm>:<division>:<check>, at most 60 characters
	SrcRows  int64  // dump side
	DstRows  int64  // DB side
	Checksum string // sha256 of Payload
	OK       bool
	Payload  string // the JSON the checksum covers (aggregates only)
}

// figureSpec ties a report figure to the check it belongs to. Counts are integers, the rest are 2-decimal amounts.
type figureSpec struct {
	field, check string
	count        bool
}

const (
	fieldDetailLines = "detail_lines"
	fieldHeadRows    = "head_rows"
)

var figureSpecs = []figureSpec{
	{"detail_t", CheckDetail, false}, {"detail_p", CheckDetail, false}, {fieldDetailLines, CheckDetail, true},
	{"head_tot_tunjangan", CheckHead, false}, {"head_tot_potongan", CheckHead, false},
	{"head_net_pay", CheckHead, false}, {fieldHeadRows, CheckHead, true},
}

// countField is the figure whose db/dump value fills pml_dst_rows / pml_src_rows of each check.
var countField = map[string]string{CheckDetail: fieldDetailLines, CheckHead: fieldHeadRows}

type periodKey struct {
	yymm     int
	division string
}

type figurePair struct {
	Field string `json:"field"`
	DB    string `json:"db"`
	Dump  string `json:"dump"`
}

// checkPayload is what pml_checksum hashes. Field order is fixed by the struct, so the sha256 is deterministic.
type checkPayload struct {
	YYMM     string       `json:"yymm"`
	Division string       `json:"division"`
	Check    string       `json:"check"`
	SrcRows  int64        `json:"src_rows"`
	DstRows  int64        `json:"dst_rows"`
	OK       bool         `json:"ok"`
	Figures  []figurePair `json:"figures,omitempty"`
}

// ParseValidateReport decodes a `recon validate -out` JSON and builds its migration-log rows.
func ParseValidateReport(r io.Reader) (ValidateReport, []MigrationLogRow, error) {
	var rep ValidateReport
	if err := json.NewDecoder(r).Decode(&rep); err != nil {
		return rep, nil, fmt.Errorf("baca laporan validate: %w", err)
	}
	rows, err := BuildMigrationLogRows(rep)
	return rep, rows, err
}

// BuildMigrationLogRows turns the report into one row per (yymm, division, check), ordered by period, division, check,
// then the report-wide checks. Pure function: no I/O.
func BuildMigrationLogRows(rep ValidateReport) ([]MigrationLogRow, error) {
	if rep.DumpCompare == nil {
		return nil, ErrNoDumpCompare
	}
	dbFigs := map[periodKey]map[string]string{}
	for _, p := range rep.Periods {
		dbFigs[periodKey{p.YYMM, p.Division}] = periodFigures(p)
	}
	diffs := map[periodKey]map[string]ValidateDiff{}
	for _, d := range rep.DumpCompare.Diffs {
		if _, ok := figureCheck(d.Field); !ok {
			return nil, fmt.Errorf("selisih dengan figur tidak dikenal %q (%d/%s)", d.Field, d.YYMM, d.Division)
		}
		k := periodKey{d.YYMM, d.Division}
		if diffs[k] == nil {
			diffs[k] = map[string]ValidateDiff{}
		}
		diffs[k][d.Field] = d
	}
	keys := periodKeys(dbFigs, diffs)
	var rows []MigrationLogRow
	for _, k := range keys {
		for _, check := range []string{CheckDetail, CheckHead} {
			row, err := periodCheckRow(k, check, dbFigs[k], diffs[k])
			if err != nil {
				return nil, err
			}
			rows = append(rows, row)
		}
	}
	span := strconv.Itoa(rep.YYMMFrom) + "-" + strconv.Itoa(rep.YYMMTo)
	for _, g := range []struct {
		check string
		n     int64
	}{{CheckUnmapped, rep.UnmappedLegacyLines}, {CheckPII, int64(len(rep.PlaintextPII))}} {
		row, err := newRow(span, "ALL", g.check, 0, g.n, g.n == 0, nil)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func figureCheck(field string) (string, bool) {
	for _, s := range figureSpecs {
		if s.field == field {
			return s.check, true
		}
	}
	return "", false
}

func periodFigures(p ValidatePeriod) map[string]string {
	return map[string]string{
		"detail_t": p.DetailT.StringFixed(2), "detail_p": p.DetailP.StringFixed(2), fieldDetailLines: strconv.FormatInt(p.DetailLines, 10),
		"head_tot_tunjangan": p.HeadTunjangan.StringFixed(2), "head_tot_potongan": p.HeadPotongan.StringFixed(2),
		"head_net_pay": p.HeadNet.StringFixed(2), fieldHeadRows: strconv.FormatInt(p.HeadRows, 10),
	}
}

// periodKeys is the union of the DB periods and the periods that only appear in a diff (present in the dump only).
func periodKeys(db map[periodKey]map[string]string, diffs map[periodKey]map[string]ValidateDiff) []periodKey {
	seen := map[periodKey]bool{}
	var keys []periodKey
	for _, m := range []func(func(periodKey)){
		func(f func(periodKey)) {
			for k := range db {
				f(k)
			}
		},
		func(f func(periodKey)) {
			for k := range diffs {
				f(k)
			}
		},
	} {
		m(func(k periodKey) {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		})
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].yymm != keys[j].yymm {
			return keys[i].yymm < keys[j].yymm
		}
		return keys[i].division < keys[j].division
	})
	return keys
}

// periodCheckRow builds one (period, check) row. The DB value of a figure comes from the period (0 when the period is
// in the dump only); the dump value is the diff's when the figure differs, else equal to the DB value.
func periodCheckRow(k periodKey, check string, db map[string]string, diffs map[string]ValidateDiff) (MigrationLogRow, error) {
	var figs []figurePair
	var src, dst int64
	ok := true
	for _, s := range figureSpecs {
		if s.check != check {
			continue
		}
		dbv := db[s.field] // "" when the period is not in the DB
		if dbv == "" {
			dbv = zeroFigure(s.count)
		}
		dumpv := dbv
		if d, hasDiff := diffs[s.field]; hasDiff {
			ok = false
			dumpv = d.Dump
			if d.DB != "" {
				dbv = d.DB
			}
		}
		dbv, dumpv, err := normalizeFigure(s.count, dbv, dumpv)
		if err != nil {
			return MigrationLogRow{}, fmt.Errorf("%d/%s %s: %w", k.yymm, k.division, s.field, err)
		}
		figs = append(figs, figurePair{Field: s.field, DB: dbv, Dump: dumpv})
		if s.field == countField[check] {
			dst, _ = strconv.ParseInt(dbv, 10, 64)   //nolint:errcheck // normalizeFigure validated it
			src, _ = strconv.ParseInt(dumpv, 10, 64) //nolint:errcheck // normalizeFigure validated it
		}
	}
	return newRow(strconv.Itoa(k.yymm), k.division, check, src, dst, ok, figs)
}

func zeroFigure(count bool) string {
	if count {
		return "0"
	}
	return "0.00"
}

func normalizeFigure(count bool, vals ...string) (db, dump string, err error) {
	out := make([]string, len(vals))
	for i, v := range vals {
		if count {
			n, perr := strconv.ParseInt(v, 10, 64)
			if perr != nil {
				return "", "", fmt.Errorf("angka %q bukan bilangan bulat", v)
			}
			out[i] = strconv.FormatInt(n, 10)
			continue
		}
		d, perr := decimal.NewFromString(v)
		if perr != nil {
			return "", "", fmt.Errorf("angka %q bukan decimal", v)
		}
		out[i] = d.StringFixed(2)
	}
	return out[0], out[1], nil
}

func newRow(period, division, check string, src, dst int64, ok bool, figs []figurePair) (MigrationLogRow, error) {
	table := "VALIDATE:" + period + ":" + division + ":" + check
	if division == "" {
		return MigrationLogRow{}, fmt.Errorf("%s: divisi kosong", table)
	}
	if len(table) > maxMigrationTable {
		return MigrationLogRow{}, fmt.Errorf("%q: %d karakter, melebihi pml_table varchar(%d)", table, len(table), maxMigrationTable)
	}
	if src > int64(^uint32(0)>>1) || dst > int64(^uint32(0)>>1) || src < 0 || dst < 0 {
		return MigrationLogRow{}, fmt.Errorf("%s: jumlah baris di luar integer", table)
	}
	b, err := json.Marshal(checkPayload{YYMM: period, Division: division, Check: check, SrcRows: src, DstRows: dst, OK: ok, Figures: figs})
	if err != nil {
		return MigrationLogRow{}, err
	}
	sum := sha256.Sum256(b)
	return MigrationLogRow{Table: table, SrcRows: src, DstRows: dst, Checksum: hex.EncodeToString(sum[:]), OK: ok, Payload: string(b)}, nil
}

// MigrationLogResult counts what WriteMigrationLog did.
type MigrationLogResult struct {
	Inserted int
	Skipped  int // identical to the latest row of the same key
	Failed   int // rows written (or skipped) with pml_ok = false
}

// WriteMigrationLog appends the rows to pyr_migration_log in ONE transaction (payroll_etl; INSERT only). A row whose
// checksum equals the latest row of the same (company, pml_table) is skipped; a different one becomes a new row, so
// history is kept and nothing is updated.
func WriteMigrationLog(ctx context.Context, db *sql.DB, company int16, rows []MigrationLogRow) (MigrationLogResult, error) {
	var res MigrationLogResult
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer func() {
		if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
			log.Warn().Err(rbErr).Msg("etl: rollback failed")
		}
	}()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('pyr_migration_log:validate'))`); err != nil {
		return res, err
	}
	for _, r := range rows {
		var last string
		err = tx.QueryRowContext(ctx, `SELECT pml_checksum FROM payroll.pyr_migration_log
WHERE pml_company_id=$1 AND pml_table=$2 ORDER BY pml_id DESC LIMIT 1`, company, r.Table).Scan(&last)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return res, err
		}
		if !r.OK {
			res.Failed++
		}
		if err == nil && last == r.Checksum {
			res.Skipped++
			continue
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO payroll.pyr_migration_log (pml_company_id, pml_table, pml_src_rows, pml_dst_rows, pml_checksum, pml_ok)
VALUES ($1,$2,$3,$4,$5,$6)`, company, r.Table, r.SrcRows, r.DstRows, r.Checksum, r.OK); err != nil {
			return res, err
		}
		res.Inserted++
	}
	return res, tx.Commit()
}

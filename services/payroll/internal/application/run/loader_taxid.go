package run

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// T249 (D-134 (2)): tax identity warnings of a run. Neither blocks the run (activation is refused earlier, by the
// master service; the run only reports employees that reached pe_sts_payroll = 2 some other way, e.g. the ETL).
const (
	// CodeMissingTaxID warns that an active employee has neither a 16-digit NPWP nor a valid KTP: the YTD key
	// NPWP16 -> KTP -> NPWP15 has no usable identity, so the YTD cannot merge with other placements.
	CodeMissingTaxID = "MISSING_TAX_ID"
	// CodeNPWP16KTPMismatch warns that an employee has both a 16-digit NPWP and a valid KTP and they differ (a WNI has
	// NPWP16 = KTP): one of them is wrong, HR must check.
	CodeNPWP16KTPMismatch = "NPWP16_KTP_MISMATCH" //nolint:gosec // issue code, not a credential
)

// taxIDSQL reads, per active employee of the division, whether it has a 16-digit NPWP hash (NPWP16HashE, same rule as the
// YTD conflict and the 1721-A1 report) and a KTP hash (pe_ktp_hash exists only for a KTP that passes CleanKTP, D-108 (2)(a)),
// and whether both are present and different. Hashes only, no PII.
const taxIDSQL = `SELECT e.pe_nik, ` + NPWP16HashE + ` IS NOT NULL, e.pe_ktp_hash IS NOT NULL,
  (` + NPWP16HashE + ` IS NOT NULL AND e.pe_ktp_hash IS NOT NULL AND ` + NPWP16HashE + ` <> e.pe_ktp_hash)
FROM payroll.pyr_employee e
WHERE e.pe_company_id = $1 AND e.pe_division = $2 AND e.pe_sts_payroll = 2 AND e.pe_nik = ANY($3::text[])
ORDER BY e.pe_nik`

// loadTaxIDIssues returns MISSING_TAX_ID / NPWP16_KTP_MISMATCH per NIK of niks (1 query).
func loadTaxIDIssues(ctx context.Context, tx *sql.Tx, q Query, niks []string) ([]Issue, error) {
	if len(niks) == 0 {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, taxIDSQL, q.CompanyID, q.Division, nikArray(niks))
	if err != nil {
		return nil, fmt.Errorf("load tax identity: %w", err)
	}
	defer closeRows(rows)
	var issues []Issue
	for rows.Next() {
		var nik string
		var has16, hasKTP, mismatch bool
		if err := rows.Scan(&nik, &has16, &hasKTP, &mismatch); err != nil {
			return nil, fmt.Errorf("scan tax identity: %w", err)
		}
		switch {
		case !has16 && !hasKTP:
			issues = append(issues, Issue{NIK: nik, Code: CodeMissingTaxID,
				Message: "tanpa NPWP 16 digit dan tanpa KTP valid; YTD tidak bisa digabung lintas penempatan, lengkapi KTP atau NPWP 16 digit"})
		case mismatch:
			issues = append(issues, Issue{NIK: nik, Code: CodeNPWP16KTPMismatch,
				Message: "NPWP 16 digit berbeda dengan KTP; periksa mana yang benar (WNI: NPWP 16 digit = KTP)"})
		}
	}
	return issues, rows.Err()
}

// loadTaxWithIdentity is loadTax plus the tax identity warnings of the run's employees (T249).
func loadTaxWithIdentity(ctx context.Context, tx *sql.Tx, q Query, emps []empRow, legacy bool, basisPeriod int, annual []string) (map[string]*taxInput, []Issue, error) {
	tax, issues, err := loadTax(ctx, tx, q, legacy, basisPeriod, annual)
	if err != nil {
		return nil, nil, err
	}
	idIssues, err := loadTaxIDIssues(ctx, tx, q, empNIKs(emps))
	if err != nil {
		return nil, nil, err
	}
	return tax, append(issues, idIssues...), nil
}

// empNIKs lists the NIKs of emps in order.
func empNIKs(emps []empRow) []string {
	out := make([]string, len(emps))
	for i, er := range emps {
		out[i] = er.NIK
	}
	return out
}

// IDConflict is the split of a conflicting tax subject (D-134 (5)) as payroll.fn_ytd_subject counts it (c_* columns, whole
// subject, counts only): Members > 0 = the subject holds two different 16-digit NPWPs (NPWP16 > 1) or two different KTPs
// (KTP > 1), so every placement keeps its own YTD. KindNull counts the members whose NPWP kind is not known yet (NULL next to a
// hash, counted as 16 digits until `sync backfill-npwp-kind`). Shared by the run warning and the reports.
type IDConflict struct {
	Members, NPWP16, KTP, KindNull int
}

// Cause names what conflicts, without any identity value.
func (c IDConflict) Cause() string {
	var parts []string
	if c.NPWP16 > 1 {
		parts = append(parts, fmt.Sprintf("%d NPWP 16 digit berbeda", c.NPWP16))
	}
	if c.KTP > 1 {
		parts = append(parts, fmt.Sprintf("%d KTP berbeda", c.KTP))
	}
	return strings.Join(parts, " dan ")
}

// Message is the YTD_ID_CONFLICT text of one NIK (no PII): members, cause, the split, and the backfill command when members
// of unknown NPWP kind may be the cause (T248a (a)).
func (c IDConflict) Message(company int16) string {
	msg := fmt.Sprintf("subjek pajak %d penempatan berisi %s; tidak digabung, YTD dihitung per penempatan dan 1721-A1 ditandai CEK TAX; periksa NPWP/KTP di master",
		c.Members, c.Cause())
	if c.KindNull > 0 {
		msg += fmt.Sprintf("; %d anggota berjenis NPWP belum diketahui (dihitung 16 digit): jalankan sync backfill-npwp-kind -company %d -apply lalu run ulang",
			c.KindNull, company)
	}
	return msg
}

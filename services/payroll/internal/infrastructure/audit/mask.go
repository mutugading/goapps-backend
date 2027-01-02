// Package audit implements the pyr_audit_log writer and PII masking.
package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

const masked = "***"

// allowedKeys are the JSON keys (lower-case, exact) whose values may be stored in
// pyr_audit_log as-is. Everything else is replaced with "***" at any depth, so a
// new field is masked until someone decides it is safe (allowlist, T033g1). Keys
// come from the Go field names of the audited structs (no json tag) and from the
// map payloads built by the application services.
var allowedKeys = toSet(
	// shared identifiers and bookkeeping
	"id", "sysid", "code", "name", "version", "status", "companyid", "division", "level",
	"createdby", "createdat", "updatedby", "updatedat", "action", "before", "after",
	// master: currency, company, division (07§1)
	"minorunit", "takehomeround", "basecurrency", "active",
	// master: employee, non-sensitive work data (personal data is denied below)
	"nik", "nama", "deptid", "dept", "sectionid", "section", "designationid", "designation", "grade",
	"taxid", "stsemp", "stspayroll", "stsbonus", "datejoin", "resigndate", "marriedsts", "bank", "bankbranch",
	"orionsubacnt", "idmesin", "cutitahunan", "paycurrency", "employmentstatus", "costgroup", "prevemployeeid",
	"hrissysid", "placementreason",
	// component, template, attachment, level change
	"type", "scopedivisions", "currency", "defaultsts", "taxclass", "subsidyeligible", "fixincome",
	"includeinestimate", "tags", "serial", "basesysid", "validfrom", "validto", "sts", "tax", "amount",
	"taxpaidcompany", "frz", "source", "currentlevel", "newlevel", "changes", "skippedmanual",
	// period, run commit
	"active_run_id", "reason", "run_id", "superseded_run_id", "yymm", "rule_set_id", "snapshot_id", "input_hash",
	"emp_count", "line_count", "tot_tunjangan", "tot_potongan", "warnings",
	// report export (counts and flags only)
	"jenis", "divisi", "baris", "allow_open", "pra_cek", "pra_cek_transfer", "tanpa_password", "dilewati",
	"filter_nik", "period_status", "transfer_date", // F2 export audit (T030d): period status and transfer date, no personal data
	// PAYSLIP API (T105, D-92): nik_filter is a boolean (never the NIK itself), skipped a count
	"nik_filter", "skipped",
	// SALARY005 recon (T072, D-87): the comparison period, its status, and counts per status
	"yymm_before", "period_status_before", "recon_change", "recon_add", "recon_resigned", "komponen_satu_periode", "digabung_base",
	"run_kind_before", "run_kind_after", // T074 (D-87 (6a)): run kind ENGINE/LEGACY of each side, text only
	// PPHSLIP01 (T106, D-92 (3)(4)): number of CLOSED months and the run kind ENGINE/LEGACY per month, text only
	"months_closed", "run_kinds",
	// PPh documents (T111, D-93 (4)): NIKs left out because the P1 remark did not parse or match (count), and detail rows without a head (count)
	"mismatch", "skipped_no_head",
	// GL journal API (T119, D-95): via=api marks a download through ExportReport (text only)
	"via", "format", // T122 (D-96 (4)): format=csv marks the Orion CSV download (text only)
	// GL journal CSV (T121, D-96 (4)): sha256 of the Orion CSV written next to the xlsx by the CLI (a hash, not personal data)
	"csv_sha256",
	// GL setup mutation (T132, D-98): fields of report.GLSetup (accounts and group names, no personal data; pgs_legacy_row is never audited)
	"journaltype", "glgroup", "componentsysid", "linekind", "accountmain", "accountsub", "subfromemployee", "description", // drcr: blok T243 di bawah
	// GL group map + FX rate mutation (T133, D-98/D-100): report.GLGroupMap and report.FxRate (codes, dates and the rate as text; no personal data)
	"deptcode", "ratedate", "fromccy", "toccy", "ratetype", "rate",
	// company holiday mutation (T207, D-116): calendar.Holiday (date, description, status, year; no personal data).
	// WARNING: "date", "descr" and "year" are now allowed for EVERY audit entry (the allowlist is global, not per entity).
	// An audit struct that adds a personal field with one of these names (e.g. a birth date) must NOT reuse them: pick a
	// name that is not allowlisted so it is masked/dropped. Keep scripts/fix/t033g2_audit_scrub.sql in sync.
	"date", "descr", "year",
	// GL export layout edit (T209, D-116 (5)): one entry per column, position/field key/header text (no personal data)
	"layout_pos", "layout_key", "layout_header",
	// bank report text per division (T216, D-121): branch, escrow account (company account, not employee PII) and the two
	// signers of the BANK cover letter. Specific rd_* names so no other entity unmasks a field by accident.
	"rd_bank_branch", "rd_escrow_account", "rd_signer1_name", "rd_signer1_title", "rd_signer2_name", "rd_signer2_title",
	// PAYSLIP retain_pdf (T211, D-116 (6)): flag, number of PDFs served from the kept copy and number of copies stored (no personal data)
	"retain_pdf", "salinan", "disimpan",
	// distribution (tujuan is already MaskEmail'd by the caller)
	"total", "queued", "tanpa_email", "email_ganda", "sent", "failed", "blocked", "pending", "jumlah", "tujuan",
	"item", "asal", "alasan", "terkirim", "tertunda", "run", "run_aktif",
	// 1721-A1 export (T231, D-127 (3)(6)): months not CLOSED and subjects wider than the run YTD (counts), map signed off (flag)
	"bulan_belum_closed", "subjek_lebih_luas", "peta_disetujui",
	// 1721-A1 rows split off a conflicting tax subject (T248a, D-134 (5)): count only
	"konflik_identitas",
	// GL setup master (T243): kode akun jurnal bukan PII; pengaju/pemutus = identitas aktor yang sama dengan pal_actor
	"change_id", "aksi", "efektif", "berlaku_dari", "lama", "baru", "hasil", "akun_main", "akun_sub", "drcr", "deskripsi",
	"sub_dari_karyawan", "ditutup_sampai", "pengaju", "pemutus", "catatan",
	// dept cost group master (T245): kode departemen ada di entity_key, bukan PII
	"grup_biaya", "dibuat_oleh",
)

// deniedKeys document the PII fields of audited structs that are masked on purpose
// (review PR #283, D-17). Masking does not depend on this list (anything not allowed
// is masked); the test uses it to force a decision for every new struct field.
var deniedKeys = toSet(
	"npwp", "ktp", "bank_acct", "bankacntname", "email", "birthdate", "birthplace", "religion", "sex",
)

func toSet(keys ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		m[k] = struct{}{}
	}
	return m
}

func isAllowed(key string) bool {
	_, ok := allowedKeys[strings.ToLower(key)]
	return ok
}

// MaskJSON marshals v and replaces the value of every key outside the allowlist
// (at any depth) with "***". A nil v yields nil (stored as SQL NULL).
func MaskJSON(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal audit payload: %w", err)
	}
	var tree any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep int64 ids exact
	if err := dec.Decode(&tree); err != nil {
		return nil, fmt.Errorf("decode audit payload: %w", err)
	}
	out, err := json.Marshal(maskTree(tree))
	if err != nil {
		return nil, fmt.Errorf("encode audit payload: %w", err)
	}
	return out, nil
}

func maskTree(n any) any {
	switch t := n.(type) {
	case map[string]any:
		for k, v := range t {
			if !isAllowed(k) {
				t[k] = masked
				continue
			}
			t[k] = maskTree(v)
		}
	case []any:
		for i, v := range t {
			t[i] = maskTree(v)
		}
	}
	return n
}

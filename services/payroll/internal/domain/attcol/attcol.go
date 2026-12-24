// Package attcol is the single list of the numeric attendance recap columns (VIEW_ATT_REKAP_HM / MPAR_*), shared by the
// ETL (staging, snapshot rows) and the read-only compare (D-103 (5), T150). No dependencies: the list is not copied.
package attcol

import "strings"

// Prefixes of the pasr_data keys of a snapshot row: REKAP rows use MPAR_, ADD rows MPARA_ (LEGACY format).
const (
	PrefixRekap = "MPAR_"
	PrefixAdd   = "MPARA_"
)

// Numeric MPAR_* column names (lower case, without prefix) of VIEW_ATT_REKAP_HM, in pyr_stg_att_rekap_hm order
// (staging column = "psar_" + name). MGT_PAYROLL_ATT_REKAP_ADD uses the subset up to "shift".
var (
	Rekap = []string{
		"day_work", "lembur_1", "lembur_2",
		"lembur_nas_1", "lembur_nas_2", "lembur_nas_3", "lembur_nas_tot",
		"lembur_off_1", "lembur_off_2", "lembur_off_3", "lembur_off_tot",
		"lembur_nasp_1", "lembur_nasp_2", "lembur_nasp_3", "lembur_nasp_tot",
		"cuti", "alpa", "ijin", "pay_tot", "shift", "dayoff", "dirumahkan",
		"sakit_75", "sakit_50", "sakit_25", "otiw_decr",
	}
	RekapAdd = Rekap[:20] // day_work .. shift (MPARA_*)
)

// Key is the pasr_data key of a column: prefix + upper-case name (MPAR_DAY_WORK).
func Key(prefix, col string) string { return prefix + strings.ToUpper(col) }

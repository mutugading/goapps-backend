package etl

import (
	"context"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/attcol"
)

// Division values accepted by the attendance sync (D-58 (6)).
const (
	DivSolo    = "SOLO"
	DivJakarta = "JAKARTA"
)

// Numeric MPAR_* column names of VIEW_ATT_REKAP_HM: the shared list of package attcol (D-103 (5)), not a copy.
// MGT_PAYROLL_ATT_REKAP_ADD uses the subset up to "shift".
var (
	RekapNumCols    = attcol.Rekap
	RekapAddNumCols = attcol.RekapAdd // day_work .. shift (MPARA_*)
)

// RekapRow is one S1/S3 row. Nums holds decimals keyed by RekapNumCols; a NULL column has
// Valid=false (legacy NVL semantics are applied later, not here).
type RekapRow struct {
	Yymm     int
	NIK      string
	Nama     string
	Division string
	Nums     map[string]decimal.NullDecimal
}

// DailyRow is one S2 row (05§2): one day of one employee.
type DailyRow struct {
	WorkDate     time.Time
	HRISSysID    string
	NIK          string
	Division     string
	ScheduleCode string
	CheckIn      *time.Time
	CheckOut     *time.Time
	WorkHours    decimal.NullDecimal
	SchType      string // HM_SCHEDULE.HMSCHD_TYPE ("Shift", ...); "" = NULL (05§5, T021e)
	OtInwork     string // HM_SCHEDULE.HMSCHD_OT_INWORK ("Yes"/"No"); "" = NULL
}

// SchRekapRow is one S4 row: number of schedules of one type (NW/NWS) per NIK.
type SchRekapRow struct {
	Yymm     int
	NIK      string
	Schedule string
	Division string
	NoSch    decimal.NullDecimal
}

// AttReader reads the HRIS attendance sources S1–S4 (05§2). Read-only; implemented by
// infrastructure/oracle, faked in tests of the sync use case.
type AttReader interface {
	Rekap(ctx context.Context, yymm int, division string) ([]RekapRow, error)
	Daily(ctx context.Context, start, end time.Time, division string) ([]DailyRow, error)
	RekapAdd(ctx context.Context, yymm int, division string) ([]RekapRow, error)
	SchRekap(ctx context.Context, yymm int, division string) ([]SchRekapRow, error)
}

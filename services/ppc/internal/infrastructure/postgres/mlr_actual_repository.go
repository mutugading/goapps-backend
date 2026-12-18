package postgres

import (
	"context"
	"fmt"
	"time"
)

// MlrProductionActualUpsert is one (lot, machine, date, shift) TXT/TWT bobbin
// aggregate of a lot that has no PPC work order (PL006, PLD-04). QtyBobbin is nil
// when the lot's standard weights are unknown.
type MlrProductionActualUpsert struct {
	LotNo         string
	MachineNo     string
	Date          time.Time
	Shift         string
	Area          string
	TotalBobbins  int
	FullBobbins   int
	UnfullBobbins int
	NormalBobs    int
	DowngradeBobs int
	PendingBobs   int
	PackCekBobs   int
	QtyBobbin     *float64
}

// UpsertMlrProductionActual records the bobbin actual of a lot running through the
// legacy MLR. The plan item is not stored: v_mlr_actual_allocation resolves it at
// read time from the MLR match, so re-matching or pinning moves the actual along.
func (r *ETLRepository) UpsertMlrProductionActual(ctx context.Context, in MlrProductionActualUpsert) error {
	const query = `
		INSERT INTO mlr_production_actual (
			mpa_lot_no, mpa_machine_no, mpa_date, mpa_shift, mpa_area,
			mpa_total_bobbins, mpa_full_bobbins, mpa_unfull_bobbins, mpa_normal_bobs,
			mpa_downgrade_bobs, mpa_pending_bobs, mpa_pack_cek_bobs, mpa_qty_bobbin, mpa_synced_at)
		VALUES ($1, $2, $3::DATE, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::DECIMAL, NOW())
		ON CONFLICT (mpa_lot_no, mpa_machine_no, mpa_date, mpa_shift) DO UPDATE SET
			mpa_area = EXCLUDED.mpa_area,
			mpa_total_bobbins = EXCLUDED.mpa_total_bobbins,
			mpa_full_bobbins = EXCLUDED.mpa_full_bobbins,
			mpa_unfull_bobbins = EXCLUDED.mpa_unfull_bobbins,
			mpa_normal_bobs = EXCLUDED.mpa_normal_bobs,
			mpa_downgrade_bobs = EXCLUDED.mpa_downgrade_bobs,
			mpa_pending_bobs = EXCLUDED.mpa_pending_bobs,
			mpa_pack_cek_bobs = EXCLUDED.mpa_pack_cek_bobs,
			mpa_qty_bobbin = EXCLUDED.mpa_qty_bobbin,
			mpa_synced_at = NOW()`
	_, err := r.db.ExecContext(ctx, query,
		in.LotNo, in.MachineNo, in.Date, in.Shift, in.Area,
		in.TotalBobbins, in.FullBobbins, in.UnfullBobbins, in.NormalBobs,
		in.DowngradeBobs, in.PendingBobs, in.PackCekBobs, in.QtyBobbin,
	)
	if err != nil {
		return fmt.Errorf("upsert mlr production actual (lot=%s machine=%s): %w", in.LotNo, in.MachineNo, err)
	}
	return nil
}

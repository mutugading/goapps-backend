package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"

	"github.com/mutugading/goapps-backend/services/finance/internal/application/mbactivesync"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbhead"
	"github.com/mutugading/goapps-backend/services/finance/internal/domain/mbspin"
)

// MBSpinReplaceRepository implements mbspin.Replacer by reusing the active-sync
// existing-pair supersede helpers (no new SQL logic for the repoint itself).
type MBSpinReplaceRepository struct{ db *DB }

// NewMBSpinReplaceRepository creates an MBSpinReplaceRepository.
func NewMBSpinReplaceRepository(db *DB) *MBSpinReplaceRepository {
	return &MBSpinReplaceRepository{db: db}
}

var _ mbspin.Replacer = (*MBSpinReplaceRepository)(nil)

// replaceCheck validates the pair against the (optionally locked) rows and returns the
// old candidate and the new spin image.
func replaceCheck(ctx context.Context, tx *sql.Tx, oldID, newID uuid.UUID, lock bool) (supersedeSpin, *mbasImage, error) {
	var res mbactivesync.ItemResult
	newImg, ok, err := mbasReadReadyNewSpin(ctx, tx, newID, lock, &res)
	if err != nil {
		return supersedeSpin{}, nil, err
	}
	if !ok {
		return supersedeSpin{}, nil, fmt.Errorf("%w: %s", mbspin.ErrReplaceNewNotReady, res.Message)
	}
	query := supersedeCandidatesBySpinQuery
	if lock {
		query += " FOR UPDATE OF s"
	}
	cands, err := queryCandidates(ctx, tx, "find replace candidate", query, oldID)
	if err != nil {
		return supersedeSpin{}, nil, err
	}
	if len(cands) == 0 {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM mst_mb_spin WHERE mbs_id = $1 AND deleted_at IS NULL)`, oldID).Scan(&exists); err != nil {
			return supersedeSpin{}, nil, fmt.Errorf("check old spin: %w", err)
		}
		if !exists {
			return supersedeSpin{}, nil, mbspin.ErrNotFound
		}
		return supersedeSpin{}, nil, mbspin.ErrReplaceOldNotLive
	}
	old := cands[0]
	if old.HeadID == newImg.Spin.headID {
		return supersedeSpin{}, nil, mbspin.ErrReplaceSameHead
	}
	if _, reason, _ := mbasSupersedeBlocked(mbactivesync.SupersedeInput{}, old, newImg); reason == mbactivesync.ReasonShadeMismatch {
		return supersedeSpin{}, nil, mbspin.ErrReplaceShadeMismatch
	}
	return old, newImg, nil
}

// ReplaceSpin supersedes oldID by newID in one transaction.
func (r *MBSpinReplaceRepository) ReplaceSpin(ctx context.Context, oldID, newID uuid.UUID, actor string) (out *mbhead.SupersedeOutcome, err error) {
	if oldID == newID {
		return nil, mbspin.ErrReplaceSameSpin
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback() //nolint:errcheck // original error wins
		}
	}()
	old, newImg, err := replaceCheck(ctx, tx, oldID, newID, true)
	if err != nil {
		return nil, err
	}
	if out, err = mbasRunSupersedeSteps(ctx, tx, []supersedeSpin{old}, newImg.Spin.headID, newID, actor); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit: %w", err)
	}
	return out, nil
}

// PreviewReplaceSpin is the read-only dry run (read-only tx, no row locks).
func (r *MBSpinReplaceRepository) PreviewReplaceSpin(ctx context.Context, oldID, newID uuid.UUID) (*mbspin.ReplacePreview, error) {
	if oldID == newID {
		return nil, mbspin.ErrReplaceSameSpin
	}
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // read-only tx
	old, newImg, err := replaceCheck(ctx, tx, oldID, newID, false)
	if err != nil {
		return nil, err
	}
	news, err := queryCandidates(ctx, tx, "read new spin", supersedeCandidatesBySpinQuery, newID)
	if err != nil {
		return nil, err
	}
	p := &mbspin.ReplacePreview{OldSpin: replaceInfo(old)}
	if len(news) > 0 {
		p.NewSpin = replaceInfo(news[0])
	} else {
		p.NewSpin = mbspin.ReplaceSpinInfo{SpinID: newID, ShadeCode: newImg.Spin.ShadeCode, HeadID: newImg.Spin.headID}
	}
	exclude := []string{oldID.String()}
	if p.WillDeactivateHead, err = supersedeHeadWillDeactivateOn(ctx, tx, old.HeadID, exclude); err != nil {
		return nil, err
	}
	if p.WillDeactivateProduct, err = supersedeProductWillDeactivateOn(ctx, tx, old.MBProductID, exclude); err != nil {
		return nil, err
	}
	rows, err := listSupersedeParamRowsOn(ctx, tx, old, false)
	if err != nil {
		return nil, err
	}
	var cand mbspin.SupersedeCandidate
	cand.OldSpinCode = old.SpinCode
	applySupersedeParamRows(&cand, rows)
	p.TotalParamRows = cand.ParamRowsPointer + cand.ParamRowsTextOnly
	p.Warnings = cand.Warnings
	p.AffectedProducts = replaceProducts(rows)
	return p, nil
}

func replaceInfo(s supersedeSpin) mbspin.ReplaceSpinInfo {
	return mbspin.ReplaceSpinInfo{SpinID: s.SpinID, SpinCode: s.SpinCode, ShadeCode: strings.TrimSpace(s.ShadeCode), HeadID: s.HeadID, HeadCode: s.HeadCode}
}

// replaceProducts groups the param rows per product, locked ones included and flagged.
func replaceProducts(rows *supersedeParamRows) []mbspin.ReplaceAffectedProduct {
	idx := map[int64]int{}
	var out []mbspin.ReplaceAffectedProduct
	for _, list := range [][]supersedeParamRow{rows.Pointer, rows.TextOnly} {
		for _, r := range list {
			i, ok := idx[r.ProductSysID]
			if !ok {
				out = append(out, mbspin.ReplaceAffectedProduct{ProductSysID: r.ProductSysID, ProductCode: r.ProductCode, ProductName: r.ProductName, Locked: r.IsLocked})
				i = len(out) - 1
				idx[r.ProductSysID] = i
			}
			out[i].ParamRows++
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProductCode < out[j].ProductCode })
	return out
}

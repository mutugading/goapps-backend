package erpintegration

// adj_control.go is the pre-valuate control report model (spec D12): ADJ demand
// (cst_erp_adj_demand) against the derived std cost of the same batch, per
// txn/item/grade/shade, PG only. Report rows are aggregates, so new_value is
// Round5(qty_kg*new_rate) (VALUATE rounds per item line: ROUND(qty_bu/1000*rate,
// 7); the sum of those may differ from this by rounding dust).

import (
	"context"
	"sort"
	"strings"

	"github.com/shopspring/decimal"
)

// Control report flags.
const (
	AdjFlagNotCovered = "NOT_COVERED"
	AdjFlagRateGT20   = "RATE_GT_20"
	AdjFlagPosted     = "POSTED"
)

// adjRateCap is the PL/SQL -20902 rate ceiling for the capped item prefixes.
var adjRateCap = decimal.NewFromInt(20)

// adjCappedPrefixes are the 3-letter item prefixes subject to adjRateCap.
var adjCappedPrefixes = map[string]struct{}{
	"POY": {}, "PTY": {}, "ACY": {}, "ITY": {}, "MMK": {}, "TTY": {}, "HOY": {},
}

// AdjControlInput is one demand row joined with its valued std row (StdRate
// invalid = no OK std row, i.e. not covered).
type AdjControlInput struct {
	TxnCode, ItemCode, ItemName string
	GradeCode, ShadeCode        string
	ItemCount, PostedItems      int
	QtyKg                       decimal.Decimal
	MinRate, MaxRate, AdjVal    decimal.NullDecimal
	StdRate                     decimal.NullDecimal
}

// AdjControlRow is one report line (money already Round5).
type AdjControlRow struct {
	TxnCode, ItemCode, ItemName string
	Grade1, Grade2              string
	ItemCount                   int
	QtyKg                       decimal.Decimal
	OldMinRate, OldMaxRate      decimal.NullDecimal
	OldValue                    decimal.NullDecimal
	NewRate, NewValue, Delta    decimal.NullDecimal
	Flags                       []string
}

// HasFlag reports whether the row carries flag.
func (r AdjControlRow) HasFlag(flag string) bool {
	for _, f := range r.Flags {
		if f == flag {
			return true
		}
	}
	return false
}

// AdjControlTotals sums the report rows. NewValue/Delta sum covered rows only.
type AdjControlTotals struct {
	RowCount                                  int
	QtyKg, OldValue, NewValue, Delta          decimal.Decimal
	NotCoveredCount, RateGT20Count, PostedCnt int
}

// AdjControlReader reads the joined demand x std rows of a batch.
type AdjControlReader interface {
	ListAdjControl(ctx context.Context, batchID int64) ([]AdjControlInput, error)
}

// IsRateCapped reports whether the item code is under the PL/SQL rate cap.
func IsRateCapped(itemCode string) bool {
	c := strings.ToUpper(strings.TrimSpace(itemCode))
	if len(c) < 3 {
		return false
	}
	_, ok := adjCappedPrefixes[c[:3]]
	return ok
}

func buildAdjControlRow(x AdjControlInput) AdjControlRow {
	r := AdjControlRow{
		TxnCode: x.TxnCode, ItemCode: x.ItemCode, ItemName: x.ItemName,
		Grade1: x.GradeCode, Grade2: x.ShadeCode, ItemCount: x.ItemCount,
		QtyKg: x.QtyKg, OldMinRate: x.MinRate, OldMaxRate: x.MaxRate,
	}
	if x.AdjVal.Valid {
		r.OldValue = decimal.NewNullDecimal(Round5(x.AdjVal.Decimal))
	}
	if x.StdRate.Valid {
		rate := Round5(x.StdRate.Decimal)
		r.NewRate = decimal.NewNullDecimal(rate)
		nv := Round5(x.QtyKg.Mul(rate))
		r.NewValue = decimal.NewNullDecimal(nv)
		r.Delta = decimal.NewNullDecimal(nv.Sub(r.OldValue.Decimal))
		if rate.GreaterThan(adjRateCap) && IsRateCapped(x.ItemCode) {
			r.Flags = append(r.Flags, AdjFlagRateGT20)
		}
	} else {
		r.Flags = append(r.Flags, AdjFlagNotCovered)
	}
	if x.PostedItems > 0 {
		r.Flags = append(r.Flags, AdjFlagPosted)
	}
	return r
}

func adjControlLess(a, b AdjControlRow) bool {
	if a.TxnCode != b.TxnCode {
		return a.TxnCode < b.TxnCode
	}
	if a.ItemCode != b.ItemCode {
		return a.ItemCode < b.ItemCode
	}
	if a.Grade1 != b.Grade1 {
		return a.Grade1 < b.Grade1
	}
	return a.Grade2 < b.Grade2
}

// BuildAdjControl computes the report rows (sorted txn, item, grade, shade)
// and totals; flag != "" keeps only rows carrying it (totals follow the
// filter).
func BuildAdjControl(in []AdjControlInput, flag string) ([]AdjControlRow, AdjControlTotals) {
	rows := make([]AdjControlRow, 0, len(in))
	for _, x := range in {
		if r := buildAdjControlRow(x); flag == "" || r.HasFlag(flag) {
			rows = append(rows, r)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return adjControlLess(rows[i], rows[j]) })
	t := AdjControlTotals{RowCount: len(rows)}
	for _, r := range rows {
		t.QtyKg = t.QtyKg.Add(r.QtyKg)
		t.OldValue = t.OldValue.Add(r.OldValue.Decimal)
		t.NewValue = t.NewValue.Add(r.NewValue.Decimal)
		t.Delta = t.Delta.Add(r.Delta.Decimal)
		t.NotCoveredCount += btoi(r.HasFlag(AdjFlagNotCovered))
		t.RateGT20Count += btoi(r.HasFlag(AdjFlagRateGT20))
		t.PostedCnt += btoi(r.HasFlag(AdjFlagPosted))
	}
	return rows, t
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

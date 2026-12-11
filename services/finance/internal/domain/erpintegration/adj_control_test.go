package erpintegration

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func nd(s string) decimal.NullDecimal { return decimal.NewNullDecimal(decimal.RequireFromString(s)) }

func TestBuildAdjControl(t *testing.T) {
	in := []AdjControlInput{
		{TxnCode: "B", ItemCode: "POY1", GradeCode: "A", ShadeCode: "S", ItemCount: 2, QtyKg: decimal.RequireFromString("10.5"),
			AdjVal: nd("100"), StdRate: nd("21.123456"), PostedItems: 1},
		{TxnCode: "A", ItemCode: "XYZ1", ItemCount: 1, QtyKg: decimal.RequireFromString("3"), AdjVal: nd("5"), StdRate: nd("25")},
		{TxnCode: "A", ItemCode: "ACY9", ItemCount: 1, QtyKg: decimal.RequireFromString("2")},
	}
	rows, tot := BuildAdjControl(in, "")
	require.Len(t, rows, 3)
	assert.Equal(t, "ACY9", rows[0].ItemCode)
	assert.Equal(t, []string{AdjFlagNotCovered}, rows[0].Flags)
	assert.False(t, rows[0].NewValue.Valid)
	assert.Empty(t, rows[1].Flags, "XYZ not capped")
	assert.Equal(t, "75", rows[1].NewValue.Decimal.String())
	assert.Equal(t, "70", rows[1].Delta.Decimal.String())
	assert.Equal(t, []string{AdjFlagRateGT20, AdjFlagPosted}, rows[2].Flags)
	assert.Equal(t, "21.12346", rows[2].NewRate.Decimal.String())
	assert.Equal(t, "221.79633", rows[2].NewValue.Decimal.String()) // 10.5*21.12346
	assert.Equal(t, 3, tot.RowCount)
	assert.Equal(t, 1, tot.NotCoveredCount)
	assert.Equal(t, 1, tot.RateGT20Count)
	assert.Equal(t, 1, tot.PostedCnt)
	assert.Equal(t, "15.5", tot.QtyKg.String())
	assert.Equal(t, "105", tot.OldValue.String())

	for flag, n := range map[string]int{AdjFlagNotCovered: 1, AdjFlagRateGT20: 1, AdjFlagPosted: 1, "NOPE": 0} {
		got, tt := BuildAdjControl(in, flag)
		assert.Len(t, got, n, flag)
		assert.Equal(t, n, tt.RowCount, flag)
	}
}

func TestIsRateCapped(t *testing.T) {
	for c, want := range map[string]bool{"poy123": true, " HOY1": true, "MMK": true, "SPX": false, "PO": false} {
		assert.Equal(t, want, IsRateCapped(c), c)
	}
}

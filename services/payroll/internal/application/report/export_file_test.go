package report

import (
	"testing"
	"time"

	"github.com/shopspring/decimal"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
)

func TestFileNameSanitized(t *testing.T) {
	if got := fileName("reco", Query{Division: "SO\r\nLO\"x", YYMM: 202701}); got != "reco_SOLOx_202701.xlsx" {
		t.Fatal(got)
	}
}

func TestNewBankText(t *testing.T) {
	td := time.Date(2027, 1, 26, 0, 0, 0, 0, time.UTC)
	got := NewBankText(config.ReportConfig{CompanyName: "PT X", TransferFee: decimal.NewFromInt(2200), Letterhead: []string{"L1"}}, td)
	if got.CompanyName != "PT X" || got.Branch != "" || got.EscrowAccount != "" || !got.TransferDate.Equal(td) || !got.PeriodDate.Equal(td) ||
		!got.FeePerTransfer.Equal(decimal.NewFromInt(2200)) || len(got.Letterhead) != 1 {
		t.Fatalf("%+v", got)
	}
	// D-121 (2): branch, escrow account and signers come from the division row only.
	w := got.WithDivision(DivisionText{BankBranch: "SOLO", EscrowAccount: "9", Signer1Name: "A", Signer1Title: "a", Signer2Name: "B", Signer2Title: "b"})
	if w.Branch != "SOLO" || w.EscrowAccount != "9" || w.Signer1 != "A" || w.Title1 != "a" || w.Signer2 != "B" || w.Title2 != "b" ||
		w.CompanyName != "PT X" || !w.FeePerTransfer.Equal(decimal.NewFromInt(2200)) {
		t.Fatalf("%+v", w)
	}
}

package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"
)

// ReportConfig is the fixed text of the bank file (F-1, D-62 (3)): company letterhead, branch, escrow account, signers.
// It is read from PAYROLL_REPORT_* at runtime and never lives in the repository.
type ReportConfig struct {
	Letterhead      []string        // PAYROLL_REPORT_LETTERHEAD, lines separated by "|" (max 4 used)
	CompanyName     string          // PAYROLL_REPORT_COMPANY_NAME
	BankBranch      string          // PAYROLL_REPORT_BANK_BRANCH
	EscrowAccount   string          // PAYROLL_REPORT_ESCROW_ACCOUNT
	Signer1, Title1 string          // PAYROLL_REPORT_SIGNER1_NAME / _TITLE
	Signer2, Title2 string          // PAYROLL_REPORT_SIGNER2_NAME / _TITLE
	TransferFee     decimal.Decimal // PAYROLL_REPORT_TRANSFER_FEE, default 2200
}

// DefaultTransferFee is the Mandiri fee per transfer in IDR (F-1).
const DefaultTransferFee = "2200"

// LoadReport reads and validates the report text from the environment.
func LoadReport() (ReportConfig, error) {
	c := ReportConfig{
		CompanyName:   os.Getenv("PAYROLL_REPORT_COMPANY_NAME"),
		BankBranch:    os.Getenv("PAYROLL_REPORT_BANK_BRANCH"),
		EscrowAccount: os.Getenv("PAYROLL_REPORT_ESCROW_ACCOUNT"),
		Signer1:       os.Getenv("PAYROLL_REPORT_SIGNER1_NAME"),
		Title1:        os.Getenv("PAYROLL_REPORT_SIGNER1_TITLE"),
		Signer2:       os.Getenv("PAYROLL_REPORT_SIGNER2_NAME"),
		Title2:        os.Getenv("PAYROLL_REPORT_SIGNER2_TITLE"),
	}
	if lh := os.Getenv("PAYROLL_REPORT_LETTERHEAD"); lh != "" {
		c.Letterhead = strings.Split(lh, "|")
	}
	fee := os.Getenv("PAYROLL_REPORT_TRANSFER_FEE")
	if fee == "" {
		fee = DefaultTransferFee
	}
	var err error
	if c.TransferFee, err = decimal.NewFromString(fee); err != nil || c.TransferFee.IsNegative() {
		return c, fmt.Errorf("config: PAYROLL_REPORT_TRANSFER_FEE %q bukan angka >= 0", fee)
	}
	return c, c.Validate()
}

// Validate requires the text without which the bank letter would be incomplete.
func (c ReportConfig) Validate() error {
	var missing []string
	for _, f := range []struct{ name, v string }{
		{"PAYROLL_REPORT_COMPANY_NAME", c.CompanyName}, {"PAYROLL_REPORT_BANK_BRANCH", c.BankBranch},
		{"PAYROLL_REPORT_ESCROW_ACCOUNT", c.EscrowAccount}, {"PAYROLL_REPORT_SIGNER1_NAME", c.Signer1},
		{"PAYROLL_REPORT_SIGNER1_TITLE", c.Title1}, {"PAYROLL_REPORT_SIGNER2_NAME", c.Signer2},
		{"PAYROLL_REPORT_SIGNER2_TITLE", c.Title2},
	} {
		if strings.TrimSpace(f.v) == "" {
			missing = append(missing, f.name)
		}
	}
	if len(missing) > 0 {
		return errors.New("config: wajib diisi: " + strings.Join(missing, ", "))
	}
	return nil
}

// SlipRetainPDFEnv switches retain_pdf on (D-116 (6), 16§2.7): the password-protected slip PDF is kept encrypted in
// pyr_slip_pdf and reused for a later download/send of the same run. Default off.
const SlipRetainPDFEnv = "PAYROLL_SLIP_RETAIN_PDF"

// SlipRetainPDF reads PAYROLL_SLIP_RETAIN_PDF (strconv.ParseBool syntax: true/false/1/0); unset or empty = false. An
// unreadable value is an error rather than a silent off, so a typo in the deployment is noticed.
func SlipRetainPDF() (bool, error) {
	v := strings.TrimSpace(os.Getenv(SlipRetainPDFEnv))
	if v == "" {
		return false, nil
	}
	on, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("config: %s %q bukan boolean (true/false)", SlipRetainPDFEnv, v)
	}
	return on, nil
}

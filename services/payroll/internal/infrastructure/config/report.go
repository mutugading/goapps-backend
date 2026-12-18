package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/shopspring/decimal"
)

// ReportConfig is the company part of the bank file text (F-1, D-62 (3), D-121 (3)): letterhead, company name and transfer
// fee. It is read from PAYROLL_REPORT_* (Secret payroll-report-config) at runtime and never lives in the repository. The
// branch, escrow account and signers differ per division and live in pyr_report_division (D-121 (1)), not here.
type ReportConfig struct {
	Letterhead  []string        // PAYROLL_REPORT_LETTERHEAD, lines separated by "|" (max 4 used)
	CompanyName string          // PAYROLL_REPORT_COMPANY_NAME
	TransferFee decimal.Decimal // PAYROLL_REPORT_TRANSFER_FEE, default 2200
}

// DefaultTransferFee is the Mandiri fee per transfer in IDR (F-1).
const DefaultTransferFee = "2200"

// LoadReport reads and validates the company part of the report text from the environment.
func LoadReport() (ReportConfig, error) {
	c := ReportConfig{CompanyName: os.Getenv("PAYROLL_REPORT_COMPANY_NAME")}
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

// Validate requires the company text without which the bank letter would be incomplete. The per-division text is checked
// when the export reads its pyr_report_division row (D-121 (2)).
func (c ReportConfig) Validate() error {
	if strings.TrimSpace(c.CompanyName) == "" {
		return errors.New("config: wajib diisi: PAYROLL_REPORT_COMPANY_NAME")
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

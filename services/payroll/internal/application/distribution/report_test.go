package distribution

import (
	"bytes"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func sampleReport() BatchReport {
	return BatchReport{BatchID: 12, YYMM: 202701, Division: "SOLO", Status: "DONE", Total: 2, Sent: 1, Failed: 1, Rows: []ItemRow{
		{ItemID: 1, NIK: "N1", Nama: "Satu", Email: "s***@example.test", Status: "SENT", Attempts: 1, Message: "<m1@payroll>", Resend: "koreksi"},
		{ItemID: 2, NIK: "N2", Nama: "Dua", Status: "FAILED", LastError: "x", Message: "<m2@payroll>"},
	}}
}

func sheetRows(t *testing.T, b []byte) [][]string {
	t.Helper()
	f, err := excelize.OpenReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read only
	rows, err := f.GetRows("item")
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// The CLI workbook keeps Message-ID (byte-for-byte behavior of D-102 (2)); the API variant drops only that column.
func TestWriteReport_CLIKeepsMessageID_APIDropsIt(t *testing.T) {
	br := sampleReport()
	var cli, api bytes.Buffer
	if err := WriteReport(br, &cli); err != nil {
		t.Fatal(err)
	}
	if err := WriteExportReport(br, &api); err != nil {
		t.Fatal(err)
	}
	c, a := sheetRows(t, cli.Bytes()), sheetRows(t, api.Bytes())
	if got := strings.Join(c[3], "|"); got != "Item|NIK|Nama|Email (masked)|Status|Percobaan|Terkirim|Kesalahan terakhir|Message-ID|Alasan kirim ulang" {
		t.Fatalf("cli header: %s", got)
	}
	if got := strings.Join(a[3], "|"); got != "Item|NIK|Nama|Email (masked)|Status|Percobaan|Terkirim|Kesalahan terakhir|Alasan kirim ulang" {
		t.Fatalf("api header: %s", got)
	}
	if c[4][8] != "<m1@payroll>" || c[4][9] != "koreksi" {
		t.Fatalf("cli row: %v", c[4])
	}
	if a[4][8] != "koreksi" || len(a[4]) != 9 {
		t.Fatalf("api row: %v", a[4])
	}
	for _, row := range a {
		for _, cell := range row {
			if strings.Contains(cell, "payroll>") {
				t.Fatalf("Message-ID leaked: %v", row)
			}
		}
	}
}

func TestBatchReportCount(t *testing.T) {
	var br BatchReport
	for _, s := range []string{"SENT", "SENT", "FAILED", "FAILED_FINAL", "BLOCKED_NO_EMAIL", "BLOCKED_NO_PASSWORD", "EXCLUDED", "QUEUED", "BOUNCED"} {
		br.count(s)
	}
	if br.Sent != 2 || br.Failed != 2 || br.Blocked != 3 {
		t.Fatalf("%+v", br)
	}
}

func TestExportFileName(t *testing.T) {
	for name, c := range map[string]struct {
		br   BatchReport
		want string
	}{
		"period":  {BatchReport{BatchID: 12, YYMM: 202701, Division: "SOLO"}, "distribusi_SOLO_2701_batch12.xlsx"},
		"no yymm": {BatchReport{BatchID: 5, YYMM: 0, Division: "JAKARTA"}, "distribusi_JAKARTA_0_batch5.xlsx"},
		"unsafe":  {BatchReport{BatchID: 7, YYMM: 203712, Division: `A/B "C"`}, "distribusi_A_B__C__3712_batch7.xlsx"},
	} {
		if got := ExportFileName(c.br); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestExportReport_RejectsBadID(t *testing.T) {
	for _, id := range []int64{0, -1} {
		if _, err := (&Service{}).ExportReport(t.Context(), id); err == nil {
			t.Errorf("id %d accepted", id)
		}
	}
}

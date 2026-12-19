package etl

import (
	"errors"
	"strings"
	"testing"
)

const validateJSONOK = `{
 "company_id": 1, "yymm_from": 202601, "yymm_to": 202602,
 "periods": [
  {"yymm":202601,"division":"SOLO","detail_t":"1000.10","detail_p":"200.05","detail_lines":3,
   "head_tot_tunjangan":"1000.10","head_tot_potongan":"200.05","head_net_pay":"800.05","head_rows":2},
  {"yymm":202602,"division":"JAKARTA","detail_t":"5","detail_p":"0","detail_lines":1,
   "head_tot_tunjangan":"5","head_tot_potongan":"0","head_net_pay":"5","head_rows":1}
 ],
 "unmapped_legacy_lines": 0, "plaintext_pii_columns": [],
 "dump_compare": {"dump_periods":2,"db_periods":2,"matched_periods":2,"diffs":[]}
}`

func parse(t *testing.T, js string) []MigrationLogRow {
	t.Helper()
	_, rows, err := ParseValidateReport(strings.NewReader(js))
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestMigrationLog_PassingReport(t *testing.T) {
	rows := parse(t, validateJSONOK)
	if len(rows) != 2*2+2 {
		t.Fatalf("want 6 rows (2 periods x DETAIL/HEAD + UNMAPPED + PII), got %d", len(rows))
	}
	want := []string{"VALIDATE:202601:SOLO:DETAIL", "VALIDATE:202601:SOLO:HEAD", "VALIDATE:202602:JAKARTA:DETAIL",
		"VALIDATE:202602:JAKARTA:HEAD", "VALIDATE:202601-202602:ALL:UNMAPPED", "VALIDATE:202601-202602:ALL:PII"}
	for i, r := range rows {
		if r.Table != want[i] || !r.OK || len(r.Checksum) != 64 {
			t.Errorf("row %d = %+v, want table %s ok", i, r, want[i])
		}
	}
	if rows[0].SrcRows != 3 || rows[0].DstRows != 3 || rows[1].SrcRows != 2 || rows[1].DstRows != 2 {
		t.Errorf("row counts: %+v %+v", rows[0], rows[1])
	}
	// Deterministic: same report, same checksums.
	again := parse(t, validateJSONOK)
	for i := range rows {
		if rows[i].Checksum != again[i].Checksum {
			t.Errorf("checksum not deterministic for %s", rows[i].Table)
		}
	}
}

func TestMigrationLog_FailingReport(t *testing.T) {
	js := strings.Replace(validateJSONOK, `"diffs":[]`, `"diffs":[{"yymm":202601,"division":"SOLO","field":"detail_t","db":"1000.10","dump":"1001.10","delta":"1.00"}]`, 1)
	js = strings.Replace(js, `"unmapped_legacy_lines": 0`, `"unmapped_legacy_lines": 4`, 1)
	rows := parse(t, js)
	ok := map[string]bool{}
	for _, r := range rows {
		ok[r.Table] = r.OK
	}
	if ok["VALIDATE:202601:SOLO:DETAIL"] || !ok["VALIDATE:202601:SOLO:HEAD"] || !ok["VALIDATE:202602:JAKARTA:DETAIL"] {
		t.Errorf("only SOLO DETAIL must fail: %v", ok)
	}
	if ok["VALIDATE:202601-202602:ALL:UNMAPPED"] || !ok["VALIDATE:202601-202602:ALL:PII"] {
		t.Errorf("UNMAPPED must fail, PII pass: %v", ok)
	}
	for _, r := range rows {
		if r.Table == "VALIDATE:202601-202602:ALL:UNMAPPED" && r.DstRows != 4 {
			t.Errorf("unmapped count in dst_rows: %+v", r)
		}
		if r.Table == "VALIDATE:202601:SOLO:DETAIL" {
			if r.SrcRows != 3 || !strings.Contains(r.Payload, `"dump":"1001.10"`) {
				t.Errorf("diff kept in payload: %+v", r)
			}
			if r.Checksum == parse(t, validateJSONOK)[0].Checksum {
				t.Errorf("failing row must hash differently from the passing one")
			}
		}
	}
}

func TestMigrationLog_DumpOnlyPeriod(t *testing.T) {
	js := strings.Replace(validateJSONOK, `"diffs":[]`, `"diffs":[{"yymm":202603,"division":"SOLO","field":"head_rows","db":"0","dump":"7","delta":"7","where":"dump_only"}]`, 1)
	rows := parse(t, js)
	found := false
	for _, r := range rows {
		if r.Table == "VALIDATE:202603:SOLO:HEAD" {
			found = true
			if r.OK || r.SrcRows != 7 || r.DstRows != 0 {
				t.Errorf("dump-only period: %+v", r)
			}
		}
	}
	if !found {
		t.Error("period present only in the dump must still be logged")
	}
}

func TestMigrationLog_RejectsWithoutDump(t *testing.T) {
	js := strings.Replace(validateJSONOK, `"dump_compare": {"dump_periods":2,"db_periods":2,"matched_periods":2,"diffs":[]}`, `"x":1`, 1)
	_, _, err := ParseValidateReport(strings.NewReader(js))
	if !errors.Is(err, ErrNoDumpCompare) {
		t.Fatalf("want ErrNoDumpCompare, got %v", err)
	}
}

func TestMigrationLog_RejectsLongName(t *testing.T) {
	js := strings.Replace(validateJSONOK, `"division":"SOLO"`, `"division":"`+strings.Repeat("D", 50)+`"`, 1)
	_, _, err := ParseValidateReport(strings.NewReader(js))
	if err == nil || !strings.Contains(err.Error(), "varchar(60)") {
		t.Fatalf("want too-long rejection, got %v", err)
	}
}

func TestMigrationLog_RejectsUnknownFigure(t *testing.T) {
	js := strings.Replace(validateJSONOK, `"diffs":[]`, `"diffs":[{"yymm":202601,"division":"SOLO","field":"nik_amount","db":"1","dump":"2"}]`, 1)
	if _, _, err := ParseValidateReport(strings.NewReader(js)); err == nil {
		t.Fatal("unknown figure must be rejected")
	}
}

// No NIK / per-person amount can reach a row: every payload is built from the aggregate fields only.
func TestMigrationLog_NoPersonalData(t *testing.T) {
	js := strings.Replace(validateJSONOK, `"periods": [`, `"nik":"V00001","employees":[{"nik":"V00001","net":"99"}],"periods": [`, 1)
	for _, r := range parse(t, js) {
		if strings.Contains(r.Payload, "V00001") || strings.Contains(strings.ToLower(r.Payload), "nik") || strings.Contains(r.Table, "V00001") {
			t.Errorf("personal data leaked in %s: %s", r.Table, r.Payload)
		}
	}
}

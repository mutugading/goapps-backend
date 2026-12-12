package report

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
)

// keyCSVSHA256 is the audit key holding the sha256 of the Orion CSV (D-96 (4)); the key is in the audit allowlist.
const keyCSVSHA256 = "csv_sha256"

// glUploadCols is the 13-column header of SALARY001 (11§4.4), shared by the xlsx sheet `upload` and the Orion CSV
// so the two files cannot drift apart.
var glUploadCols = []string{"No.", "Processing Month", "Dept", "Status", "Level Status", "MGT MB Contract", "Main Account",
	"Sub Account", "Dr / Cr", "Description", "FC Amount", "Exchange Rate", "LC Amount"}

// glUploadHeader is glUploadCols as cell values for sheetWriter.put.
func glUploadHeader() []any {
	h := make([]any, len(glUploadCols))
	for i, c := range glUploadCols {
		h[i] = c
	}
	return h
}

// WriteGLCSV writes the Orion import CSV of the journal (11§4.4, D-96 (1)(3)): RFC 4180 with CRLF, comma separator,
// UTF-8 without BOM, one header row (no title rows) and the rows of sheet `upload` in the same order. Empty Dept/Sub
// are empty fields; FC and LC have 2 decimals, the exchange rate is written in full (never rounded).
func WriteGLCSV(j GLJournal, w io.Writer) error {
	cw := csv.NewWriter(w)
	cw.UseCRLF = true
	if err := cw.Write(glUploadCols); err != nil {
		return fmt.Errorf("write csv header: %w", err)
	}
	ym, rate := strconv.Itoa(j.YYMM), j.Rate.String()
	for i, r := range j.Rows {
		rec := []string{strconv.Itoa(i + 1), ym, r.Dept, r.Group, r.Group, r.MGTMB(), r.Main, r.Sub, r.DrCr, r.Desc,
			r.FC.StringFixed(2), rate, r.LC.StringFixed(2)}
		if err := cw.Write(rec); err != nil {
			return fmt.Errorf("write csv row %d: %w", i+1, err)
		}
	}
	cw.Flush()
	return cw.Error()
}

// RenderGL renders the workbook and, when withCSV, the Orion CSV of the same journal. With the CSV, the sha256 of its
// bytes is stored in extra["csv_sha256"] (the Query.Extra map of ExportGL, merged into the audit row, D-96 (4)); the
// hash ExportGL records in pyr_gl_export stays the one of the xlsx (the caller returns xlsx).
func RenderGL(j GLJournal, withCSV bool, extra map[string]any) (xlsx, csvOut []byte, err error) {
	var x bytes.Buffer
	if err := WriteGL(j, &x); err != nil {
		return nil, nil, err
	}
	if !withCSV {
		return x.Bytes(), nil, nil
	}
	var c bytes.Buffer
	if err := WriteGLCSV(j, &c); err != nil {
		return nil, nil, err
	}
	sum := sha256.Sum256(c.Bytes())
	extra[keyCSVSHA256] = hex.EncodeToString(sum[:])
	return x.Bytes(), c.Bytes(), nil
}

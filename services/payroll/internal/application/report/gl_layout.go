package report

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
)

// GL export layout (11§4.4, D-98 (6)): the order and the header texts of the 13 columns shared by sheet `upload` of
// the xlsx and the Orion CSV (D-96 (3)). The layout lives in payroll.pyr_gl_export_layout (read-only for payroll_app;
// edited by the DBA with SQL). Only order and header text are configurable: every column holds the fixed field of its
// key, so the cell contents never change.

// GLLayoutInvalid is the problem code of a layout that does not hold each of the 13 keys exactly once (no silent
// fallback to the default layout).
const GLLayoutInvalid = "GL_LAYOUT_INVALID"

// Field keys of the 13 columns of SALARY001 (11§4.4).
const (
	glFieldNo     = "no"
	glFieldYYMM   = "yymm"
	glFieldDept   = "dept"
	glFieldStatus = "status"
	glFieldLevel  = "level"
	glFieldCost   = "cost"
	glFieldMain   = "main"
	glFieldSub    = "sub"
	glFieldDrCr   = "drcr"
	glFieldDesc   = "desc"
	glFieldFC     = "fc"
	glFieldRate   = "rate"
	glFieldLC     = "lc"
)

// glFieldKeys are the fixed keys in the default (SALARY001) order.
var glFieldKeys = []string{glFieldNo, glFieldYYMM, glFieldDept, glFieldStatus, glFieldLevel, glFieldCost, glFieldMain,
	glFieldSub, glFieldDrCr, glFieldDesc, glFieldFC, glFieldRate, glFieldLC}

// glUploadCols is the default header of the 13 columns of SALARY001 (11§4.4), in the order of glFieldKeys; it is
// also the seed of pyr_gl_export_layout.
var glUploadCols = []string{"No.", "Processing Month", "Dept", "Status", "Level Status", "MGT MB Contract", "Main Account",
	"Sub Account", "Dr / Cr", "Description", "FC Amount", "Exchange Rate", "LC Amount"}

// GLLayoutCol is one column of the layout: the field it holds and its header text.
type GLLayoutCol struct{ Key, Header string }

// GLLayout is the ordered column list of the `upload` sheet / CSV. A valid layout has exactly the 13 keys, each once.
type GLLayout []GLLayoutCol

// DefaultGLLayout is the SALARY001 layout (the seed of the table): the output of the fixed layout before D-98 (6).
func DefaultGLLayout() GLLayout {
	l := make(GLLayout, len(glFieldKeys))
	for i, k := range glFieldKeys {
		l[i] = GLLayoutCol{Key: k, Header: glUploadCols[i]}
	}
	return l
}

// Validate checks that the layout has exactly the 13 known keys, each once, with a non-empty header. The error is a
// *GLError with code GL_LAYOUT_INVALID (BUSINESS_RULE at the API).
func (l GLLayout) Validate() error {
	known := make(map[string]bool, len(glFieldKeys))
	for _, k := range glFieldKeys {
		known[k] = false
	}
	var dup, unknown, blank []string
	for _, c := range l {
		seen, ok := known[c.Key]
		switch {
		case !ok:
			unknown = append(unknown, c.Key)
		case seen:
			dup = append(dup, c.Key)
		default:
			known[c.Key] = true
		}
		if strings.TrimSpace(c.Header) == "" {
			blank = append(blank, c.Key)
		}
	}
	var missing []string
	for _, k := range glFieldKeys {
		if !known[k] {
			missing = append(missing, k)
		}
	}
	if len(missing)+len(dup)+len(unknown)+len(blank) == 0 && len(l) == len(glFieldKeys) {
		return nil
	}
	return glFail(GLLayoutInvalid, "layout %d kolom: hilang [%s], ganda [%s], tak dikenal [%s], header kosong [%s]",
		len(l), strings.Join(missing, ","), strings.Join(dup, ","), strings.Join(unknown, ","), strings.Join(blank, ","))
}

// Headers are the header texts in column order.
func (l GLLayout) Headers() []string {
	h := make([]string, len(l))
	for i, c := range l {
		h[i] = c.Header
	}
	return h
}

// headerCells is Headers as cell values for sheetWriter.put.
func (l GLLayout) headerCells() []any {
	h := make([]any, len(l))
	for i, c := range l {
		h[i] = c.Header
	}
	return h
}

// xlsxRow is row no (1-based) of sheet `upload` in column order: typed cells, empty Dept/Sub as empty cells.
func (l GLLayout) xlsxRow(j GLJournal, no int, r GLRow) []any {
	out := make([]any, len(l))
	for i, c := range l {
		switch c.Key {
		case glFieldNo:
			out[i] = no
		case glFieldYYMM:
			out[i] = j.YYMM
		case glFieldDept:
			out[i] = optStr(r.Dept)
		case glFieldStatus, glFieldLevel:
			out[i] = r.Group
		case glFieldCost:
			out[i] = r.MGTMB()
		case glFieldMain:
			out[i] = r.Main
		case glFieldSub:
			out[i] = optStr(r.Sub)
		case glFieldDrCr:
			out[i] = r.DrCr
		case glFieldDesc:
			out[i] = r.Desc
		case glFieldFC:
			out[i] = r.FC
		case glFieldRate:
			out[i] = j.Rate
		case glFieldLC:
			out[i] = r.LC
		}
	}
	return out
}

// csvRow is the same row as text for the Orion CSV: FC and LC have 2 decimals, the rate is written in full.
func (l GLLayout) csvRow(j GLJournal, no int, r GLRow) []string {
	out := make([]string, len(l))
	for i, c := range l {
		switch c.Key {
		case glFieldNo:
			out[i] = strconv.Itoa(no)
		case glFieldYYMM:
			out[i] = strconv.Itoa(j.YYMM)
		case glFieldDept:
			out[i] = r.Dept
		case glFieldStatus, glFieldLevel:
			out[i] = r.Group
		case glFieldCost:
			out[i] = r.MGTMB()
		case glFieldMain:
			out[i] = r.Main
		case glFieldSub:
			out[i] = r.Sub
		case glFieldDrCr:
			out[i] = r.DrCr
		case glFieldDesc:
			out[i] = r.Desc
		case glFieldFC:
			out[i] = r.FC.StringFixed(2)
		case glFieldRate:
			out[i] = j.Rate.String()
		case glFieldLC:
			out[i] = r.LC.StringFixed(2)
		}
	}
	return out
}

// layoutOrDefault is the layout a writer uses: the journal's own (set by BuildGL from the DB layout), or the default
// for a journal built without one. A layout that is present but invalid is an error.
func (j GLJournal) layoutOrDefault() (GLLayout, error) {
	if len(j.Layout) == 0 {
		return DefaultGLLayout(), nil
	}
	if err := j.Layout.Validate(); err != nil {
		return nil, err
	}
	return j.Layout, nil
}

const glLayoutSQL = `SELECT pgl_field_key, pgl_header FROM payroll.pyr_gl_export_layout WHERE pgl_journal_type = $1 ORDER BY pgl_position`

// loadGLLayout reads the GAJI layout in the transaction of the export/preview. An empty or broken table is a
// GL_LAYOUT_INVALID *GLError, never the default.
func loadGLLayout(ctx context.Context, tx *sql.Tx) (GLLayout, error) {
	rows, err := tx.QueryContext(ctx, glLayoutSQL, journalGaji)
	if err != nil {
		return nil, fmt.Errorf("read gl layout: %w", err)
	}
	defer closeRows(rows)
	var l GLLayout
	for rows.Next() {
		var c GLLayoutCol
		if err := rows.Scan(&c.Key, &c.Header); err != nil {
			return nil, fmt.Errorf("scan gl layout: %w", err)
		}
		l = append(l, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read gl layout: %w", err)
	}
	if err := l.Validate(); err != nil {
		return nil, err
	}
	return l, nil
}

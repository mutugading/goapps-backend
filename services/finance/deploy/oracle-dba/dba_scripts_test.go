package oracledba_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// packageFiles may contain DML on legacy OT_ADJ_* tables and package COMMIT logic.
var packageFiles = map[string]bool{
	"M-ERP-1c_pkg_goapps_adj.sql": true,
	"G-1c_pkg_gap_adj.sql":        true,
}

// Files that intentionally have no rollback twin (read-only, or backups are kept).
var noRollbackTwin = map[string]bool{
	"00_preflight_readonly.sql":       true,
	"99_verify_readonly.sql":          true,
	"M-ERP-3_operating_agreement.sql": true,
	"M-ERP-4a_backup_ddl.sql":         true,
	"G-00_preflight_readonly.sql":     true,
	"G-99_verify_readonly.sql":        true,
}

var (
	reCreate = regexp.MustCompile(`(?i)\bCREATE\s+(TABLE|INDEX|UNIQUE\s+INDEX|SEQUENCE|USER)\b`)
	reDrop   = regexp.MustCompile(`(?i)\b(DROP|TRUNCATE)\s+(?:(?:TABLE|VIEW|SEQUENCE|TRIGGER|PACKAGE|INDEX|USER|SYNONYM)\s+)?("?[A-Za-z0-9_$.]+)?`)
	// reNeverDrop: user rule, absolute. No table/user/sequence is ever dropped, and no
	// table is ever emptied, anywhere in the pack (rollbacks included). Applies to every file.
	reNeverDrop = regexp.MustCompile(`(?i)\b(DROP\s+(TABLE|USER|SEQUENCE|TRIGGER|INDEX)|TRUNCATE\s+TABLE|DELETE\s+FROM)\b`)
	reLegacyDML = regexp.MustCompile(`(?i)\b(DELETE\s+FROM|MERGE\s+INTO|INSERT\s+INTO|UPDATE)\s+(?:MGTDAT\.)?(OT_|OM_|MGT_|IM_)[A-Za-z0-9_]*`)
	reIdent     = regexp.MustCompile(`(?i)IDENTIFIED\s+BY\s+(\S+)`)
	reCommit    = regexp.MustCompile(`(?im)^\s*COMMIT\s*;`)
	reLineCmt   = regexp.MustCompile(`--.*`)
)

// dropAllow lists the only DROP targets: new code objects that hold no data.
var dropAllow = []string{"V_GOAPPS_", "PKG_GOAPPS_ADJ", "PKG_GAP_ADJ"}

func stripComments(s string) string { return reLineCmt.ReplaceAllString(s, "") }

// checkScript returns one "rule: detail" message per violation of the DBA script lint (S-T5).
func checkScript(name, content string, isRollback bool) []string {
	var v []string
	lines := strings.Split(content, "\n")
	head := strings.ToLower(strings.Join(lines[:min(30, len(lines))], "\n"))
	for _, labels := range [][]string{{"purpose"}, {"schema"}, {"executing role", "executed by", "role"}, {"rollback"}} {
		ok := false
		for _, l := range labels {
			ok = ok || strings.Contains(head, l)
		}
		if !ok {
			v = append(v, "header: missing "+labels[0])
		}
	}
	code := stripComments(content)
	codeLines := strings.Split(code, "\n")

	for i, l := range codeLines {
		if reCreate.MatchString(l) {
			win := strings.Join(codeLines[i:min(i+40, len(codeLines))], "\n")
			if !strings.Contains(win, "-955") && !strings.Contains(win, "-1920") {
				v = append(v, "create: unguarded CREATE at line "+strconv.Itoa(i+1))
			}
		}
	}

	if m := reNeverDrop.FindString(code); m != "" {
		v = append(v, "never-drop: forbidden statement "+strings.ToUpper(m))
	}
	for _, m := range reDrop.FindAllStringSubmatch(code, -1) {
		if !isRollback {
			v = append(v, "drop: "+strings.ToUpper(m[1])+" outside *_rollback.sql")
			continue
		}
		target := strings.ToUpper(strings.Trim(m[2], `"`))
		if i := strings.LastIndex(target, "."); i >= 0 {
			target = target[i+1:]
		}
		allowed := false
		for _, a := range dropAllow {
			allowed = allowed || strings.Contains(target, a)
		}
		if !allowed {
			v = append(v, "drop-target: not in allowlist: "+target)
		}
	}

	if !packageFiles[name] && reLegacyDML.MatchString(code) {
		v = append(v, "legacy-dml: DML on legacy table outside a package file")
	}
	for _, m := range reIdent.FindAllStringSubmatch(code, -1) {
		if !strings.Contains(m[1], "&") {
			v = append(v, "password: literal IDENTIFIED BY")
		}
	}
	if !strings.Contains(strings.ToUpper(content), "WHENEVER SQLERROR") {
		v = append(v, "whenever: missing WHENEVER SQLERROR")
	}
	if !packageFiles[name] && reCommit.MatchString(code) {
		v = append(v, "commit: COMMIT outside package")
	}
	return v
}

func TestDBAScripts(t *testing.T) {
	files, err := filepath.Glob("*.sql")
	require.NoError(t, err)
	require.NotEmpty(t, files)
	for _, f := range files {
		t.Run(f, func(t *testing.T) {
			b, err := os.ReadFile(f)
			require.NoError(t, err)
			isRB := strings.HasSuffix(f, "_rollback.sql")
			assert.Empty(t, checkScript(f, string(b), isRB))
			if !isRB && !noRollbackTwin[f] {
				_, err := os.Stat(strings.TrimSuffix(f, ".sql") + "_rollback.sql")
				assert.NoError(t, err, "rollback twin missing")
			}
		})
	}
}

func TestBadFixtureIsRejected(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "bad_script.sql"))
	require.NoError(t, err)
	got := checkScript("bad_script.sql", string(b), false)
	kinds := map[string]bool{}
	for _, m := range got {
		kinds[strings.SplitN(m, ":", 2)[0]] = true
	}
	assert.GreaterOrEqual(t, len(kinds), 5, "violations: %v", got)
}

var (
	// reGapForbidden: the GAP_ pack must not touch the old *GOAPPS* objects, the legacy
	// std cost table, the GOAPPS_IF user, or DBA_* views (MGTDAT may lack access).
	reGapForbidden = regexp.MustCompile(`(?i)(CST_GOAPPS|PKG_GOAPPS|SEQ_GOAPPS|OT_STD_COST_PRODUCTS_MGT|GOAPPS_IF|\bDBA_)`)
	reGapNamed     = regexp.MustCompile(`(?i)\b(?:CONSTRAINT|INDEX)\s+(?:MGTDAT\.)?([A-Za-z0-9_$]+)`)
)

func TestGapPackIsolated(t *testing.T) {
	files, err := filepath.Glob("G-*.sql")
	require.NoError(t, err)
	require.Len(t, files, 6)
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		code := stripComments(string(b))
		assert.Empty(t, reGapForbidden.FindAllString(code, -1), f)
		if f == "G-1a_gap_tables.sql" {
			names := reGapNamed.FindAllStringSubmatch(code, -1)
			assert.Len(t, names, 11, "9 named constraints + 2 CREATE INDEX in G-1a")
			for _, m := range names {
				assert.True(t, strings.HasPrefix(strings.ToUpper(m[1]), "GAP_"), "%s: %s", f, m[1])
			}
		}
	}
}

// reFirstStmt marks the first SQL/PLSQL statement; the header above it must be pure comments.
var reFirstStmt = regexp.MustCompile(`(?i)^\s*(CREATE|SELECT|DECLARE|BEGIN|ALTER)\b`)

// sqlplusLine is a client command that is allowed in the header area (and commented in DataGrip copies).
var reSqlplusLine = regexp.MustCompile(`(?i)^\s*(WHENEVER|SET|PROMPT|DEFINE)\b`)

func TestGapHeaderLinesAreComments(t *testing.T) {
	files, err := filepath.Glob("G-*.sql")
	require.NoError(t, err)
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		for i, l := range strings.Split(string(b), "\n") {
			if reFirstStmt.MatchString(l) {
				break
			}
			tl := strings.TrimSpace(l)
			if tl == "" || strings.HasPrefix(tl, "--") || reSqlplusLine.MatchString(l) {
				continue
			}
			t.Errorf("%s:%d: header line is not a comment: %q", f, i+1, l)
		}
	}
}

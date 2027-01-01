package etl

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

// T248b (e), D-134 (5): fn_ytd_subject as payroll_app with real RLS (no owner bypass), scope JAKARTA only. Synthetic hashes 0x66xx.
//   - S-1 / S-2 (JAKARTA, one NPWP 15 digits, two different KTPs: the link is symmetric, unlike the prev chain): both sides of a conflict pair are targets of the same call, each is split
//     to itself and carries the same counters;
//   - S-3 (JAKARTA) + S-4 (SOLO, invisible to the caller): the conflict (two 16-digit NPWPs, same KTP) exists only through the
//     placement RLS hides, fn_ytd_conflicts (SECURITY DEFINER) still counts it, so S-3 is split instead of summed wrongly;
//   - S-5 / S-6 (JAKARTA, same KTP): no conflict, one subject of two members, counters 0.
func TestFnYTDSubject_AppRLS_Jakarta(t *testing.T) {
	ctx := context.Background()
	type emp struct{ nik, div, npwp, ktp, kind string }
	emps := []emp{
		{nik: "S-1", div: "JAKARTA", npwp: `\x6611`, ktp: `\x6612`, kind: "15"},
		{nik: "S-2", div: "JAKARTA", npwp: `\x6611`, ktp: `\x6613`, kind: "15"},
		{nik: "S-3", div: "JAKARTA", npwp: `\x6621`, ktp: `\x6623`, kind: "16"},
		{nik: "S-4", div: "SOLO", npwp: `\x6622`, ktp: `\x6623`, kind: "16"},
		{nik: "S-5", div: "JAKARTA", ktp: `\x6631`},
		{nik: "S-6", div: "JAKARTA", ktp: `\x6631`},
	}
	lit := func(s string) string {
		if s == "" {
			return "NULL"
		}
		return "'" + s + "'"
	}
	t.Cleanup(func() {
		_, _ = ownDB.Exec(`DELETE FROM payroll.pyr_employee WHERE pe_company_id = 1 AND pe_nik LIKE 'S-%'`) //nolint:errcheck // best effort
	})
	for _, e := range emps {
		kind := "NULL"
		if e.kind != "" {
			kind = e.kind
		}
		q := `INSERT INTO payroll.pyr_employee (pe_company_id, pe_nik, pe_division, pe_nama, pe_level, pe_tax_id, pe_sts_payroll,
		  pe_orion_sub_acnt, pe_npwp_hash, pe_ktp_hash, pe_npwp_kind)
		  VALUES (1,'` + e.nik + `','` + e.div + `','` + e.nik + `','Staff','TK',2,'` + e.nik + `',` + lit(e.npwp) + `,` + lit(e.ktp) + `,` + kind + `)`
		if _, err := ownDB.Exec(q); err != nil {
			t.Fatalf("seed %s: %v", e.nik, err)
		}
	}
	raw, err := sql.Open("pgx", appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	app := postgres.NewDBFromSQL(raw)

	// root NIK -> "member NIKs|members/npwp16/ktp/kind_null", one call for every JAKARTA target
	got := map[string]string{}
	var visibleSolo int
	err = app.ScopedTx(asScopes(t, "JAKARTA"), func(tx *sql.Tx) error {
		if e := tx.QueryRowContext(ctx, `SELECT count(*) FROM payroll.pyr_employee WHERE pe_company_id = 1 AND pe_nik = 'S-4'`).Scan(&visibleSolo); e != nil {
			return e
		}
		rows, e := tx.QueryContext(ctx, `
		  SELECT r.pe_nik, m.pe_nik, s.c_members, s.c_npwp16, s.c_ktp, s.c_kind_null
		  FROM payroll.fn_ytd_subject(1::smallint, ARRAY(SELECT pe_id FROM payroll.pyr_employee WHERE pe_company_id = 1 AND pe_nik LIKE 'S-%'), 20, true) s
		  JOIN payroll.pyr_employee r ON r.pe_id = s.root_id JOIN payroll.pyr_employee m ON m.pe_id = s.m_id`)
		if e != nil {
			return e
		}
		defer func() { _ = rows.Close() }()
		members := map[string][]string{}
		counters := map[string]string{}
		for rows.Next() {
			var root, m string
			var cm, cn, ck, cz int
			if e = rows.Scan(&root, &m, &cm, &cn, &ck, &cz); e != nil {
				return e
			}
			members[root] = append(members[root], m)
			counters[root] = fmt.Sprintf("%d/%d/%d/%d", cm, cn, ck, cz)
		}
		for root, ms := range members {
			sort.Strings(ms)
			got[root] = strings.Join(ms, ",") + "|" + counters[root]
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if visibleSolo != 0 {
		t.Fatalf("payroll_app with scope JAKARTA sees the SOLO placement (%d): RLS is not in effect", visibleSolo)
	}
	want := map[string]string{
		"S-1": "S-1|2/0/2/0", // conflict pair, both sides split to themselves with the same counters
		"S-2": "S-2|2/0/2/0",
		"S-3": "S-3|2/2/1/0", // the SOLO member is hidden by RLS but counted by the definer function
		"S-5": "S-5,S-6|0/0/0/0",
		"S-6": "S-5,S-6|0/0/0/0",
	}
	if len(got) != len(want) {
		t.Errorf("roots = %v, want %v", got, want)
	}
	for root, w := range want {
		if got[root] != w {
			t.Errorf("root %s = %q, want %q", root, got[root], w)
		}
	}
}

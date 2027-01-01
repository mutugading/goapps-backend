// Package main is the payroll admin CLI (D-133 (3), T243): master data that lives in GoApps and has no UI yet. Run by IT
// as payroll_app with an explicit actor (an IAM user_id registered in pyr_user_scope, verified by connectAs); every change is audited and needs a second person (4-eyes).
//
//	payroll-admin gl-setup list|pending|upsert|disable|approve|reject
//	payroll-admin dept-cost-group list|pending|add|remove|approve|reject   (daftar departemen MB, D-133 (2), T245)
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib" // driver

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/glsetup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/apperr"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

const usage = `usage:
  payroll-admin gl-setup list    -division SOLO [-journal GAJI] [-group G] [-component T001] [-at 202701] -actor U -dsn <payroll_app dsn>
  payroll-admin gl-setup pending -division SOLO [-status PENDING|APPLIED|REJECTED] -actor U -dsn ...
  payroll-admin gl-setup upsert  -division SOLO -journal GAJI -group Operator [-cost MGT|MB|CONTRACT] (-component T001 | -kind PAYABLE)
                                 -main 405300 [-sub 405301] -drcr D [-desc T] [-sub-from-employee] -effective 202701 -reason "..." -actor U -dsn ...
  payroll-admin gl-setup disable -division SOLO -journal GAJI -group Operator [-cost ..] (-component .. | -kind PAYABLE) -effective 202701 -reason "..." -actor U -dsn ...
  payroll-admin gl-setup approve -division SOLO -id N [-note T] -actor <user_id orang lain> -dsn ...   (4-eyes: bukan pengaju)
  payroll-admin gl-setup reject  -division SOLO -id N -note T -actor U -dsn ...
upsert/disable hanya mengajukan; baris setup berubah setelah approve. Versi baru berlaku mulai -effective (harus sesudah periode APPROVED/CLOSED terakhir).

  payroll-admin dept-cost-group list    -division SOLO -actor U -dsn <payroll_app dsn>
  payroll-admin dept-cost-group pending -division SOLO [-status PENDING|APPLIED|REJECTED] -actor U -dsn ...
  payroll-admin dept-cost-group add     -division SOLO -dept MB -reason "..." -actor U -dsn ...
  payroll-admin dept-cost-group remove  -division SOLO -dept MB -reason "..." -actor U -dsn ...
  payroll-admin dept-cost-group approve -division SOLO -id N [-note T] -actor <user_id orang lain> -dsn ...   (4-eyes: bukan pengaju)
  payroll-admin dept-cost-group reject  -division SOLO -id N -note T -actor U -dsn ...
add/remove hanya mengajukan; daftar MB berubah setelah approve. Grup biaya karyawan baru berubah pada sync karyawan berikutnya.`

func main() {
	if len(os.Args) < 3 || (os.Args[1] != "gl-setup" && os.Args[1] != "dept-cost-group") {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, run := os.Args[1], glSetup
	if cmd == "dept-cost-group" {
		run = deptCostGroup
	}
	if err := run(context.Background(), os.Args[2], os.Args[3:], os.Stdout); err != nil {
		var ae *apperr.Error
		if errors.As(err, &ae) {
			fmt.Fprintf(os.Stderr, "%s %s: [%s] %s %v\n", cmd, os.Args[2], ae.Code, ae.Message, ae.Details)
		} else {
			fmt.Fprintln(os.Stderr, cmd+" "+os.Args[2]+":", err)
		}
		os.Exit(1)
	}
}

type opts struct {
	division, journal, group, cost, component, kind, main, sub, drcr, desc, reason, note, actor, status string
	company, effective, at                                                                              int
	id                                                                                                  int64
	subFromEmp                                                                                          bool
	dsn                                                                                                 *string
}

func parseFlags(sub string, args []string) (*opts, error) {
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	o := &opts{}
	fs.StringVar(&o.division, "division", "", "divisi (wajib)")
	fs.IntVar(&o.company, "company", 1, "pyr_company.pco_company_id")
	fs.StringVar(&o.journal, "journal", "", "GAJI|THR|BONUS")
	fs.StringVar(&o.group, "group", "", "gl_group (mis. Operator, Executive)")
	fs.StringVar(&o.cost, "cost", "", "cost group MGT|MB|CONTRACT; kosong = semua")
	fs.StringVar(&o.component, "component", "", "kode komponen (mis. T001); kosong untuk PAYABLE")
	fs.StringVar(&o.kind, "kind", "", "COMPONENT (default bila -component diisi) atau PAYABLE")
	fs.StringVar(&o.main, "main", "", "akun main")
	fs.StringVar(&o.sub, "sub", "", "akun sub")
	fs.StringVar(&o.drcr, "drcr", "", "D atau C")
	fs.StringVar(&o.desc, "desc", "", "deskripsi baris jurnal")
	fs.BoolVar(&o.subFromEmp, "sub-from-employee", false, "sub akun = sub akun karyawan (Employee Balance)")
	fs.IntVar(&o.effective, "effective", 0, "periode efektif yymm")
	fs.StringVar(&o.reason, "reason", "", "alasan perubahan (wajib untuk upsert/disable)")
	fs.StringVar(&o.note, "note", "", "catatan keputusan")
	fs.StringVar(&o.status, "status", "", "filter pending: PENDING|APPLIED|REJECTED")
	fs.IntVar(&o.at, "at", 0, "list: hanya versi aktif pada yymm ini")
	fs.Int64Var(&o.id, "id", 0, "id pengajuan")
	fs.StringVar(&o.actor, "actor", "", "user_id IAM aktor, harus terdaftar di pyr_user_scope dengan scope divisi ini (wajib; pengaju dan penyetuju harus orang berbeda)")
	o.dsn = cliutil.SecretString(fs, "dsn", "DSN role payroll_app", "PAYROLL_APP_DSN")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if o.division == "" || strings.TrimSpace(o.actor) == "" || *o.dsn == "" {
		return nil, errors.New("-division, -actor, dan -dsn (atau PAYROLL_APP_DSN) wajib")
	}
	o.division = strings.ToUpper(o.division)
	return o, nil
}

func (o *opts) key() glsetup.Key {
	kind := strings.ToUpper(o.kind)
	if kind == "" && o.component != "" {
		kind = glsetup.KindComponent
	}
	return glsetup.Key{Division: o.division, Journal: o.journal, Group: o.group, CostGroup: o.cost, ComponentCode: o.component, Kind: kind}
}

func glSetup(ctx context.Context, sub string, args []string, out io.Writer) error {
	switch sub {
	case cmdList, cmdPending, cmdUpsert, cmdDisable, cmdApprove, cmdReject:
	default:
		return fmt.Errorf("subperintah %q tidak dikenal\n%s", sub, usage)
	}
	o, err := parseFlags(sub, args)
	if err != nil {
		return err
	}
	ctx, db, closeDB, err := connectAs(ctx, *o.dsn, o.actor, o.company, o.division)
	if err != nil {
		return err
	}
	defer closeDB()
	return runGlSetup(ctx, glsetup.NewService(db, audit.NewWriter()), sub, o, out)
}

// connectAs opens payroll_app and verifies -actor against pyr_user_scope (T247): unknown user_id or no scope on the division is
// refused before anything is read or written. The returned context carries the identity with the scopes of that user.
func connectAs(ctx context.Context, dsn, actor string, company int, division string) (context.Context, *postgres.DB, func(), error) {
	if company < 1 || company > 32767 {
		return ctx, nil, nil, fmt.Errorf("-company %d di luar rentang", company)
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		return ctx, nil, nil, err
	}
	closeDB := func() {
		if cerr := raw.Close(); cerr != nil {
			fmt.Fprintln(os.Stderr, "close:", cerr)
		}
	}
	db := postgres.NewDBFromSQL(raw)
	id, err := cliutil.ResolveActor(ctx, postgres.NewScopeResolver(db), actor, int16(company), division) //nolint:gosec // range checked above
	if err != nil {
		closeDB()
		return ctx, nil, nil, err
	}
	return scope.WithIdentity(ctx, id), db, closeDB, nil
}

// Subcommand names.
const (
	cmdList    = "list"
	cmdPending = "pending"
	cmdUpsert  = "upsert"
	cmdDisable = "disable"
	cmdApprove = "approve"
	cmdReject  = "reject"
)

// say writes one output line; a broken stdout is not worth failing a committed change for, so the error is reported on stderr.
func say(out io.Writer, format string, a ...any) {
	if _, err := fmt.Fprintf(out, format+"\n", a...); err != nil {
		fmt.Fprintln(os.Stderr, "tulis keluaran:", err)
	}
}

func runGlSetup(ctx context.Context, svc *glsetup.Service, sub string, o *opts, out io.Writer) error {
	company := int16(o.company) //nolint:gosec // range checked in glSetup
	switch sub {
	case cmdList:
		return doList(ctx, svc, company, o, out)
	case cmdPending:
		return doPending(ctx, svc, company, o, out)
	case cmdUpsert, cmdDisable:
		return doPropose(ctx, svc, company, sub, o, out)
	default:
		return doDecide(ctx, svc, company, sub, o, out)
	}
}

func doList(ctx context.Context, svc *glsetup.Service, company int16, o *opts, out io.Writer) error {
	lines, err := svc.List(ctx, glsetup.Filter{CompanyID: company, Division: o.division, Journal: o.journal, Group: o.group,
		ComponentCode: o.component, AtYYMM: o.at})
	if err != nil {
		return err
	}
	for _, l := range lines {
		say(out, "%d\t%s\t%s\tcost=%s\t%s %s\t%s-%s %s\t%d..%d", l.ID, l.Key.Journal, l.Key.Group, l.Key.CostGroup, l.Key.Kind,
			l.Key.ComponentCode, l.Account.Main, l.Account.Sub, l.Account.DrCr, l.ValidFrom, l.ValidTo)
	}
	say(out, "%d baris", len(lines))
	return nil
}

func doPending(ctx context.Context, svc *glsetup.Service, company int16, o *opts, out io.Writer) error {
	cs, err := svc.Pending(ctx, company, o.division, strings.ToUpper(o.status))
	if err != nil {
		return err
	}
	for _, c := range cs {
		p := c.Proposal
		say(out, "#%d\t%s\t%s\t%s\t%s %s\t%s-%s %s\tefektif %d\t%s oleh %s\t%s", c.ID, c.Status, p.Action, p.Key.Journal, p.Key.Group,
			p.Key.ComponentCode, p.Account.Main, p.Account.Sub, p.Account.DrCr, p.Effective, p.Key.Kind, c.RequestedBy, p.Reason)
	}
	say(out, "%d pengajuan", len(cs))
	return nil
}

func doPropose(ctx context.Context, svc *glsetup.Service, company int16, sub string, o *opts, out io.Writer) error {
	act := glsetup.ActUpsert
	if sub == cmdDisable {
		act = glsetup.ActDisable
	}
	id, err := svc.Propose(ctx, glsetup.Proposal{CompanyID: company, Action: act, Key: o.key(), Effective: o.effective, Reason: o.reason,
		Account: glsetup.Account{Main: o.main, Sub: o.sub, DrCr: o.drcr, Description: o.desc, SubFromEmployee: o.subFromEmp}})
	if err != nil {
		return err
	}
	say(out, "pengajuan #%d tercatat (PENDING); minta orang lain: payroll-admin gl-setup approve -division %s -id %d", id, o.division, id)
	return nil
}

func doDecide(ctx context.Context, svc *glsetup.Service, company int16, sub string, o *opts, out io.Writer) error {
	if o.id == 0 {
		return errors.New("-id wajib")
	}
	if sub == cmdApprove {
		if err := svc.Approve(ctx, company, o.division, o.id, o.note); err != nil {
			return err
		}
		say(out, "pengajuan #%s diterapkan", strconv.FormatInt(o.id, 10))
		return nil
	}
	if err := svc.Reject(ctx, company, o.division, o.id, o.note); err != nil {
		return err
	}
	say(out, "pengajuan #%s ditolak", strconv.FormatInt(o.id, 10))
	return nil
}

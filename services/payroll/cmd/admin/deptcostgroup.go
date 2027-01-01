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

	"github.com/mutugading/goapps-backend/services/payroll/internal/application/deptcostgroup"
	"github.com/mutugading/goapps-backend/services/payroll/internal/cliutil"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/scope"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
)

type dcgOpts struct {
	division, dept, reason, note, actor, status string
	company                                     int
	id                                          int64
	dsn                                         *string
}

func parseDeptFlags(sub string, args []string) (*dcgOpts, error) {
	fs := flag.NewFlagSet(sub, flag.ContinueOnError)
	o := &dcgOpts{}
	fs.StringVar(&o.division, "division", "", "divisi (wajib)")
	fs.IntVar(&o.company, "company", 1, "pyr_company.pco_company_id")
	fs.StringVar(&o.dept, "dept", "", "kode departemen HRIS (mis. MB)")
	fs.StringVar(&o.reason, "reason", "", "alasan perubahan (wajib untuk add/remove)")
	fs.StringVar(&o.note, "note", "", "catatan keputusan")
	fs.StringVar(&o.status, "status", "", "filter pending: PENDING|APPLIED|REJECTED")
	fs.Int64Var(&o.id, "id", 0, "id pengajuan")
	fs.StringVar(&o.actor, "actor", "", "identitas aktor untuk audit dan 4-eyes (wajib; pengaju dan penyetuju harus berbeda)")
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

func deptCostGroup(ctx context.Context, sub string, args []string, out io.Writer) error {
	switch sub {
	case cmdList, cmdPending, cmdAdd, cmdRemove, cmdApprove, cmdReject:
	default:
		return fmt.Errorf("subperintah %q tidak dikenal\n%s", sub, usage)
	}
	o, err := parseDeptFlags(sub, args)
	if err != nil {
		return err
	}
	if o.company < 1 || o.company > 32767 {
		return fmt.Errorf("-company %d di luar rentang", o.company)
	}
	sc, err := scope.New(int16(o.company), o.division) //nolint:gosec // range checked above
	if err != nil {
		return err
	}
	raw, err := sql.Open("pgx", *o.dsn)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := raw.Close(); cerr != nil {
			fmt.Fprintln(os.Stderr, "close:", cerr)
		}
	}()
	ctx = scope.WithIdentity(ctx, scope.Identity{UserID: o.actor, Scopes: []scope.Scope{sc}})
	return runDeptCostGroup(ctx, deptcostgroup.NewService(postgres.NewDBFromSQL(raw), audit.NewWriter()), sub, o, out)
}

// Subcommand names of dept-cost-group (the others are shared with gl-setup).
const (
	cmdAdd    = "add"
	cmdRemove = "remove"
)

func runDeptCostGroup(ctx context.Context, svc *deptcostgroup.Service, sub string, o *dcgOpts, out io.Writer) error {
	company := int16(o.company) //nolint:gosec // range checked in deptCostGroup
	switch sub {
	case cmdList:
		es, err := svc.List(ctx, company, o.division)
		if err != nil {
			return err
		}
		for _, e := range es {
			say(out, "%s\t%s\t%s\tdibuat oleh %s", e.Division, e.DeptCode, e.CostGroup, e.CreatedBy)
		}
		say(out, "%d departemen", len(es))
		return nil
	case cmdPending:
		cs, err := svc.Pending(ctx, company, o.division, strings.ToUpper(o.status))
		if err != nil {
			return err
		}
		for _, c := range cs {
			p := c.Proposal
			say(out, "#%d\t%s\t%s\t%s\toleh %s\t%s", c.ID, c.Status, p.Action, p.DeptCode, c.RequestedBy, p.Reason)
		}
		say(out, "%d pengajuan", len(cs))
		return nil
	case cmdAdd, cmdRemove:
		act := deptcostgroup.ActAdd
		if sub == cmdRemove {
			act = deptcostgroup.ActRemove
		}
		id, err := svc.Propose(ctx, deptcostgroup.Proposal{CompanyID: company, Division: o.division, DeptCode: o.dept, Action: act, Reason: o.reason})
		if err != nil {
			return err
		}
		say(out, "pengajuan #%d tercatat (PENDING); minta orang lain: payroll-admin dept-cost-group approve -division %s -id %d", id, o.division, id)
		say(out, "catatan: grup biaya karyawan baru berubah pada sync karyawan berikutnya")
		return nil
	}
	if o.id == 0 {
		return errors.New("-id wajib")
	}
	if sub == cmdApprove {
		if err := svc.Approve(ctx, company, o.division, o.id, o.note); err != nil {
			return err
		}
		say(out, "pengajuan #%s diterapkan; grup biaya karyawan berubah pada sync karyawan berikutnya", strconv.FormatInt(o.id, 10))
		return nil
	}
	if err := svc.Reject(ctx, company, o.division, o.id, o.note); err != nil {
		return err
	}
	say(out, "pengajuan #%s ditolak", strconv.FormatInt(o.id, 10))
	return nil
}

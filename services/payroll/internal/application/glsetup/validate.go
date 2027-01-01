package glsetup

import (
	"strings"
)

var (
	journals   = map[string]bool{"GAJI": true, "THR": true, "BONUS": true}
	costGroups = map[string]bool{"": true, "MGT": true, "MB": true, "CONTRACT": true}
)

// Validate checks a proposal without touching the DB.
func (p *Proposal) Validate() error {
	p.Key.Journal = strings.ToUpper(strings.TrimSpace(p.Key.Journal))
	p.Key.Kind = strings.ToUpper(strings.TrimSpace(p.Key.Kind))
	p.Key.CostGroup = strings.ToUpper(strings.TrimSpace(p.Key.CostGroup))
	p.Key.Division = strings.ToUpper(strings.TrimSpace(p.Key.Division))
	p.Key.ComponentCode = strings.TrimSpace(p.Key.ComponentCode)
	p.Key.Group = strings.TrimSpace(p.Key.Group)
	p.Account.DrCr = strings.ToUpper(strings.TrimSpace(p.Account.DrCr))
	if p.Action != ActUpsert && p.Action != ActDisable {
		return invalid("action", "aksi harus UPSERT atau DISABLE")
	}
	if err := p.Key.validate(); err != nil {
		return err
	}
	if p.Effective < 200001 || p.Effective > 209912 || p.Effective%100 < 1 || p.Effective%100 > 12 {
		return invalid("effective", "periode efektif tidak valid (yymm)")
	}
	if strings.TrimSpace(p.Reason) == "" {
		return invalid("reason", "alasan wajib")
	}
	if p.Action == ActUpsert && (strings.TrimSpace(p.Account.Main) == "" || (p.Account.DrCr != "D" && p.Account.DrCr != "C")) {
		return invalid("account", "akun main dan D/C wajib")
	}
	return nil
}

func (k Key) validate() error {
	switch {
	case k.Division == "" || strings.TrimSpace(k.Group) == "":
		return invalid("key", "divisi dan group wajib")
	case !journals[k.Journal]:
		return invalid("journal", "jenis jurnal harus GAJI, THR, atau BONUS")
	case !costGroups[k.CostGroup]:
		return invalid("cost_group", "cost group harus kosong, MGT, MB, atau CONTRACT")
	case k.Kind != KindComponent && k.Kind != KindPayable:
		return invalid("kind", "kind harus COMPONENT atau PAYABLE")
	case (k.Kind == KindComponent) != (k.ComponentCode != ""):
		return invalid("component", "kode komponen wajib untuk COMPONENT dan dilarang untuk PAYABLE")
	case k.Kind == KindPayable && k.CostGroup != "":
		return invalid("cost_group", "baris PAYABLE tidak memakai cost group (T033h3)")
	}
	return nil
}

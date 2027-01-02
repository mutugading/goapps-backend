package audit

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	masterapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/master"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/component"
	"github.com/mutugading/goapps-backend/services/payroll/internal/domain/master"
)

func TestMaskJSON(t *testing.T) {
	got, err := MaskJSON(map[string]any{
		"nama": "Budi", "npwp": "12.345.678.9-012.000",
		"changes": map[string]any{"No_Rekening": "123", "amount": "1000.00"},
		"tags":    []any{map[string]any{"ktp": "3374"}},
		"unknown": "rahasia",
	})
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	for _, leak := range []string{"12.345", "3374", `"123"`, "rahasia"} {
		if strings.Contains(s, leak) {
			t.Fatalf("PII leaked (%s): %s", leak, s)
		}
	}
	for _, keep := range []string{"Budi", "1000.00"} {
		if !strings.Contains(s, keep) {
			t.Fatalf("non-PII %s lost: %s", keep, s)
		}
	}
}

func TestMaskJSON_Nil(t *testing.T) {
	if b, err := MaskJSON(nil); b != nil || err != nil {
		t.Fatalf("got %v %v, want nil nil", b, err)
	}
}

// Review PR #283: personal data of an employee never reaches pyr_audit_log.
func TestMaskJSON_EmployeePersonalData(t *testing.T) {
	e := master.Employee{ID: 7, NIK: "S1", Nama: "Budi", Email: "budi@x.test", BirthDate: "1990-01-02",
		BirthPlace: "Solo", Religion: "ISLAM", Sex: "L", BankAcntName: "BUDI S", NPWP: "12.345", KTP: "3374",
		BankAcnt: "5550001111", Dept: "PRD"}
	got, err := MaskJSON(e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"Email", "BirthDate", "BirthPlace", "Religion", "Sex", "BankAcntName", "npwp", "ktp", "bank_acct"} {
		if m[k] != masked {
			t.Errorf("%s = %v, want %s", k, m[k], masked)
		}
	}
	for k, want := range map[string]any{"NIK": "S1", "Nama": "Budi", "Dept": "PRD"} {
		if m[k] != want {
			t.Errorf("%s = %v, want %v", k, m[k], want)
		}
	}
}

// Every field of an audited struct must be classified (allowed or denied), so a new
// field is a conscious decision instead of a silent "***" or a silent leak.
func TestAuditedStructFieldsClassified(t *testing.T) {
	for _, v := range []any{master.Currency{}, master.Company{}, master.Division{}, master.Employee{},
		component.Component{}, component.TemplateItem{}, component.Attachment{}, component.Change{},
		masterapp.LevelChange{}} {
		rt := reflect.TypeOf(v)
		for i := range rt.NumField() {
			f := rt.Field(i)
			key := f.Name
			if tag := strings.Split(f.Tag.Get("json"), ",")[0]; tag != "" {
				key = tag
			}
			k := strings.ToLower(key)
			_, allowed := allowedKeys[k]
			_, denied := deniedKeys[k]
			switch {
			case allowed && denied:
				t.Errorf("%s.%s is both allowed and denied", rt.Name(), f.Name)
			case !allowed && !denied:
				t.Errorf("%s.%s (%q) is not classified: add it to allowedKeys or deniedKeys in mask.go", rt.Name(), f.Name, key)
			}
		}
	}
}

func TestMaskJSON_KeepsLargeInt(t *testing.T) {
	got, err := MaskJSON(map[string]any{"id": int64(9007199254740993)})
	if err != nil || string(got) != `{"id":9007199254740993}` {
		t.Fatalf("got %s %v", got, err)
	}
}

// T074 (D-87 (6a)): the SALARY005 run kind labels are kept (text ENGINE/LEGACY only).
func TestMaskJSON_ReconRunKind(t *testing.T) {
	got, err := MaskJSON(map[string]any{"run_kind_before": "LEGACY", "run_kind_after": "ENGINE"})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(got); !strings.Contains(s, `"LEGACY"`) || !strings.Contains(s, `"ENGINE"`) {
		t.Fatalf("run kind masked: %s", s)
	}
}

// T075 (D-87 (6d)): the recon status counts use the recon_* keys; the generic change/add/resigned keys stay masked.
func TestMaskJSON_ReconCountKeys(t *testing.T) {
	got, err := MaskJSON(map[string]any{"recon_change": 1, "recon_add": 2, "recon_resigned": 3, "change": 4, "add": 5, "resigned": 6})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(got, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"recon_change", "recon_add", "recon_resigned"} {
		if _, ok := m[k]; !ok {
			t.Errorf("%s dropped or masked: %s", k, got)
		}
	}
	for _, k := range []string{"change", "add", "resigned"} {
		if v, ok := m[k]; ok && v != "***" && v != "[MASKED]" && v != nil {
			t.Errorf("%s still allowlisted: %s", k, got)
		}
	}
}

// T209 (D-116 (5)): the GL export layout audit keys are kept (field key and header text, no personal data); a generic
// "header"/"position" would be masked because the allowlist is global.
func TestMaskJSON_GLExportLayout(t *testing.T) {
	got, err := MaskJSON([]map[string]any{{"layout_pos": 1, "layout_key": "no", "layout_header": "No."}, {"position": 2, "header": "x"}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	for _, want := range []string{`"layout_pos":1`, `"layout_key":"no"`, `"layout_header":"No."`, `"position":"***"`, `"header":"***"`} {
		if !strings.Contains(s, want) {
			t.Errorf("%s missing in %s", want, s)
		}
	}
}

// T216 (D-121): the bank text per division is audited in clear under rd_* keys; generic names stay masked.
func TestMaskJSON_ReportDivision(t *testing.T) {
	got, err := MaskJSON(map[string]any{"rd_bank_branch": "SOLO", "rd_escrow_account": "1360000000000", "rd_signer1_name": "A",
		"rd_signer1_title": "Dir", "rd_signer2_name": "B", "rd_signer2_title": "Mgr", "escrow_account": "1", "signer": "x"})
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	for _, want := range []string{`"rd_bank_branch":"SOLO"`, `"rd_escrow_account":"1360000000000"`, `"rd_signer2_title":"Mgr"`,
		`"escrow_account":"***"`, `"signer":"***"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
}

// T243: payload GL_SETUP_* memuat kode akun dan periode efektif; allowlist harus meloloskannya (bukan "***") agar auditor
// bisa melihat akun lama/baru.
func TestMaskJSON_GlSetupPayloadKept(t *testing.T) {
	got, err := MaskJSON(map[string]any{
		"change_id": 7, "aksi": "UPSERT", "efektif": 202701, "alasan": "ganti akun",
		"lama": map[string]any{"id": 3, "berlaku_dari": 201712, "akun_main": "405300", "akun_sub": "405301", "drcr": "D"},
		"baru": map[string]any{"akun_main": "500000", "akun_sub": "1", "drcr": "C", "sub_dari_karyawan": false},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	for _, keep := range []string{"405300", "500000", "202701", "UPSERT", "ganti akun", `"drcr":"C"`} {
		if !strings.Contains(s, keep) {
			t.Errorf("%s hilang dari payload audit: %s", keep, s)
		}
	}
	if strings.Contains(s, "***") {
		t.Errorf("ada nilai yang tertutup: %s", s)
	}
}

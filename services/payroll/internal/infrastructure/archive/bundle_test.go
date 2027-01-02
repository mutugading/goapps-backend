package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type member struct {
	name string
	typ  byte
	body string
	link string
}

func tarOf(t *testing.T, ms ...member) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, m := range ms {
		if m.typ == 0 {
			m.typ = tar.TypeReg
		}
		h := &tar.Header{Name: m.name, Typeflag: m.typ, Mode: 0o600, Linkname: m.link}
		if m.typ == tar.TypeReg {
			h.Size = int64(len(m.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(m.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestExtract_RejectsUnsafeMembers(t *testing.T) {
	ok := member{name: ManifestFile, body: "{}"}
	cases := []struct {
		name string
		ms   []member
		want error
	}{
		{"path traversal", []member{ok, {name: "../evil.psv", body: "A\n"}}, ErrBadMember},
		{"absolute path", []member{ok, {name: "/tmp/EVIL.psv", body: "A\n"}}, ErrBadMember},
		{"subfolder", []member{ok, {name: "x/MGT_A.psv", body: "A\n"}}, ErrBadMember},
		{"symlink", []member{ok, {name: "MGT_A.psv", typ: tar.TypeSymlink, link: "/etc/passwd"}}, ErrBadMember},
		{"hardlink", []member{ok, {name: "MGT_A.psv", typ: tar.TypeLink, link: ManifestFile}}, ErrBadMember},
		{"directory", []member{ok, {name: "MGT_A", typ: tar.TypeDir}}, ErrBadMember},
		{"duplicate", []member{ok, {name: "MGT_A.psv", body: "A\n"}, {name: "MGT_A.psv", body: "B\n"}}, ErrBadMember},
		{"unknown name", []member{ok, {name: "run.sh", body: "x"}}, ErrBadMember},
		{"lower-case table", []member{ok, {name: "mgt_a.psv", body: "A\n"}}, ErrBadMember},
		{"no manifest", []member{{name: "MGT_A.psv", body: "A\n"}}, ErrManifestMismatch},
		{"not a tar", nil, ErrBadMember},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw := bytes.Repeat([]byte{0xff}, 1024) // "not a tar"
			if c.ms != nil {
				raw = tarOf(t, c.ms...)
			}
			parent := t.TempDir()
			dir := filepath.Join(parent, "x")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := extract(bytes.NewReader(raw), dir); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if _, err := os.Lstat(filepath.Join(parent, "evil.psv")); err == nil {
				t.Error("file written outside the folder")
			}
		})
	}
}

func TestMemberAllowed(t *testing.T) {
	for name, want := range map[string]bool{
		ManifestFile: true, TablesFile: true, DoneFile: true, "MGT_PAYROLL_MAIN.psv": true,
		"../MGT_A.psv": false, "MGT_A.psv/": false, ".psv": false, "MGT_A.txt": false, "a/MGT_A.psv": false,
	} {
		if memberAllowed(name) != want {
			t.Errorf("%q: want %v", name, want)
		}
	}
}

func TestCheckDecryptStatus(t *testing.T) {
	const ok = "[GNUPG:] BEGIN_DECRYPTION\n[GNUPG:] DECRYPTION_INFO 2 9 0\n[GNUPG:] DECRYPTION_OKAY\n[GNUPG:] GOODMDC\n[GNUPG:] END_DECRYPTION\n"
	cases := []struct {
		name, status string
		wait         error
		want         error
	}{
		{"ok", ok, nil, nil},
		{"aead ok", "[GNUPG:] DECRYPTION_INFO 0 9 2\n[GNUPG:] DECRYPTION_OKAY\n", nil, nil},
		{"no mdc", "[GNUPG:] DECRYPTION_INFO 0 9 0\n[GNUPG:] DECRYPTION_OKAY\n", nil, ErrNoIntegrity},
		{"aes128", "[GNUPG:] DECRYPTION_INFO 2 7 0\n[GNUPG:] DECRYPTION_OKAY\n[GNUPG:] GOODMDC\n", nil, ErrNotAES256},
		{"badmdc", ok + "[GNUPG:] BADMDC\n", nil, ErrGPG},
		{"failed", "[GNUPG:] DECRYPTION_FAILED\n", nil, ErrGPG},
		{"exit nonzero", ok, errors.New("exit 2"), ErrGPG},
		{"no okay", "[GNUPG:] DECRYPTION_INFO 2 9 0\n[GNUPG:] GOODMDC\n", nil, ErrGPG},
	}
	for _, c := range cases {
		if err := checkDecryptStatus(c.wait, c.status); !errors.Is(err, c.want) || (c.want == nil) != (err == nil) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestCheckRestoreDSN(t *testing.T) {
	cases := []struct {
		dsn   string
		allow []string
		ok    bool
	}{
		{"postgres://u@localhost:5432/arc_tmp", nil, true},
		{"postgres://u@127.0.0.1:5432/arc_tmp", nil, true},
		{"postgres://u@[::1]:5432/arc_tmp", nil, true},
		{"host=/var/run/postgresql dbname=arc_tmp user=u", nil, true},
		{"postgres://u@10.20.30.40:5432/arc_tmp", nil, false},         // production IP, neutral name
		{"postgres://u@db.internal.example:5432/arc_tmp", nil, false}, // production-like host, neutral name
		{"postgres://u@10.20.30.40:5432/arc_tmp", []string{"10.20.30.40"}, true},
		{"postgres://u@10.20.30.40,10.9.9.9:5432/arc_tmp", []string{"10.20.30.40"}, false}, // a fallback host not allowed
		{"postgres://u@localhost:5432/postgres", nil, false},                               // not arc_*
		{"postgres://u@localhost:5432/finance_db", nil, false},
		{"postgres://u@localhost:5432/payroll_db", nil, false},
		{"postgres://u@localhost:5432/arc_payroll_db", nil, false}, // marker still refused
		{"postgres://u@pgbouncer-vps.database.svc:5432/arc_tmp", []string{"pgbouncer-vps.database.svc"}, false},
		{"not a dsn ::: %%", nil, false},
	}
	for _, c := range cases {
		err := CheckRestoreDSN(c.dsn, c.allow)
		if (err == nil) != c.ok || (err != nil && !errors.Is(err, ErrRestoreRefused)) {
			t.Errorf("%s allow=%v: err = %v, want ok=%v", c.dsn, c.allow, err, c.ok)
		}
	}
}

func TestOpen_CanceledLeavesNoPlaintext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tmp := t.TempDir()
	if _, err := Open(ctx, GPG{}, "/nonexistent.gpg", tmp, nil); err == nil {
		t.Fatal("open succeeded")
	}
	if ents, _ := os.ReadDir(tmp); len(ents) != 0 { //nolint:errcheck // test
		t.Errorf("folder left behind: %v", ents)
	}
}

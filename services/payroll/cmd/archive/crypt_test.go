package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/archive"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/archive/archivetest"
)

// fixture is a spool folder with its MANIFEST.json, two key holders and an operator keyring with only their public keys.
type fixture struct {
	dir, manifest, out string
	a, b               archivetest.Key
	pubHome            string
	argv               [][]string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	if !archivetest.Available() {
		t.Skip("gpg tidak terpasang")
	}
	f := &fixture{dir: synth(t, complete())}
	var out, errb bytes.Buffer
	if code := manifestCmd([]string{"-dir", f.dir}, &out, &errb); code != exitOK {
		t.Fatalf("manifest: %s", errb.String())
	}
	keep := t.TempDir()
	f.manifest = filepath.Join(keep, "MANIFEST.copy.json")
	raw, err := os.ReadFile(filepath.Join(f.dir, archive.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.manifest, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f.out = filepath.Join(keep, "arsip.tar.gpg")
	f.a, f.b = archivetest.NewKey(t, "HolderA"), archivetest.NewKey(t, "HolderB")
	f.pubHome = archivetest.PublicRing(t, f.a, f.b)
	var mu sync.Mutex
	gpgHook = func(a []string) { mu.Lock(); f.argv = append(f.argv, a); mu.Unlock() }
	t.Cleanup(func() { gpgHook = nil })
	return f
}

// as runs a CLI function with GNUPGHOME set to home (the operator's or one key holder's keyring).
func as(t *testing.T, home string, fn func([]string, *bytes.Buffer, *bytes.Buffer) int, args ...string) (int, string, string) {
	t.Helper()
	t.Setenv("GNUPGHOME", home)
	var out, errb bytes.Buffer
	code := fn(args, &out, &errb)
	return code, out.String(), errb.String()
}

func encryptFn(a []string, o, e *bytes.Buffer) int { return encryptCmd(a, o, e) }
func verifyFn(a []string, o, e *bytes.Buffer) int  { return verifyCmd(a, o, e) }
func restoreFn(a []string, o, e *bytes.Buffer) int { return restoreCmd(a, o, e) }

func (f *fixture) encrypt(t *testing.T) {
	t.Helper()
	code, out, errb := as(t, f.pubHome, encryptFn, "-dir", f.dir, "-out", f.out, "-recipient", f.a.FPR, "-recipient", strings.ToLower(f.b.FPR))
	if code != exitOK {
		t.Fatalf("encrypt exit %d: %s", code, errb)
	}
	if !strings.Contains(out, "penerima=2") || !strings.Contains(out, "sha256=") {
		t.Fatalf("encrypt out %q", out)
	}
}

func TestEncrypt_EachHolderCanVerify(t *testing.T) {
	f := newFixture(t)
	f.encrypt(t)
	for _, k := range []archivetest.Key{f.a, f.b} {
		tmp := t.TempDir()
		code, out, errb := as(t, k.Home, verifyFn, "-file", f.out, "-manifest", f.manifest, "-tmp", tmp)
		if code != exitOK || !strings.Contains(out, "verify LULUS tabel=3 baris=5") {
			t.Fatalf("verify by %s exit %d: %s %s", k.FPR, code, out, errb)
		}
		if ents, _ := os.ReadDir(tmp); len(ents) != 0 { //nolint:errcheck // test
			t.Errorf("decrypted folder left behind: %v", ents)
		}
	}
	// The public-only keyring of the operator cannot decrypt: no secret key.
	if code, _, _ := as(t, f.pubHome, verifyFn, "-file", f.out, "-manifest", f.manifest); code != exitReject {
		t.Errorf("verify without secret key exit %d", code)
	}
	// The archive is not plaintext: no table name or row value in the raw bytes.
	raw, _ := os.ReadFile(f.out) //nolint:errcheck // test
	if bytes.Contains(raw, []byte("PM_NIK")) || bytes.Contains(raw, []byte("MGT_PAYROLL")) {
		t.Error("archive contains plaintext")
	}
}

func TestEncrypt_Rejections(t *testing.T) {
	f := newFixture(t)
	other := archivetest.NewKey(t, "Outsider")
	cases := []struct {
		name string
		args []string
	}{
		{"satu penerima", []string{"-recipient", f.a.FPR}},
		{"penerima sama dua kali", []string{"-recipient", f.a.FPR, "-recipient", strings.ToLower(f.a.FPR)}},
		{"bukan fingerprint", []string{"-recipient", f.a.FPR, "-recipient", "HolderB"}},
		{"id pendek", []string{"-recipient", f.a.FPR, "-recipient", f.b.FPR[24:]}},
		{"kunci tidak di keyring", []string{"-recipient", f.a.FPR, "-recipient", other.FPR}},
		{"tanpa penerima", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := append([]string{"-dir", f.dir, "-out", f.out}, c.args...)
			if code, _, errb := as(t, f.pubHome, encryptFn, args...); code != exitUsage {
				t.Fatalf("exit %d: %s", code, errb)
			}
			if _, err := os.Stat(f.out); err == nil {
				t.Fatal("archive written")
			}
		})
	}
	// Folder without MANIFEST.json, or whose manifest no longer matches the files.
	if err := os.WriteFile(filepath.Join(f.dir, "MGT_PAYROLL_MAIN.psv"), []byte("PM_NIK|PM_AMT\n1|10\n2|21\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errb := as(t, f.pubHome, encryptFn, "-dir", f.dir, "-out", f.out, "-recipient", f.a.FPR, "-recipient", f.b.FPR); code != exitReject || !strings.Contains(errb, "MGT_PAYROLL_MAIN") {
		t.Fatalf("stale manifest exit %d: %s", code, errb)
	}
	if err := os.Remove(filepath.Join(f.dir, archive.ManifestFile)); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := as(t, f.pubHome, encryptFn, "-dir", f.dir, "-out", f.out, "-recipient", f.a.FPR, "-recipient", f.b.FPR); code != exitReject {
		t.Fatalf("no manifest exit %d", code)
	}
	if _, err := os.Stat(f.out); err == nil {
		t.Fatal("archive written")
	}
}

func TestEncrypt_OutputExistsRefused(t *testing.T) {
	f := newFixture(t)
	f.encrypt(t)
	before, _ := os.ReadFile(f.out) //nolint:errcheck // test
	if code, _, _ := as(t, f.pubHome, encryptFn, "-dir", f.dir, "-out", f.out, "-recipient", f.a.FPR, "-recipient", f.b.FPR); code != exitUsage {
		t.Fatalf("exit %d", code)
	}
	after, _ := os.ReadFile(f.out) //nolint:errcheck // test
	if !bytes.Equal(before, after) {
		t.Error("existing archive overwritten")
	}
}

func TestVerify_DetectsTampering(t *testing.T) {
	f := newFixture(t)
	f.encrypt(t)

	t.Run("manifest terpisah diubah", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "m.json")
		raw, _ := os.ReadFile(f.manifest) //nolint:errcheck // test
		if err := os.WriteFile(bad, bytes.Replace(raw, []byte(`"rows": 2`), []byte(`"rows": 3`), 1), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _, errb := as(t, f.a.Home, verifyFn, "-file", f.out, "-manifest", bad)
		if code != exitReject || !strings.Contains(errb, "MGT_PAYROLL_MAIN") {
			t.Fatalf("exit %d: %s", code, errb)
		}
	})
	t.Run("manifest rusak", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "m.json")
		if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _, _ := as(t, f.a.Home, verifyFn, "-file", f.out, "-manifest", bad); code != exitReject {
			t.Fatalf("exit %d", code)
		}
	})
	t.Run("manifest folder lain", func(t *testing.T) {
		files := complete()
		files["MGT_PAYROLL_MAIN.psv"] = "PM_NIK|PM_AMT\n1|10\n2|99\n" // same rows, different sha256
		other := synth(t, files)
		var o, e bytes.Buffer
		if code := manifestCmd([]string{"-dir", other}, &o, &e); code != exitOK {
			t.Fatal(e.String())
		}
		code, _, errb := as(t, f.a.Home, verifyFn, "-file", f.out, "-manifest", filepath.Join(other, archive.ManifestFile))
		if code != exitReject || !strings.Contains(errb, "sha256 sama=false") {
			t.Fatalf("exit %d: %s", code, errb)
		}
	})
	t.Run("berkas arsip diubah", func(t *testing.T) {
		raw, _ := os.ReadFile(f.out) //nolint:errcheck // test
		bad := filepath.Join(t.TempDir(), "bad.gpg")
		raw[len(raw)-40] ^= 0x01
		if err := os.WriteFile(bad, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		if code, _, _ := as(t, f.a.Home, verifyFn, "-file", bad, "-manifest", f.manifest, "-tmp", tmp); code != exitReject {
			t.Fatalf("exit %d", code)
		}
		if ents, _ := os.ReadDir(tmp); len(ents) != 0 { //nolint:errcheck // test
			t.Errorf("plaintext left behind after failure: %v", ents)
		}
	})
	t.Run("salah pakai", func(t *testing.T) {
		for _, args := range [][]string{{}, {"-file", f.out}, {"-manifest", f.manifest}, {"-file", f.out, "-manifest", "/nonexistent"}} {
			if code, _, _ := as(t, f.a.Home, verifyFn, args...); code != exitUsage {
				t.Errorf("%v exit %d", args, code)
			}
		}
	})
}

func TestRestore_Guards(t *testing.T) {
	const m = "-no-manifest"
	cases := []struct {
		name string
		args []string
	}{
		{"payroll_db", []string{"-file", "x.gpg", m, "-yes", "-dsn", "postgres://u@localhost:5437/payroll_db?sslmode=disable"}},
		{"payroll_db kunci-nilai", []string{"-file", "x.gpg", m, "-yes", "-dsn", "host=localhost dbname=PAYROLL_DB user=u"}},
		{"host production", []string{"-file", "x.gpg", m, "-yes", "-dsn", "postgres://u@pgbouncer-vps.database.svc.cluster.local:5432/arc_tmp"}},
		{"IP production nama netral", []string{"-file", "x.gpg", m, "-yes", "-dsn", "postgres://u@10.20.30.40:5432/arc_tmp"}},
		{"host lain nama netral", []string{"-file", "x.gpg", m, "-yes", "-dsn", "postgres://u@db1.mutu.local:5432/arc_tmp"}},
		{"DB bukan arc_", []string{"-file", "x.gpg", m, "-yes", "-dsn", "postgres://u@localhost:5432/postgres"}},
		{"allow-host lain", []string{"-file", "x.gpg", m, "-yes", "-allow-host", "10.0.0.9", "-dsn", "postgres://u@10.20.30.40:5432/arc_tmp"}},
		{"tanpa -yes", []string{"-file", "x.gpg", m, "-dsn", "postgres://u@localhost:5432/arc_tmp"}},
		{"tanpa -dsn", []string{"-file", "x.gpg", m, "-yes"}},
		{"tanpa -file", []string{"-dsn", "postgres://u@localhost:5432/arc_tmp", m, "-yes"}},
		{"tanpa -manifest/-no-manifest", []string{"-file", "x.gpg", "-yes", "-dsn", "postgres://u@localhost:5432/arc_tmp"}},
		{"-manifest dan -no-manifest", []string{"-file", "x.gpg", "-manifest", "m.json", m, "-yes", "-dsn", "postgres://u@localhost:5432/arc_tmp"}},
	}
	t.Setenv(RestoreDSNEnv, "")
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			if code := restoreCmd(c.args, &out, &errb); code != exitUsage {
				t.Fatalf("exit %d: %s", code, errb.String())
			}
			if strings.Contains(errb.String(), "postgres://") || strings.Contains(errb.String(), "user=u") {
				t.Errorf("DSN echoed: %s", errb.String())
			}
		})
	}
	// The DSN may come from the environment; it is checked the same way.
	t.Setenv(RestoreDSNEnv, "postgres://u@10.20.30.40:5432/arc_tmp")
	var out, errb bytes.Buffer
	if code := restoreCmd([]string{"-file", "x.gpg", m, "-yes"}, &out, &errb); code != exitUsage || !strings.Contains(errb.String(), "loopback") {
		t.Fatalf("env DSN exit %d: %s", code, errb.String())
	}
}

func TestRestore_DecryptFailsBeforeConnect(t *testing.T) {
	f := newFixture(t)
	f.encrypt(t)
	// The operator keyring has no secret key: restore stops at decryption and never dials the (unreachable) DSN.
	code, _, errb := as(t, f.pubHome, restoreFn, "-file", f.out, "-manifest", f.manifest, "-dsn", "postgres://u@127.0.0.1:1/arc_tmp?connect_timeout=1", "-yes")
	if code != exitReject || !strings.Contains(errb, "decrypt") {
		t.Fatalf("exit %d: %s", code, errb)
	}
}

func TestEncrypt_RefusesUnusableKeys(t *testing.T) {
	f := newFixture(t)
	revoked := archivetest.NewKey(t, "Revoked")
	expired := archivetest.NewExpiredKey(t, "Expired")
	home := archivetest.PublicRing(t, f.a, f.b, revoked, expired)
	revoked.Revoke(t, home)
	cases := map[string]string{
		"dicabut":            revoked.FPR,
		"kedaluwarsa":        expired.FPR,
		"fingerprint subkey": f.b.SubkeyFPR(t),
	}
	for name, fpr := range cases {
		t.Run(name, func(t *testing.T) {
			code, _, errb := as(t, home, encryptFn, "-dir", f.dir, "-out", f.out, "-recipient", f.a.FPR, "-recipient", fpr)
			if code != exitUsage || !strings.Contains(errb, fpr) {
				t.Fatalf("exit %d: %s", code, errb)
			}
			if _, err := os.Stat(f.out); err == nil {
				t.Fatal("archive written")
			}
		})
	}
}

// TestVerify_RejectsAES128 builds an otherwise valid archive with plain gpg and AES-128: verify must refuse it and
// leave no plaintext behind.
func TestVerify_RejectsAES128(t *testing.T) {
	f := newFixture(t)
	f.encrypt(t)
	plain := filepath.Join(t.TempDir(), "bundle.tar")
	tarOut, err := os.Create(plain)
	if err != nil {
		t.Fatal(err)
	}
	// Reuse a real bundle: decrypt the good archive's plaintext through gpg directly.
	t.Setenv("GNUPGHOME", f.a.Home)
	if err := f.a.GPG().Decrypt(context.Background(), f.out, func(r io.Reader) error { _, err := io.Copy(tarOut, r); return err }); err != nil {
		t.Fatal(err)
	}
	if err := tarOut.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(plain)
	if err != nil {
		t.Fatal(err)
	}
	weak := filepath.Join(t.TempDir(), "weak.gpg")
	archivetest.EncryptRaw(t, f.pubHome, raw, weak, "AES128", f.a.FPR, f.b.FPR)
	tmp := t.TempDir()
	code, _, errb := as(t, f.a.Home, verifyFn, "-file", weak, "-manifest", f.manifest, "-tmp", tmp)
	if code != exitReject || !strings.Contains(errb, archive.ErrNotAES256.Error()) {
		t.Fatalf("exit %d: %s", code, errb)
	}
	if ents, _ := os.ReadDir(tmp); len(ents) != 0 { //nolint:errcheck // test
		t.Errorf("plaintext left behind: %v", ents)
	}
}

// TestVerify_SignalCleansUp sends SIGINT to the test process while gpg waits on a slow archive reader: the run must
// stop and remove its decryption folder.
func TestVerify_SignalCleansUp(t *testing.T) {
	f := newFixture(t)
	f.encrypt(t)
	fifo := filepath.Join(t.TempDir(), "slow.gpg")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("mkfifo:", err)
	}
	// Feed half the archive into the FIFO and then hold it open, so gpg blocks mid-decryption.
	raw, err := os.ReadFile(f.out)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil {
			return
		}
		_, _ = w.Write(raw[:len(raw)/2]) //nolint:errcheck // test
		time.Sleep(20 * time.Second)
		_ = w.Close() //nolint:errcheck // test
	}()
	go func() {
		time.Sleep(1500 * time.Millisecond)
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT) //nolint:errcheck // test
	}()
	tmp := t.TempDir()
	start := time.Now()
	code, _, _ := as(t, f.a.Home, verifyFn, "-file", fifo, "-manifest", f.manifest, "-tmp", tmp)
	if code != exitReject || time.Since(start) > 15*time.Second {
		t.Fatalf("exit %d after %s", code, time.Since(start))
	}
	if ents, _ := os.ReadDir(tmp); len(ents) != 0 { //nolint:errcheck // test
		t.Errorf("plaintext folder left after SIGINT: %v", ents)
	}
}

// TestEncrypt_NoKeyMaterialInArgv checks every gpg invocation of the encrypt/verify flow: only fixed flags,
// fingerprints and file paths, never a passphrase option or key block.
func TestEncrypt_NoKeyMaterialInArgv(t *testing.T) {
	f := newFixture(t)
	f.encrypt(t)
	if code, _, errb := as(t, f.b.Home, verifyFn, "-file", f.out, "-manifest", f.manifest); code != exitOK {
		t.Fatal(errb)
	}
	if len(f.argv) == 0 {
		t.Fatal("no gpg call observed")
	}
	for _, argv := range f.argv {
		for _, a := range argv {
			low := strings.ToLower(a)
			if strings.Contains(low, "passphrase") || strings.Contains(low, "pinentry-mode") || strings.Contains(a, "BEGIN PGP") ||
				strings.HasPrefix(low, "--import") || strings.Contains(low, "secret") {
				t.Errorf("forbidden gpg argument %q in %v", a, argv)
			}
		}
	}
}

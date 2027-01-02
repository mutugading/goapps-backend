// Package archivetest builds throwaway GPG keyrings for archive tests. Every key is generated fresh in a 0700 folder
// under /tmp, without a passphrase (%no-protection via the batch parameter file on stdin, never argv), and the
// folders are removed with their gpg-agent when the test ends. No key material is written anywhere else.
package archivetest

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/archive"
)

// Key is one generated test key: its own home (holding the secret key) and its primary fingerprint.
type Key struct {
	Home string
	FPR  string
}

// GPG returns a runner bound to this key's home (it can decrypt for this key only).
func (k Key) GPG() archive.GPG { return archive.GPG{Home: k.Home} }

// Available reports whether gpg is installed; tests skip otherwise.
func Available() bool {
	_, err := exec.LookPath("gpg")
	return err == nil
}

// NewHome makes an empty 0700 GNUPGHOME under /tmp (short path: the agent socket must fit in sun_path) and kills its
// agent and removes it at cleanup.
func NewHome(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "arcgpg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c := exec.CommandContext(context.Background(), "gpgconf", "--kill", "all")
		c.Env = append(os.Environ(), "GNUPGHOME="+dir)
		_ = c.Run()           //nolint:errcheck // agent may not have started
		_ = os.RemoveAll(dir) //nolint:errcheck // best effort cleanup of a test keyring
	})
	return dir
}

func run(t testing.TB, home string, stdin []byte, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, "gpg", append([]string{"--batch", "--no-tty"}, args...)...) //nolint:gosec // test helper, fixed gpg flags
	c.Env = append(os.Environ(), "GNUPGHOME="+home)
	c.Stdin = bytes.NewReader(stdin)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	if err := c.Run(); err != nil {
		t.Fatalf("gpg %v: %v: %s", args, err, errb.String())
	}
	return out.Bytes()
}

// NewKey generates an ed25519/cv25519 key in its own home and returns it.
func NewKey(t testing.TB, name string) Key {
	t.Helper()
	home := NewHome(t)
	params := "%no-protection\nKey-Type: eddsa\nKey-Curve: ed25519\nKey-Usage: sign\nSubkey-Type: ecdh\nSubkey-Curve: cv25519\n" +
		"Subkey-Usage: encrypt\nName-Real: " + name + "\nName-Email: " + strings.ToLower(name) + "@archive.test\nExpire-Date: 1d\n%commit\n"
	run(t, home, []byte(params), "--gen-key")
	return Key{Home: home, FPR: fingerprint(t, home)}
}

func fingerprint(t testing.TB, home string) string {
	t.Helper()
	for _, line := range strings.Split(string(run(t, home, nil, "--with-colons", "--list-keys")), "\n") {
		if f := strings.Split(line, ":"); f[0] == "fpr" && len(f) > 9 {
			return f[9]
		}
	}
	t.Fatal("no fingerprint")
	return ""
}

// PublicRing makes a home holding only the public keys of keys (the encrypting operator's keyring).
func PublicRing(t testing.TB, keys ...Key) string {
	t.Helper()
	home := NewHome(t)
	for _, k := range keys {
		pub := run(t, k.Home, nil, "--export", k.FPR)
		run(t, home, pub, "--import")
	}
	return home
}

// SubkeyFPR returns the fingerprint of the key's encryption subkey (second fpr record).
func (k Key) SubkeyFPR(t testing.TB) string {
	t.Helper()
	n := 0
	for _, line := range strings.Split(string(run(t, k.Home, nil, "--with-colons", "--list-keys", k.FPR)), "\n") {
		if f := strings.Split(line, ":"); f[0] == "fpr" && len(f) > 9 {
			if n++; n == 2 {
				return f[9]
			}
		}
	}
	t.Fatal("no subkey fingerprint")
	return ""
}

// Revoke imports the key's own revocation certificate (made by gpg at generation) into home.
func (k Key) Revoke(t testing.TB, home string) {
	t.Helper()
	raw, err := os.ReadFile(k.Home + "/openpgp-revocs.d/" + k.FPR + ".rev")
	if err != nil {
		t.Fatal(err)
	}
	// gpg prefixes the armor line with ':' so an accidental import does nothing; strip it.
	run(t, home, bytes.Replace(raw, []byte(":-----BEGIN PGP PUBLIC KEY BLOCK-----"), []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----"), 1), "--import")
}

// NewExpiredKey generates a key dated two days ago that expired after one day.
func NewExpiredKey(t testing.TB, name string) Key {
	t.Helper()
	home := NewHome(t)
	past := time.Now().Add(-48 * time.Hour).UTC().Format("20060102T150405")
	params := "%no-protection\nKey-Type: eddsa\nKey-Curve: ed25519\nKey-Usage: sign\nSubkey-Type: ecdh\nSubkey-Curve: cv25519\n" +
		"Subkey-Usage: encrypt\nName-Real: " + name + "\nExpire-Date: 1d\n%commit\n"
	run(t, home, []byte(params), "--faked-system-time", past, "--gen-key")
	return Key{Home: home, FPR: fingerprint(t, home)}
}

// EncryptRaw encrypts plaintext with plain gpg (bypassing archive.Encrypt) using the public keys in home and the
// given cipher, to build archives the reader must reject.
func EncryptRaw(t testing.TB, home string, plaintext []byte, out, cipher string, fprs ...string) {
	t.Helper()
	args := make([]string, 0, 7+2*len(fprs))
	args = append(args, "--trust-model", "always", "--cipher-algo", cipher, "--output", out)
	for _, f := range fprs {
		args = append(args, "--recipient", f)
	}
	run(t, home, plaintext, append(args, "--encrypt")...)
}

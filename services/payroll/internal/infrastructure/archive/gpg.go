package archive

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// MinRecipients is the number of distinct key holders an archive must be encrypted to (08§7 syarat 3: 2 orang
// pemegang kunci; either one alone can decrypt).
const MinRecipients = 2

// gpgAES256 is the OpenPGP symmetric algorithm id of AES-256 (RFC 4880 §9.2), as reported in DECRYPTION_INFO.
const gpgAES256 = "9"

// fprRe is a full v4 (40 hex) or v5 (64 hex) key fingerprint. Short ids, e-mails and names are refused: the
// recipient must pin one exact key, which is also what makes --trust-model always safe here.
var fprRe = regexp.MustCompile(`^(?:[0-9A-F]{40}|[0-9A-F]{64})$`)

// Rejections of the GPG layer.
var (
	ErrRecipients  = errors.New("penerima arsip tidak memenuhi syarat")
	ErrGPG         = errors.New("gpg gagal")
	ErrNotAES256   = errors.New("arsip tidak dienkripsi dengan AES-256")
	ErrNoIntegrity = errors.New("gpg tidak mengonfirmasi integritas arsip")
)

// GPG runs the gpg binary. Keys and passphrases are never passed as arguments: public keys come from the keyring,
// secret keys and their passphrases from gpg-agent/pinentry. Home, when set, becomes GNUPGHOME (tests); otherwise the
// caller's environment decides the keyring.
type GPG struct {
	Bin  string
	Home string
	// OnExec, when set, receives the argv of every gpg call (tests assert no key material is ever an argument).
	OnExec func(args []string)
}

func (g GPG) bin() string {
	if g.Bin == "" {
		return "gpg"
	}
	return g.Bin
}

func (g GPG) cmd(ctx context.Context, args ...string) *exec.Cmd {
	argv := make([]string, 0, 4+len(args))
	argv = append(argv, "--batch", "--no-tty", "--no-auto-key-retrieve", "--no-auto-key-locate")
	argv = append(argv, args...)
	if g.OnExec != nil {
		g.OnExec(append([]string{g.bin()}, argv...))
	}
	c := exec.CommandContext(ctx, g.bin(), argv...) //nolint:gosec // fixed flags + validated fingerprints/paths
	c.WaitDelay = 10 * time.Second                  // after a cancel (signal), never hang on a pipe a stray child keeps open
	if g.Home != "" {
		c.Env = append(os.Environ(), "GNUPGHOME="+g.Home)
	}
	return c
}

// NormalizeRecipients upper-cases, strips spaces and de-duplicates fingerprints, and refuses anything that is not a
// full fingerprint or fewer than MinRecipients distinct keys.
func NormalizeRecipients(in []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, r := range in {
		f := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(r), " ", ""))
		f = strings.TrimPrefix(f, "0X")
		if !fprRe.MatchString(f) {
			return nil, fmt.Errorf("%w: %q bukan fingerprint lengkap (40/64 hex)", ErrRecipients, r)
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	if len(out) < MinRecipients {
		return nil, fmt.Errorf("%w: butuh minimal %d -recipient berbeda, ada %d", ErrRecipients, MinRecipients, len(out))
	}
	return out, nil
}

// CheckRecipients confirms every fingerprint is a public key in the keyring that is usable for encryption (not
// revoked, expired or disabled, with an encryption-capable key or subkey).
func (g GPG) CheckRecipients(ctx context.Context, fprs []string) error {
	for _, f := range fprs {
		var out, errb bytes.Buffer
		c := g.cmd(ctx, append([]string{"--with-colons", "--fixed-list-mode", "--list-keys", "--"}, f)...)
		c.Stdout, c.Stderr = &out, &errb
		if err := c.Run(); err != nil {
			return fmt.Errorf("%w: kunci %s tidak ada di keyring", ErrRecipients, f)
		}
		if !matchesFingerprint(out.String(), f) {
			return fmt.Errorf("%w: kunci %s tidak cocok persis (fingerprint utama)", ErrRecipients, f)
		}
		if !canEncrypt(out.String()) {
			return fmt.Errorf("%w: kunci %s dicabut/kedaluwarsa/nonaktif atau tanpa kemampuan enkripsi", ErrRecipients, f)
		}
	}
	return nil
}

// matchesFingerprint reports whether the first fpr record (the primary key) equals f, so a subkey fingerprint or a
// prefix match cannot stand in for the holder's key.
func matchesFingerprint(colons, f string) bool {
	for _, line := range strings.Split(colons, "\n") {
		fs := strings.Split(line, ":")
		if fs[0] == "fpr" && len(fs) > 9 {
			return fs[9] == f
		}
	}
	return false
}

// canEncrypt reads `--with-colons` output: the pub record's field 12 holds the key's overall capabilities (upper case
// E = usable for encryption), field 2 its validity (r revoked, e expired, i invalid, d disabled).
func canEncrypt(colons string) bool {
	for _, line := range strings.Split(colons, "\n") {
		fs := strings.Split(line, ":")
		if fs[0] != "pub" || len(fs) < 12 {
			continue
		}
		if strings.ContainsAny(fs[1], "reid") {
			return false
		}
		return strings.Contains(fs[11], "E") && !strings.Contains(fs[11], "D")
	}
	return false
}

// Encrypt reads plaintext from in and writes an OpenPGP message for every recipient to out (which must not exist).
// The cipher is forced to AES-256 and gpg.conf encrypt-to entries are ignored, so the recipients are exactly fprs.
func (g GPG) Encrypt(ctx context.Context, in io.Reader, out string, fprs []string) error {
	args := make([]string, 0, 8+2*len(fprs))
	args = append(args, "--trust-model", "always", "--no-encrypt-to", "--cipher-algo", "AES256", "--output", out)
	for _, f := range fprs {
		args = append(args, "--recipient", f)
	}
	args = append(args, "--encrypt")
	var errb bytes.Buffer
	c := g.cmd(ctx, args...)
	c.Stdin, c.Stderr = in, &errb
	if err := c.Run(); err != nil {
		return fmt.Errorf("%w: encrypt: %v: %s", ErrGPG, err, lastLines(errb.String(), 3)) //nolint:errorlint // gpg stderr is the useful cause
	}
	return nil
}

// RecipientCount counts the public-key encrypted session key packets of an archive (no secret key needed).
func (g GPG) RecipientCount(ctx context.Context, file string) (int, error) {
	var out, errb bytes.Buffer
	c := g.cmd(ctx, "--list-packets", "--", file)
	c.Stdout, c.Stderr = &out, &errb
	_ = c.Run() //nolint:errcheck // exits non-zero without a secret key, the packet list is still printed
	n := 0
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(line, ":pubkey enc packet:") {
			n++
		}
	}
	if n == 0 {
		return 0, fmt.Errorf("%w: list-packets: %s", ErrGPG, lastLines(errb.String(), 3))
	}
	return n, nil
}

// Decrypt streams the plaintext of file into sink. The plaintext must not be trusted until Decrypt returns nil:
// gpg reports a bad integrity check only at the end. Success requires exit 0, DECRYPTION_OKAY, an integrity
// confirmation (GOODMDC or AEAD) and AES-256.
func (g GPG) Decrypt(ctx context.Context, file string, sink func(io.Reader) error) error {
	var errb bytes.Buffer
	c := g.cmd(ctx, "--status-fd", "2", "--decrypt", "--", file)
	c.Stderr = &errb
	stdout, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("%w: start: %v", ErrGPG, err) //nolint:errorlint // start error is informational
	}
	sinkErr := sink(stdout)
	_, _ = io.Copy(io.Discard, stdout) //nolint:errcheck // drain so gpg can exit
	if err := checkDecryptStatus(c.Wait(), errb.String()); err != nil {
		return err
	}
	return sinkErr
}

// checkDecryptStatus judges a finished gpg --decrypt from its exit and --status-fd output: exit 0, DECRYPTION_OKAY,
// no failure keyword, an integrity confirmation (GOODMDC or AEAD) and AES-256. gpg 2.4 always writes MDC, so the
// no-integrity branch guards archives made by other OpenPGP tools.
func checkDecryptStatus(waitErr error, status string) error {
	st := parseStatus(status)
	switch {
	case waitErr != nil || st["DECRYPTION_FAILED"] || st["BADMDC"] || !st["DECRYPTION_OKAY"]:
		return fmt.Errorf("%w: decrypt (kunci rahasia tidak ada, arsip rusak, atau diubah): %s", ErrGPG, statusSummary(status))
	case !st["GOODMDC"] && !st["aead"]:
		return ErrNoIntegrity
	case !st["aes256"]:
		return ErrNotAES256
	}
	return nil
}

// parseStatus collects the --status-fd keywords this package relies on.
func parseStatus(s string) map[string]bool {
	m := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		f := strings.Fields(strings.TrimPrefix(sc.Text(), "[GNUPG:] "))
		if len(f) == 0 || !strings.HasPrefix(sc.Text(), "[GNUPG:] ") {
			continue
		}
		m[f[0]] = true
		if f[0] == "DECRYPTION_INFO" && len(f) >= 3 {
			// DECRYPTION_INFO <mdc_method> <sym_algo> [<aead_algo>]
			m["aes256"] = f[2] == gpgAES256
			m["aead"] = len(f) >= 4 && f[3] != "0"
		}
	}
	return m
}

// statusSummary keeps only gpg's status keywords and error lines, never data.
func statusSummary(s string) string {
	var keep []string
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "[GNUPG:] ") {
			f := strings.Fields(strings.TrimPrefix(line, "[GNUPG:] "))
			if len(f) > 0 && (f[0] == "DECRYPTION_FAILED" || f[0] == "BADMDC" || f[0] == "NO_SECKEY" || f[0] == "ERROR" || f[0] == "FAILURE") {
				keep = append(keep, strings.Join(f, " "))
			}
		}
	}
	if len(keep) == 0 {
		return lastLines(s, 2)
	}
	return strings.Join(keep, "; ")
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}

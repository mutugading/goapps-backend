package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/archive"
)

// cmdTimeout bounds one encrypt/verify/restore run (gpg-agent may wait for a pinentry passphrase).
const cmdTimeout = 6 * time.Hour

// RestoreDSNEnv carries the restore DSN when -dsn is not given, so the password does not have to sit in argv/history
// (libpq PGPASSFILE / ~/.pgpass also work: leave the password out of the DSN).
const RestoreDSNEnv = "PAYROLL_ARCHIVE_RESTORE_DSN"

// runContext bounds one run and cancels it on SIGINT/SIGTERM: gpg is killed through its context and every caller
// path removes the decrypted folder before returning, so an interrupted run leaves no plaintext in TMPDIR.
func runContext() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	return ctx, func() { cancel(); stop() }
}

// multiFlag collects a repeated flag (-recipient A -recipient B).
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// gpgHook lets tests observe the gpg argv; nil in production.
var gpgHook func([]string)

func newGPG(bin string) archive.GPG { return archive.GPG{Bin: bin, OnExec: gpgHook} }

func say(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format+"\n", a...) //nolint:errcheck // nothing to do if the terminal fails
}

// encryptCmd implements `archive encrypt -dir -out -recipient <fpr>... [-gpg gpg]`.
func encryptCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("encrypt", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "folder spool yang sudah punya MANIFEST.json (wajib)")
	out := fs.String("out", "", "berkas arsip terenkripsi, belum boleh ada (wajib)")
	bin := fs.String("gpg", "gpg", "program gpg")
	var rcpt multiFlag
	fs.Var(&rcpt, "recipient", "fingerprint kunci publik penerima (40/64 hex), minimal 2, boleh berulang")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dir == "" || *out == "" || fs.NArg() != 0 {
		say(stderr, "encrypt: -dir, -out, dan minimal %d -recipient wajib", archive.MinRecipients)
		return exitUsage
	}
	ctx, cancel := runContext()
	defer cancel()
	res, err := archive.Encrypt(ctx, newGPG(*bin), *dir, *out, rcpt)
	if err != nil {
		say(stderr, "encrypt: DITOLAK: %v", err)
		if errors.Is(err, archive.ErrRecipients) || errors.Is(err, archive.ErrOutputExists) {
			return exitUsage
		}
		return exitReject
	}
	say(stdout, "encrypt tabel=%d baris=%d penerima=%d byte=%d sha256=%s -> %s",
		res.Tables, res.Rows, len(res.Recipients), res.Bytes, res.SHA256, *out)
	for _, r := range res.Recipients {
		say(stdout, "  penerima %s", r)
	}
	return exitOK
}

// verifyCmd implements `archive verify -file -manifest [-gpg gpg] [-tmp dir]`.
func verifyCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("file", "", "berkas arsip terenkripsi (wajib)")
	manifest := fs.String("manifest", "", "salinan MANIFEST.json yang disimpan terpisah (wajib)")
	bin := fs.String("gpg", "gpg", "program gpg")
	tmp := fs.String("tmp", "", "induk folder dekripsi sementara (default TMPDIR); dihapus sesudahnya")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *file == "" || *manifest == "" || fs.NArg() != 0 {
		say(stderr, "verify: -file dan -manifest wajib")
		return exitUsage
	}
	expected, err := os.ReadFile(*manifest)
	if err != nil {
		say(stderr, "verify: manifest: %v", err)
		return exitUsage
	}
	ctx, cancel := runContext()
	defer cancel()
	o, err := archive.Open(ctx, newGPG(*bin), *file, *tmp, expected)
	if err != nil {
		say(stderr, "verify: GAGAL: %v", err)
		return exitReject
	}
	if err := o.Close(); err != nil {
		say(stderr, "verify: folder sementara tidak terhapus: %v", err)
		return exitReject
	}
	say(stdout, "verify LULUS tabel=%d baris=%d byte=%d (sha256 tiap berkas cocok dengan manifest)", o.Manifest.Tables, o.Manifest.Rows, o.Manifest.Bytes)
	return exitOK
}

// restoreCmd implements `archive restore -file (-manifest | -no-manifest) -dsn <arc_*> -yes [-allow-host h] [-gpg] [-tmp]`.
// The DSN comes from -dsn or PAYROLL_ARCHIVE_RESTORE_DSN and is never printed.
func restoreCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("file", "", "berkas arsip terenkripsi (wajib)")
	dsn := fs.String("dsn", "", "DSN DB sementara arc_* yang kosong (atau env "+RestoreDSNEnv+"); host loopback atau -allow-host")
	yes := fs.Bool("yes", false, "konfirmasi memuat arsip ke DB sementara (wajib)")
	manifest := fs.String("manifest", "", "salinan MANIFEST.json terpisah (wajib, kecuali -no-manifest)")
	noManifest := fs.Bool("no-manifest", false, "sengaja tanpa salinan manifest terpisah (hanya manifest di dalam arsip)")
	bin := fs.String("gpg", "gpg", "program gpg")
	tmp := fs.String("tmp", "", "induk folder dekripsi sementara (default TMPDIR); dihapus sesudahnya")
	var allow multiFlag
	fs.Var(&allow, "allow-host", "host DB sementara non-loopback yang diizinkan (persis, boleh berulang)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dsn == "" {
		*dsn = os.Getenv(RestoreDSNEnv)
	}
	if *file == "" || *dsn == "" || fs.NArg() != 0 {
		say(stderr, "restore: -file dan -dsn (atau %s) wajib", RestoreDSNEnv)
		return exitUsage
	}
	if (*manifest == "") == !*noManifest {
		say(stderr, "restore: pilih tepat satu: -manifest <salinan MANIFEST.json> atau -no-manifest")
		return exitUsage
	}
	if err := archive.CheckRestoreDSN(*dsn, allow); err != nil {
		say(stderr, "restore: DITOLAK: %v", err)
		return exitUsage
	}
	if !*yes {
		say(stderr, "restore: DITOLAK: tanpa -yes (arsip akan dimuat ke tabel %s<tabel> di DB sementara)", archive.RestorePrefix)
		return exitUsage
	}
	var expected []byte
	if *manifest != "" {
		b, err := os.ReadFile(*manifest)
		if err != nil {
			say(stderr, "restore: manifest: %v", err)
			return exitUsage
		}
		expected = b
	}
	ctx, cancel := runContext()
	defer cancel()
	o, err := archive.Open(ctx, newGPG(*bin), *file, *tmp, expected)
	if err != nil {
		say(stderr, "restore: GAGAL: %v", err)
		return exitReject
	}
	rep, rerr := archive.RestoreDB(ctx, *dsn, allow, o)
	if cerr := o.Close(); cerr != nil {
		say(stderr, "restore: folder sementara tidak terhapus: %v", cerr)
		rerr = errors.Join(rerr, cerr)
	}
	return restoreReport(rep, rerr, stdout, stderr)
}

func restoreReport(rep *archive.RestoreReport, err error, stdout, stderr io.Writer) int {
	if rep == nil {
		say(stderr, "restore: GAGAL: %v", err)
		if errors.Is(err, archive.ErrRestoreRefused) {
			return exitUsage
		}
		return exitReject
	}
	for _, t := range rep.Tables {
		status := "OK"
		if !t.OK {
			status = "BEDA"
		}
		say(stdout, "  %-4s %s -> %s manifest=%d dimuat=%d", status, t.Table, t.Target, t.Manifest, t.Loaded)
	}
	if err != nil || !rep.OK {
		say(stdout, "restore GAGAL db=%s tabel=%d latin1=%d", rep.Database, len(rep.Tables), rep.Lossy)
		say(stdout, "PENGINGAT: DROP DATABASE %s (bisa berisi sebagian data gaji tanpa enkripsi).", rep.Database)
		return exitReject
	}
	say(stdout, "restore LULUS db=%s tabel=%d latin1=%d (jumlah baris cocok dengan manifest)", rep.Database, len(rep.Tables), rep.Lossy)
	say(stdout, "PENGINGAT: DB %s berisi data gaji tanpa enkripsi; DROP DATABASE sesudah bukti dicatat (08§7 syarat 3).", rep.Database)
	return exitOK
}

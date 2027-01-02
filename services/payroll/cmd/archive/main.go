// Package main is the legacy-archive entry point (D-88 (6b), 08§7 syarat 3). Subcommands: manifest (T082), encrypt,
// verify, restore (T083). It reads PSV spools made by scripts/oracle/archive_spool.sql; there is no Oracle connection,
// and the only Postgres connection is restore's throwaway database. Keys and passphrases never pass through argv:
// encryption uses public keys from the GPG keyring, decryption the secret key through gpg-agent.
package main

import (
	"fmt"
	"os"
)

const usage = `usage:
  archive manifest -dir <folder hasil archive_spool.sql> [-out <MANIFEST.json>]
    Memeriksa folder spool (DONE.LST, TABLES.lst, <TABEL>.psv) lalu menulis MANIFEST.json (baris, byte, sha256 per berkas).
    Exit 0 = manifest ditulis, 1 = folder ditolak (tidak ada manifest), 2 = salah pakai.
  archive encrypt -dir <folder ber-MANIFEST.json> -out <arsip.gpg> -recipient <fingerprint> -recipient <fingerprint> [-gpg gpg]
    Membungkus folder (manifest dicek ulang) jadi satu berkas GPG AES-256 untuk minimal 2 penerima; salah satu kunci cukup.
    Cetak sha256 arsip. Exit 0 = arsip ditulis, 1 = folder ditolak, 2 = salah pakai/penerima kurang/keluaran sudah ada.
  archive verify -file <arsip.gpg> -manifest <MANIFEST.json terpisah> [-gpg gpg] [-tmp dir]
    Dekripsi ke folder sementara, cocokkan sha256/baris tiap berkas dengan manifest, hapus folder. Exit 0 = lulus, 1 = gagal.
  archive restore -file <arsip.gpg> (-manifest <MANIFEST.json> | -no-manifest) -dsn <DB arc_* kosong> -yes [-allow-host h]... [-gpg gpg] [-tmp dir]
    Dekripsi lalu muat tiap PSV ke arc_<tabel> (text) di DB sementara, cocokkan jumlah baris; laporan tanpa data.
    DSN boleh lewat env PAYROLL_ARCHIVE_RESTORE_DSN (password di PGPASSFILE/~/.pgpass). Diterima hanya host loopback
    atau -allow-host dan nama DB berawalan arc_; DB berschema payroll ditolak. Exit 0 = lulus, 1 = gagal, 2 = ditolak/salah pakai.
  Dekripsi (verify/restore) memakai kunci rahasia lewat gpg-agent: kunci berpassphrase butuh pinentry
  (terminal: export GPG_TTY=$(tty)). SIGINT/SIGTERM menghentikan gpg dan menghapus folder dekripsi.`

// Exit codes of the archive CLI.
const (
	exitOK     = 0
	exitReject = 1
	exitUsage  = 2
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(exitUsage)
	}
	switch os.Args[1] {
	case "manifest":
		os.Exit(manifestCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "encrypt":
		os.Exit(encryptCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "verify":
		os.Exit(verifyCmd(os.Args[2:], os.Stdout, os.Stderr))
	case "restore":
		os.Exit(restoreCmd(os.Args[2:], os.Stdout, os.Stderr))
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(exitUsage)
	}
}

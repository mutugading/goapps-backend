// Package main is the legacy-archive entry point (D-88 (6b), T082, 08§7 syarat 3). Subcommand: manifest.
// It only reads a folder of PSV spools made by scripts/oracle/archive_spool.sql; there is no Oracle or Postgres connection.
package main

import (
	"fmt"
	"os"
)

const usage = `usage:
  archive manifest -dir <folder hasil archive_spool.sql> [-out <MANIFEST.json>]
    Memeriksa folder spool (DONE.LST, TABLES.lst, <TABEL>.psv) lalu menulis MANIFEST.json (baris, byte, sha256 per berkas).
    Exit 0 = manifest ditulis, 1 = folder ditolak (tidak ada manifest), 2 = salah pakai.`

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
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(exitUsage)
	}
}

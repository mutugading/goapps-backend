package main

import (
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/archive"
)

// manifestCmd implements `archive manifest`.
func manifestCmd(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("manifest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "folder hasil archive_spool.sql (wajib)")
	out := fs.String("out", "", "berkas keluaran (default <dir>/MANIFEST.json)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *dir == "" || fs.NArg() != 0 {
		_, _ = fmt.Fprintln(stderr, "manifest: -dir wajib") //nolint:errcheck // nothing to do if stderr fails
		return exitUsage
	}
	m, err := archive.BuildManifest(*dir)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "manifest: DITOLAK:", err) //nolint:errcheck // nothing to do if stderr fails
		return exitReject
	}
	dest := *out
	if dest == "" {
		dest = filepath.Join(*dir, archive.ManifestFile)
	}
	if err := archive.WriteManifest(dest, m); err != nil {
		_, _ = fmt.Fprintln(stderr, "manifest:", err) //nolint:errcheck // nothing to do if stderr fails
		return exitUsage
	}
	_, _ = fmt.Fprintf(stdout, "manifest tabel=%d baris=%d byte=%d -> %s\n", m.Tables, m.Rows, m.Bytes, dest) //nolint:errcheck // nothing to do if stdout fails
	return exitOK
}

package archive

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

// Rejections of the bundle layer. Messages carry table names, counts and hashes only, never row data.
var (
	ErrManifestMismatch = errors.New("manifest tidak cocok")
	ErrChecksum         = errors.New("isi arsip tidak cocok dengan manifest")
	ErrBadMember        = errors.New("isi arsip tidak dikenal")
	ErrOutputExists     = errors.New("berkas keluaran sudah ada")
)

// maxDiffs bounds the differences listed in one error.
const maxDiffs = 20

// EncryptResult is what `archive encrypt` reports: counts, the recipients and the hash of the encrypted file (the
// "hash arsip" of 08§7 langkah 6).
type EncryptResult struct {
	Tables     int
	Rows       int64
	Recipients []string
	SHA256     string
	Bytes      int64
}

// Encrypt packs a spool folder (DONE.LST, TABLES.lst, <TABEL>.psv, MANIFEST.json) into one tar stream and encrypts it
// with GPG for every recipient. The folder's MANIFEST.json must exist and equal a fresh BuildManifest of the folder,
// and every file is re-hashed while it is written, so the archive holds exactly what the manifest describes. out must
// not exist; on failure it is removed.
func Encrypt(ctx context.Context, g GPG, dir, out string, recipients []string) (*EncryptResult, error) {
	fprs, err := NormalizeRecipients(recipients)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(out); err == nil {
		return nil, fmt.Errorf("%w: %s", ErrOutputExists, out)
	}
	if err := g.CheckRecipients(ctx, fprs); err != nil {
		return nil, err
	}
	m, mb, err := folderManifest(dir)
	if err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		werr := writeBundle(pw, dir, m, mb)
		_ = pw.CloseWithError(werr) //nolint:errcheck // CloseWithError never fails
		done <- werr
	}()
	encErr := g.Encrypt(ctx, pr, out, fprs)
	_ = pr.CloseWithError(io.ErrClosedPipe) //nolint:errcheck // unblock the writer when gpg stopped early
	if werr := <-done; werr != nil || encErr != nil {
		_ = os.Remove(out) //nolint:errcheck // best effort: never leave a partial archive
		return nil, errors.Join(werr, encErr)
	}
	n, err := g.RecipientCount(ctx, out)
	if err == nil && n != len(fprs) {
		err = fmt.Errorf("%w: arsip memuat %d penerima, diminta %d", ErrRecipients, n, len(fprs))
	}
	if err != nil {
		_ = os.Remove(out) //nolint:errcheck // best effort
		return nil, err
	}
	sum, size, err := fileSHA256(out)
	if err != nil {
		return nil, err
	}
	return &EncryptResult{Tables: m.Tables, Rows: m.Rows, Recipients: fprs, SHA256: sum, Bytes: size}, nil
}

// folderManifest rebuilds the manifest of dir and requires the stored MANIFEST.json to describe the same content.
func folderManifest(dir string) (*Manifest, []byte, error) {
	m, err := BuildManifest(dir)
	if err != nil {
		return nil, nil, err
	}
	stored, err := os.ReadFile(filepath.Join(dir, ManifestFile)) //nolint:gosec // operator-supplied folder
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %s tidak ada di folder (jalankan archive manifest dulu)", ErrManifestMismatch, ManifestFile)
	}
	if err := sameManifest(stored, m); err != nil {
		return nil, nil, err
	}
	mb, err := MarshalManifest(m)
	if err != nil {
		return nil, nil, err
	}
	return m, mb, nil
}

// bundleOrder is the member order of the tar stream: manifest first so a reader can plan, then the lists and tables.
func bundleOrder(m *Manifest) []string {
	names := make([]string, 0, 3+len(m.Files))
	names = append(names, ManifestFile, TablesFile, DoneFile)
	for _, f := range m.Files {
		names = append(names, f.File)
	}
	return names
}

func writeBundle(w io.Writer, dir string, m *Manifest, mb []byte) error {
	tw := tar.NewWriter(w)
	want := map[string]FileEntry{}
	for _, f := range m.Files {
		want[f.File] = f
	}
	for _, name := range bundleOrder(m) {
		if name == ManifestFile {
			if err := writeMember(tw, name, int64(len(mb)), bytes.NewReader(mb)); err != nil {
				return err
			}
			continue
		}
		if err := copyMember(tw, dir, name, want); err != nil {
			return err
		}
	}
	return tw.Close()
}

// copyMember streams one file into the tar while hashing it; a file changed since the manifest was built aborts.
func copyMember(tw *tar.Writer, dir, name string, want map[string]FileEntry) error {
	f, err := os.Open(filepath.Join(dir, name)) //nolint:gosec // name comes from the validated manifest
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only handle
	st, err := f.Stat()
	if err != nil {
		return err
	}
	h := sha256.New()
	if err := writeMember(tw, name, st.Size(), io.TeeReader(f, h)); err != nil {
		return err
	}
	if e, ok := want[name]; ok && (e.Bytes != st.Size() || e.SHA256 != hex.EncodeToString(h.Sum(nil))) {
		return fmt.Errorf("%w: %s berubah sejak manifest dibuat", ErrChecksum, name)
	}
	return nil
}

func writeMember(tw *tar.Writer, name string, size int64, r io.Reader) error {
	hdr := &tar.Header{Name: name, Mode: 0o600, Size: size, ModTime: time.Unix(0, 0), Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	n, err := io.Copy(tw, r)
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("%w: %s berubah ukuran saat dibaca", ErrChecksum, name)
	}
	return nil
}

// memberAllowed accepts only the flat names a spool folder can hold, so a crafted archive cannot write elsewhere.
func memberAllowed(name string) bool {
	switch name {
	case ManifestFile, TablesFile, DoneFile:
		return true
	}
	return strings.HasSuffix(name, PSVSuffix) && identRe.MatchString(strings.TrimSuffix(name, PSVSuffix))
}

// extract writes the tar stream into the empty folder dir: regular files with allowed flat names only, each once.
func extract(r io.Reader, dir string) error {
	tr := tar.NewReader(r)
	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: tar: %v", ErrBadMember, err) //nolint:errorlint // cause is informational
		}
		if hdr.Typeflag != tar.TypeReg || !memberAllowed(hdr.Name) || seen[hdr.Name] {
			return fmt.Errorf("%w: %q", ErrBadMember, hdr.Name)
		}
		seen[hdr.Name] = true
		// hdr.Name is a flat allow-listed name (memberAllowed); checked again explicitly so no separator or ".." can
		// reach the file system (zip slip, CodeQL go/zipslip).
		name := filepath.Base(hdr.Name)
		if name != hdr.Name || strings.Contains(name, "..") {
			return fmt.Errorf("%w: %q", ErrBadMember, hdr.Name)
		}
		if err := writeExtracted(filepath.Join(dir, name), tr, hdr.Size); err != nil { //nolint:gosec // G305: name validated above
			return err
		}
	}
	if !seen[ManifestFile] {
		return fmt.Errorf("%w: %s tidak ada di arsip", ErrManifestMismatch, ManifestFile)
	}
	return nil
}

func writeExtracted(path string, r io.Reader, size int64) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // flat validated name in our temp dir
	if err != nil {
		return err
	}
	n, err := io.Copy(f, r)
	cerr := f.Close()
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("%w: %s terpotong", ErrBadMember, filepath.Base(path))
	}
	return cerr
}

// Opened is a decrypted archive in a private temporary folder. Close removes the folder.
type Opened struct {
	Dir      string
	Manifest *Manifest
}

// Close removes the decrypted folder.
func (o *Opened) Close() error { return os.RemoveAll(o.Dir) }

// Open decrypts file into a new 0700 folder under tmpParent (default os.TempDir), then checks it: the content must
// equal the MANIFEST.json packed inside (rebuilt with BuildManifest, so sha256/rows/columns of every table) and, when
// expected is not nil, that inner manifest must equal expected (the operator's separate copy). Any failure removes
// the folder.
func Open(ctx context.Context, g GPG, file, tmpParent string, expected []byte) (*Opened, error) {
	dir, err := os.MkdirTemp(tmpParent, "payroll-archive-")
	if err != nil {
		return nil, err
	}
	o := &Opened{Dir: dir}
	fail := func(err error) (*Opened, error) {
		_ = o.Close() //nolint:errcheck // best effort cleanup of plaintext
		return nil, err
	}
	if err := g.Decrypt(ctx, file, func(r io.Reader) error { return extract(r, dir) }); err != nil {
		return fail(err)
	}
	inner, err := os.ReadFile(filepath.Join(dir, ManifestFile)) //nolint:gosec // our temp dir
	if err != nil {
		return fail(err)
	}
	fresh, err := BuildManifest(dir)
	if err != nil {
		return fail(fmt.Errorf("%w: %w", ErrChecksum, err))
	}
	if err := sameManifest(inner, fresh); err != nil {
		return fail(fmt.Errorf("%w: %w", ErrChecksum, err))
	}
	if expected != nil {
		if err := sameManifest(expected, fresh); err != nil {
			return fail(err)
		}
	}
	o.Manifest = fresh
	return o, nil
}

// sameManifest parses raw (a MANIFEST.json) and compares it with m field by field, listing the differences.
func sameManifest(raw []byte, m *Manifest) error {
	var got Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		return fmt.Errorf("%w: manifest rusak: %v", ErrManifestMismatch, err) //nolint:errorlint // parse cause is informational
	}
	if reflect.DeepEqual(&got, m) {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrManifestMismatch, strings.Join(manifestDiff(&got, m), "; "))
}

// manifestDiff names what differs between a manifest (want) and the content (got), without row data.
func manifestDiff(want, got *Manifest) []string {
	var d []string
	if want.Version != got.Version || want.TablesListSHA != got.TablesListSHA {
		d = append(d, "versi/sha256 TABLES.lst beda")
	}
	w, g := map[string]FileEntry{}, map[string]FileEntry{}
	for _, f := range want.Files {
		w[f.Table] = f
	}
	for _, f := range got.Files {
		g[f.Table] = f
	}
	names := make([]string, 0, len(w)+len(g))
	for n := range w {
		names = append(names, n)
	}
	for n := range g {
		if _, ok := w[n]; !ok {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		a, inW := w[n]
		b, inG := g[n]
		switch {
		case !inG:
			d = append(d, n+": ada di manifest, tidak ada di arsip")
		case !inW:
			d = append(d, n+": ada di arsip, tidak ada di manifest")
		case a != b || want.ColumnsPerTable[n] != got.ColumnsPerTable[n]:
			d = append(d, fmt.Sprintf("%s: baris %d/%d, byte %d/%d, kolom %d/%d, sha256 sama=%t",
				n, a.Rows, b.Rows, a.Bytes, b.Bytes, want.ColumnsPerTable[n], got.ColumnsPerTable[n], a.SHA256 == b.SHA256))
		}
	}
	if len(d) == 0 {
		d = append(d, fmt.Sprintf("total tabel %d/%d, baris %d/%d", want.Tables, got.Tables, want.Rows, got.Rows))
	}
	if len(d) > maxDiffs {
		d = append(d[:maxDiffs:maxDiffs], fmt.Sprintf("... dan %d lainnya", len(d)-maxDiffs))
	}
	return d
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path) //nolint:gosec // our own output
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }() //nolint:errcheck // read-only handle
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

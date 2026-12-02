package drive

import (
	"archive/tar"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// NewSnapshotID is a fresh snapshot id: the time and a random suffix.
func NewSnapshotID(now time.Time) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// BundleName is the archive's name in a snapshot's folder.
func BundleName(snap string) string { return "bundle-" + snap + ".tar.gz" }

// ManifestName is the manifest's name in a snapshot's folder.
const ManifestName = "MANIFEST.md"

// WriteBundle packs p's files into outDir/bundle-<snap>.tar.gz and writes outDir/MANIFEST.md. Every file is opened
// again without following links and must still be the regular file of the size scanned and still under the root,
// so a file swapped for a link after the scan is refused rather than followed. Entries carry no owner and mode 0644.
func WriteBundle(p Plan, snap, email, outDir string, now time.Time) error {
	if !ValidSnapshot(snap) {
		return invalidf("snapshot %q", snap)
	}
	if err := p.Blocked(); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(outDir, BundleName(snap)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	sums := make([]string, len(p.Files))
	for i, e := range p.Files {
		sum, err := addFile(tw, p.Root, e, now)
		if err != nil {
			return err
		}
		sums[i] = sum
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, ManifestName), []byte(manifest(p, snap, email, sums, now)), 0o600)
}

func addFile(tw *tar.Writer, root string, e Entry, now time.Time) (string, error) {
	if real, err := filepath.EvalSymlinks(e.abs); err != nil || real != e.abs || !within(root, real) {
		return "", fmt.Errorf("%w: %s changed since the scan", ErrUnsafePath, e.Rel)
	}
	src, err := os.OpenFile(e.abs, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", fmt.Errorf("%w: %s: %v", ErrUnsafePath, e.Rel, err)
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() || fi.Size() != e.Size {
		return "", fmt.Errorf("%w: %s changed since the scan", ErrUnsafePath, e.Rel)
	}
	hdr := &tar.Header{Name: e.Rel, Mode: 0o644, Size: e.Size, ModTime: now.UTC().Truncate(time.Second),
		Typeflag: tar.TypeReg, Format: tar.FormatPAX}
	if err := tw.WriteHeader(hdr); err != nil {
		return "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tw, h), io.LimitReader(src, e.Size))
	if err != nil {
		return "", err
	}
	if n != e.Size {
		return "", fmt.Errorf("%w: %s shrank while packing", ErrUnsafePath, e.Rel)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// manifest is MANIFEST.md: what the snapshot holds, what was left out and why, and where results go.
func manifest(p Plan, snap, email string, sums []string, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Ensemble Drive Bridge snapshot %s\n\n", snap)
	fmt.Fprintf(&b, "- Created: %s\n- Source: %s\n- Google account: %s\n- Files: %d\n- Bytes: %d\n- Archive: %s\n",
		now.UTC().Format(time.RFC3339), p.Source, email, p.FileCount, p.TotalBytes, BundleName(snap))
	fmt.Fprintf(&b, "- Write results to: %s/%s/ (the same root folder)\n\n", OutDir, snap)
	b.WriteString("This snapshot is read-only input. Do not edit it in place; put every output file in the results folder.\n\n")
	if len(p.Excluded) > 0 {
		b.WriteString("## Left out\n\n")
		reasons := make([]string, 0, len(p.Excluded))
		for r := range p.Excluded {
			reasons = append(reasons, r)
		}
		sort.Strings(reasons)
		for _, r := range reasons {
			fmt.Fprintf(&b, "- %s: %d\n", r, p.Excluded[r])
		}
		b.WriteString("\n")
	}
	b.WriteString("## Files\n\n| path | bytes | sha256 |\n|---|---:|---|\n")
	for i, e := range p.Files {
		fmt.Fprintf(&b, "| %s | %d | %s |\n", strings.ReplaceAll(e.Rel, "|", `\|`), e.Size, sums[i])
	}
	return b.String()
}

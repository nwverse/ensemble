package drive

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Limits of what a pull-out brings back.
const (
	MaxPullFiles     = 5000
	MaxPullBytes     = 500 << 20
	MaxPullFileBytes = 200 << 20
)

// SafeRel is name as a path relative to a destination, or an error when it would leave it: absolute, a drive or
// UNC prefix, a backslash, a NUL, or any ".." element.
func SafeRel(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "\x00\\") || strings.HasPrefix(name, "/") || filepath.IsAbs(name) ||
		filepath.VolumeName(name) != "" || (len(name) > 1 && name[1] == ':') {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	for _, el := range strings.Split(name, "/") {
		if el == ".." {
			return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
		}
	}
	clean := path.Clean(name)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	return clean, nil
}

// joinUnder is dest/rel after SafeRel, checked to stay under dest.
func joinUnder(dest, name string) (string, error) {
	rel, err := SafeRel(name)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dest, filepath.FromSlash(rel))
	if !within(dest, p) || p == dest {
		return "", fmt.Errorf("%w: %q", ErrUnsafePath, name)
	}
	return p, nil
}

// budget counts what an extraction or a pull has written.
type budget struct {
	files int
	bytes int64
}

func (b *budget) take(n int64) error {
	b.files++
	b.bytes += n
	if b.files > MaxPullFiles {
		return fmt.Errorf("%w: more than %d files", ErrBlocked, MaxPullFiles)
	}
	if n > MaxPullFileBytes || b.bytes > MaxPullBytes {
		return fmt.Errorf("%w: more than the size limit", ErrBlocked)
	}
	return nil
}

// writeFile writes r to p (a new file, mode 0644: never executable), at most limit bytes.
func writeFile(p string, r io.Reader, limit int64) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = fmt.Errorf("%w: a file is larger than its header says", ErrBlocked)
	}
	return err
}

// ExtractTarGz unpacks a .tar.gz into dest: regular files and directories only (links, devices and the like are
// skipped and counted), every name checked against Zip Slip, every file written without exec bits.
func ExtractTarGz(archive, dest string) (skipped int, err error) {
	f, err := os.Open(archive)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var bud budget
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return skipped, nil
		}
		if err != nil {
			return skipped, err
		}
		p, err := joinUnder(dest, h.Name)
		if err != nil {
			return skipped, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(p, 0o755); err != nil {
				return skipped, err
			}
		case tar.TypeReg:
			if err := bud.take(h.Size); err != nil {
				return skipped, err
			}
			if err := writeFile(p, tr, h.Size); err != nil {
				return skipped, err
			}
		default:
			skipped++
		}
	}
}

// ExtractZip unpacks a .zip into dest under the same rules as ExtractTarGz.
func ExtractZip(archive, dest string) (skipped int, err error) {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return 0, err
	}
	defer zr.Close()
	var bud budget
	for _, zf := range zr.File {
		p, err := joinUnder(dest, zf.Name)
		if err != nil {
			return skipped, err
		}
		mode := zf.Mode()
		switch {
		case mode.IsDir():
			if err := os.MkdirAll(p, 0o755); err != nil {
				return skipped, err
			}
		case mode.IsRegular():
			if zf.UncompressedSize64 > MaxPullFileBytes {
				return skipped, fmt.Errorf("%w: %s is too large", ErrBlocked, zf.Name)
			}
			if err := bud.take(int64(zf.UncompressedSize64)); err != nil {
				return skipped, err
			}
			rc, err := zf.Open()
			if err != nil {
				return skipped, err
			}
			err = writeFile(p, rc, int64(zf.UncompressedSize64))
			rc.Close()
			if err != nil {
				return skipped, err
			}
		default:
			skipped++
		}
	}
	return skipped, nil
}

// SanitizeReport is what Sanitize found and did.
type SanitizeReport struct {
	Files     int      `json:"files"`
	Bytes     int64    `json:"bytes"`
	Removed   []string `json:"removed,omitempty"`   // links and special files deleted
	Extracted []string `json:"extracted,omitempty"` // archives unpacked next to themselves
	Skipped   int      `json:"skipped_entries,omitempty"`
}

// Sanitize makes a pulled tree safe to look at: symbolic links and special files are deleted, every file loses its
// exec bits, and .tar.gz/.tgz/.zip archives are unpacked into <name>.extracted/ under the Zip Slip rules.
func Sanitize(dir string) (SanitizeReport, error) {
	var rep SanitizeReport
	var archives []string
	var bud budget
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch m := fi.Mode(); {
		case m&os.ModeSymlink != 0 || (!m.IsDir() && !m.IsRegular()):
			rep.Removed = append(rep.Removed, filepath.ToSlash(rel))
			return os.Remove(p)
		case m.IsDir():
			return os.Chmod(p, 0o755)
		}
		if err := bud.take(fi.Size()); err != nil {
			return err
		}
		rep.Files++
		rep.Bytes += fi.Size()
		if err := os.Chmod(p, 0o644); err != nil {
			return err
		}
		lower := strings.ToLower(p)
		if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".zip") {
			archives = append(archives, p)
		}
		return nil
	})
	if err != nil {
		return rep, err
	}
	for _, a := range archives {
		dest := a + ".extracted"
		if err := os.Mkdir(dest, 0o755); err != nil {
			return rep, err
		}
		var skipped int
		if strings.HasSuffix(strings.ToLower(a), ".zip") {
			skipped, err = ExtractZip(a, dest)
		} else {
			skipped, err = ExtractTarGz(a, dest)
		}
		if err != nil {
			_ = os.RemoveAll(dest)
			rel, _ := filepath.Rel(dir, a)
			return rep, fmt.Errorf("%s: %w", filepath.ToSlash(rel), err)
		}
		rep.Skipped += skipped
		rel, _ := filepath.Rel(dir, dest)
		rep.Extracted = append(rep.Extracted, filepath.ToSlash(rel))
	}
	return rep, nil
}

// InsideGitWorkTree is whether dir or one of its parents holds a .git: pulled files never land in a work tree.
func InsideGitWorkTree(dir string) bool {
	d := filepath.Clean(dir)
	for {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return false
		}
		d = parent
	}
}

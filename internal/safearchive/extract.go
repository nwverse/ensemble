package safearchive

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Limits bound an extraction.
type Limits struct {
	// MaxRatio is the most the unpacked bytes may be of the archive's own size (30 means 30:1).
	MaxRatio int64
	// MaxBytes is the most bytes unpacked in all (the account's remaining quota).
	MaxBytes int64
	// MaxFiles is the most files unpacked.
	MaxFiles int
	// ScanBytes is how much of each file is scanned for secrets.
	ScanBytes int
}

// DefaultLimits are the gateway's.
var DefaultLimits = Limits{MaxRatio: 30, MaxBytes: 1 << 30, MaxFiles: 5000, ScanBytes: 2 << 20}

// Report is what an extraction did.
type Report struct {
	Files       int      `json:"files"`
	Bytes       int64    `json:"bytes"`
	Skipped     int      `json:"skipped_entries,omitempty"` // links, devices and the like
	Quarantined []string `json:"quarantined,omitempty"`     // toolchain configuration and files with secrets, renamed
	Secrets     []string `json:"secret_kinds,omitempty"`
}

// IsArchive is whether name is a kind Extract unpacks.
func IsArchive(name string) bool {
	n := strings.ToLower(name)
	return strings.HasSuffix(n, ".zip") || strings.HasSuffix(n, ".tar") || strings.HasSuffix(n, ".tar.gz") || strings.HasSuffix(n, ".tgz")
}

// extractor writes entries under dest within the limits.
type extractor struct {
	dest   string
	lim    Limits
	budget int64
	rep    Report
	seen   map[string]bool
}

// Extract unpacks archive (by its name: .zip, .tar, .tar.gz, .tgz) into dest, which must exist. On error dest may hold
// part of the archive: the caller removes it.
func Extract(archive, dest string, lim Limits) (Report, error) {
	fi, err := os.Stat(archive)
	if err != nil {
		return Report{}, err
	}
	budget := lim.MaxBytes
	if lim.MaxRatio > 0 {
		if byRatio := fi.Size() * lim.MaxRatio; budget <= 0 || byRatio < budget {
			budget = byRatio
		}
	}
	x := &extractor{dest: dest, lim: lim, budget: budget, seen: map[string]bool{}}
	n := strings.ToLower(archive)
	switch {
	case strings.HasSuffix(n, ".zip"):
		err = x.zip(archive)
	case strings.HasSuffix(n, ".tar.gz") || strings.HasSuffix(n, ".tgz"):
		err = x.tar(archive, true)
	case strings.HasSuffix(n, ".tar"):
		err = x.tar(archive, false)
	default:
		err = fmt.Errorf("%w: not an archive", ErrBlocked)
	}
	return x.rep, err
}

// target is where an entry goes: checked, toolchain configuration renamed. An entry already named *.quarantined is
// refused: it could pose as a file this package quarantined, or collide with one.
func (x *extractor) target(name string) (string, error) {
	rel, err := SafeRel(strings.TrimPrefix(name, "./"))
	if err != nil {
		return "", err
	}
	if HasQuarantineName(rel) {
		return "", fmt.Errorf("%w: an entry is already named *%s", ErrBlocked, QuarantineSuffix)
	}
	if q, changed := Quarantined(rel); changed {
		x.rep.Quarantined = append(x.rep.Quarantined, q)
		rel = q
	}
	return JoinUnder(x.dest, rel)
}

func (x *extractor) mkdir(p string) error { return os.MkdirAll(p, 0o700) }

// file writes one regular file, counting it against the budget as it streams.
func (x *extractor) file(p string, r io.Reader) error {
	x.rep.Files++
	if x.lim.MaxFiles > 0 && x.rep.Files > x.lim.MaxFiles {
		return fmt.Errorf("%w: more than %d files", ErrBlocked, x.lim.MaxFiles)
	}
	// Case-insensitive: on macOS and Windows "A.txt" and "a.txt" are one file, and a second entry would overwrite (or,
	// for .VSCODE vs .vscode, slip past) the first.
	key := strings.ToLower(p)
	if x.seen[key] {
		return fmt.Errorf("%w: an entry appears twice", ErrBlocked)
	}
	x.seen[key] = true
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	remaining := x.budget - x.rep.Bytes
	scan := &capBuffer{max: x.lim.ScanBytes}
	n, err := io.Copy(io.MultiWriter(f, scan), io.LimitReader(r, remaining+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	x.rep.Bytes += n
	if err != nil {
		return err
	}
	if n > remaining {
		return fmt.Errorf("%w: unpacks to more than the archive's %d:1 ratio or the quota", ErrBlocked, x.lim.MaxRatio)
	}
	if kinds := FindSecrets(scan.Bytes()); len(kinds) > 0 {
		x.rep.Secrets = appendNew(x.rep.Secrets, kinds...)
		if strings.HasSuffix(strings.ToLower(p), QuarantineSuffix) {
			// Already renamed as toolchain configuration: once is enough.
			return nil
		}
		q := p + QuarantineSuffix
		if err := os.Rename(p, q); err != nil {
			return err
		}
		rel, _ := filepath.Rel(x.dest, q)
		x.rep.Quarantined = append(x.rep.Quarantined, filepath.ToSlash(rel))
	}
	return nil
}

func appendNew(list []string, add ...string) []string {
	for _, a := range add {
		found := false
		for _, l := range list {
			found = found || l == a
		}
		if !found {
			list = append(list, a)
		}
	}
	return list
}

func (x *extractor) tar(archive string, gz bool) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = f
	if gz {
		g, err := gzip.NewReader(f)
		if err != nil {
			return err
		}
		defer g.Close()
		r = g
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			p, err := x.target(h.Name)
			if err != nil {
				return err
			}
			if err := x.mkdir(p); err != nil {
				return err
			}
		case tar.TypeReg:
			p, err := x.target(h.Name)
			if err != nil {
				return err
			}
			if err := x.file(p, tr); err != nil {
				return err
			}
		default:
			x.rep.Skipped++
		}
	}
}

func (x *extractor) zip(archive string) error {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, zf := range zr.File {
		mode := zf.Mode()
		switch {
		case mode.IsDir():
			p, err := x.target(zf.Name)
			if err != nil {
				return err
			}
			if err := x.mkdir(p); err != nil {
				return err
			}
		case mode.IsRegular():
			p, err := x.target(zf.Name)
			if err != nil {
				return err
			}
			// The declared size is not trusted: the copy is bounded by the budget whatever the header says.
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			err = x.file(p, rc)
			rc.Close()
			if err != nil {
				return err
			}
		default:
			x.rep.Skipped++
		}
	}
	return nil
}

// capBuffer keeps the first max bytes written to it.
type capBuffer struct {
	bytes.Buffer
	max int
}

func (c *capBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.Len(); room > 0 {
		if len(p) > room {
			c.Buffer.Write(p[:room])
		} else {
			c.Buffer.Write(p)
		}
	}
	return len(p), nil
}

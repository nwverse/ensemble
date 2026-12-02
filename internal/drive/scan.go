package drive

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Limits of one snapshot.
const (
	MaxFiles      = 5000
	MaxFileBytes  = 50 << 20
	MaxTotalBytes = 200 << 20
	// secretScanBytes is how much of each file the secret check reads.
	secretScanBytes = 2 << 20
	// sampleLimit is how many excluded paths per reason a plan keeps for the card.
	sampleLimit = 5
)

// Entry is one file a snapshot will carry.
type Entry struct {
	Rel  string `json:"path"` // slash separated, relative to the source directory
	Size int64  `json:"size"`
	abs  string
}

// SecretHit is a file that looks like it holds a credential. It names the kinds found, never the value.
type SecretHit struct {
	Rel   string   `json:"path"`
	Kinds []string `json:"kinds"`
}

// Plan is what a sync-in would send: the dry run the confirmation card shows.
type Plan struct {
	Root       string              `json:"-"`
	Source     string              `json:"source"` // the source directory's base name
	Files      []Entry             `json:"-"`
	FileCount  int                 `json:"files"`
	TotalBytes int64               `json:"bytes"`
	Excluded   map[string]int      `json:"excluded"`
	Samples    map[string][]string `json:"excluded_samples,omitempty"`
	Secrets    []SecretHit         `json:"secrets,omitempty"`
}

// Blocked is why the plan may not be sent, nil when it may.
func (p Plan) Blocked() error {
	if len(p.Secrets) > 0 {
		var names []string
		for _, s := range p.Secrets {
			names = append(names, s.Rel+"("+strings.Join(s.Kinds, ",")+")")
		}
		return fmt.Errorf("%w: files look like they hold credentials: %s — remove them or add them to .gitignore", ErrBlocked, strings.Join(names, "; "))
	}
	if p.FileCount == 0 {
		return fmt.Errorf("%w: nothing to send after the exclusions", ErrBlocked)
	}
	if p.FileCount > MaxFiles {
		return fmt.Errorf("%w: %d files, more than %d", ErrBlocked, p.FileCount, MaxFiles)
	}
	if p.TotalBytes > MaxTotalBytes {
		return fmt.Errorf("%w: %d bytes, more than %d", ErrBlocked, p.TotalBytes, MaxTotalBytes)
	}
	return nil
}

// CheckSource is the source directory, resolved: an absolute directory that is not the file system's root or the
// home directory itself.
func CheckSource(dir string) (string, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return "", invalidf("source_dir must be an absolute path")
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return "", invalidf("source_dir: %v", err)
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.IsDir() {
		return "", invalidf("source_dir is not a directory")
	}
	if real == string(filepath.Separator) {
		return "", invalidf("source_dir may not be the file system root")
	}
	if home, err := os.UserHomeDir(); err == nil {
		if h, err := filepath.EvalSymlinks(home); err == nil && h == real {
			return "", invalidf("source_dir may not be the home directory itself; name the project directory")
		}
	}
	return real, nil
}

// Scan is the plan of sending dir: every regular file in it that is not on the blacklist, not ignored by a
// .gitignore, not a symbolic link and not too large, each read for credentials.
func Scan(dir string) (Plan, error) {
	root, err := CheckSource(dir)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Root: root, Source: filepath.Base(root), Excluded: map[string]int{}, Samples: map[string][]string{}}
	ign := &ignoreSet{}
	exclude := func(reason, rel string) {
		p.Excluded[reason]++
		if len(p.Samples[reason]) < sampleLimit {
			p.Samples[reason] = append(p.Samples[reason], rel)
		}
	}
	var walk func(absDir, relDir string) error
	walk = func(absDir, relDir string) error {
		if b, err := os.ReadFile(filepath.Join(absDir, ".gitignore")); err == nil {
			ign.add(relDir, string(b))
		}
		ents, err := os.ReadDir(absDir)
		if err != nil {
			return err
		}
		for _, e := range ents {
			name := e.Name()
			abs := filepath.Join(absDir, name)
			rel := name
			if relDir != "" {
				rel = relDir + "/" + name
			}
			fi, err := os.Lstat(abs)
			if err != nil {
				return err
			}
			mode := fi.Mode()
			isDir := mode.IsDir()
			switch {
			case Blacklisted(name, isDir):
				exclude(ReasonBlacklist, rel)
				continue
			case mode&os.ModeSymlink != 0:
				if escapes(root, abs) {
					exclude(ReasonSymlinkEscape, rel)
				} else {
					exclude(ReasonSymlink, rel)
				}
				continue
			case ign.ignored(rel, isDir):
				exclude(ReasonGitignore, rel)
				continue
			case isDir:
				if err := walk(abs, rel); err != nil {
					return err
				}
				continue
			case !mode.IsRegular():
				exclude(ReasonSpecial, rel)
				continue
			case fi.Size() > MaxFileBytes:
				exclude(ReasonTooLarge, rel)
				continue
			}
			kinds, err := secretsIn(abs)
			if err != nil {
				return err
			}
			if len(kinds) > 0 {
				p.Secrets = append(p.Secrets, SecretHit{Rel: rel, Kinds: kinds})
			}
			p.Files = append(p.Files, Entry{Rel: rel, Size: fi.Size(), abs: abs})
			p.TotalBytes += fi.Size()
			if len(p.Files) > MaxFiles {
				break
			}
		}
		return nil
	}
	if err := walk(root, ""); err != nil {
		return Plan{}, err
	}
	sort.Slice(p.Files, func(i, j int) bool { return p.Files[i].Rel < p.Files[j].Rel })
	p.FileCount = len(p.Files)
	return p, nil
}

// escapes is whether the symbolic link at link resolves outside root (or does not resolve).
func escapes(root, link string) bool {
	t, err := filepath.EvalSymlinks(link)
	if err != nil {
		return true
	}
	return !within(root, t)
}

// within is whether p is root or under it (both cleaned, absolute).
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func secretsIn(abs string) ([]string, error) {
	f, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, secretScanBytes))
	if err != nil {
		return nil, err
	}
	return FindSecrets(b), nil
}

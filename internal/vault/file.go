package vault

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// KeySize is the size of a vault key: AES-256.
const KeySize = 32

func LoadKey(path string, create bool) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && create {
		return newKey(path)
	}
	if err != nil {
		return nil, err
	}
	if err := ownerOnly(path); err != nil {
		return nil, err
	}
	if len(raw) == KeySize {
		return raw, nil
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(key) != KeySize {
		return nil, fmt.Errorf("%s is not a vault key (64 hex digits)", path)
	}
	return key, nil
}

func newKey(path string) ([]byte, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return LoadKey(path, false)
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.WriteString(hex.EncodeToString(key) + "\n"); err != nil {
		_ = f.Close()
		return nil, err
	}
	return key, f.Close()
}

func ownerOnly(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is readable by others (mode %v); it must be 0600", path, fi.Mode().Perm())
	}
	return nil
}

type fileStamp struct {
	exists  bool
	dev     uint64
	ino     uint64
	size    int64
	modNano int64
}

func statStamp(path string) (fileStamp, error) {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return fileStamp{}, nil
	}
	if err != nil {
		return fileStamp{}, err
	}
	st := fileStamp{exists: true, size: fi.Size(), modNano: fi.ModTime().UnixNano()}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok && sys != nil {
		st.dev = uint64(sys.Dev)
		st.ino = sys.Ino
	}
	return st, nil
}

// File is a Vault in one encrypted file: a JSON map of account id to credential, sealed with AES-256-GCM under a
// key kept elsewhere and bound to the space's name. Its decrypted map is cached in memory keyed by the file's
// (dev, inode, size, mtime), avoiding repeated disk reads and AES-GCM/JSON allocations on every Get while still
// observing atomic replacements from external `import` processes immediately.
type File struct {
	path        string
	aead        cipher.AEAD
	aad         []byte
	mu          sync.Mutex
	space       string
	cachedValid bool
	cachedStamp fileStamp
	cachedCreds map[string]string
}

type sealed struct {
	Version int    `json:"v"`
	Nonce   []byte `json:"nonce"`
	Data    []byte `json:"data"`
}

func OpenFile(path string, key []byte, space string) (*File, error) {
	if len(key) != KeySize {
		return nil, errors.New("vault: the key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &File{path: path, aead: aead, aad: []byte("personal-agent-club credentials v1 space=" + space), space: space}, nil
}

func (f *File) readLocked() (map[string]string, error) {
	stamp, err := statStamp(f.path)
	if err != nil {
		return nil, err
	}
	if !stamp.exists {
		f.cachedValid = true
		f.cachedStamp = stamp
		f.cachedCreds = map[string]string{}
		return f.cachedCreds, nil
	}
	if f.cachedValid && f.cachedStamp == stamp && stamp.ino != 0 {
		return f.cachedCreds, nil
	}
	raw, err := os.ReadFile(f.path)
	if errors.Is(err, fs.ErrNotExist) {
		f.cachedValid = true
		f.cachedStamp = fileStamp{}
		f.cachedCreds = map[string]string{}
		return f.cachedCreds, nil
	}
	if err != nil {
		return nil, err
	}
	var s sealed
	if err := json.Unmarshal(raw, &s); err != nil || s.Version != 1 {
		return nil, fmt.Errorf("vault: %s is not a credentials file", f.path)
	}
	plain, err := f.aead.Open(nil, s.Nonce, s.Data, f.aad)
	if err != nil {
		return nil, fmt.Errorf("vault: %s does not open with this key", f.path)
	}
	creds := map[string]string{}
	if err := json.Unmarshal(plain, &creds); err != nil {
		return nil, fmt.Errorf("vault: %s is damaged", f.path)
	}
	if postStamp, sErr := statStamp(f.path); sErr == nil && postStamp.exists {
		f.cachedValid = true
		f.cachedStamp = postStamp
		f.cachedCreds = creds
	}
	return creds, nil
}

func (f *File) writeLocked(creds map[string]string) error {
	plain, err := json.Marshal(creds)
	if err != nil {
		return err
	}
	nonce := make([]byte, f.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	out, err := json.Marshal(sealed{Version: 1, Nonce: nonce, Data: f.aead.Seal(nil, nonce, plain, f.aad)})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(f.path), ".credentials-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(out); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), f.path); err != nil {
		f.cachedValid = false
		return err
	}
	if stamp, sErr := statStamp(f.path); sErr == nil && stamp.exists {
		f.cachedValid = true
		f.cachedStamp = stamp
		f.cachedCreds = maps.Clone(creds)
	} else {
		f.cachedValid = false
	}
	return nil
}

func (f *File) update(change func(map[string]string)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, err := f.readLocked()
	if err != nil {
		return err
	}
	next := maps.Clone(cur)
	if next == nil {
		next = map[string]string{}
	}
	change(next)
	return f.writeLocked(next)
}

func (f *File) Check() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := f.readLocked()
	return err
}

func (f *File) Put(_ context.Context, accountID, credential string) error {
	return f.update(func(m map[string]string) { m[accountID] = credential })
}

func (f *File) Get(_ context.Context, accountID string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	creds, err := f.readLocked()
	if err != nil {
		return "", false, err
	}
	c, ok := creds[accountID]
	return c, ok, nil
}

func (f *File) Delete(_ context.Context, accountID string) error {
	return f.update(func(m map[string]string) { delete(m, accountID) })
}

func (f *File) CompareAndPut(_ context.Context, accountID, old, credential string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	cur, err := f.readLocked()
	if err != nil {
		return false, err
	}
	if c, ok := cur[accountID]; !ok || c != old {
		return false, nil
	}
	next := maps.Clone(cur)
	next[accountID] = credential
	return true, f.writeLocked(next)
}

func (f *File) String() string { return fmt.Sprintf("vault.File(space %s)", f.space) }

func (f *File) GoString() string { return f.String() }

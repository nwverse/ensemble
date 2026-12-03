package vault

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemory(t *testing.T) {
	ctx := context.Background()
	v := NewMemory()
	if _, ok, _ := v.Get(ctx, "a000000000001"); ok {
		t.Fatal("empty vault has a credential")
	}
	if err := v.Put(ctx, "a000000000001", "secret-value-1"); err != nil {
		t.Fatal(err)
	}
	if c, ok, _ := v.Get(ctx, "a000000000001"); !ok || c != "secret-value-1" {
		t.Fatalf("got %q %v", c, ok)
	}
	for _, s := range []string{fmt.Sprint(v), fmt.Sprintf("%v", v), fmt.Sprintf("%+v", v), fmt.Sprintf("%#v", v)} {
		if strings.Contains(s, "secret-value-1") {
			t.Fatalf("formatting leaks the credential: %s", s)
		}
	}
	_ = v.Delete(ctx, "a000000000001")
	if _, ok, _ := v.Get(ctx, "a000000000001"); ok {
		t.Fatal("deleted credential still there")
	}
}

func TestFileVault(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "key")
	key, err := LoadKey(keyPath, true)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(keyPath); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", fi.Mode())
	}
	again, err := LoadKey(keyPath, true)
	if err != nil || !bytes.Equal(again, key) {
		t.Fatal("the key changed on the second load", err)
	}
	path := filepath.Join(dir, "spaces", "default", "credentials.enc")
	v, err := OpenFile(path, key, "default")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := v.Get(ctx, "a000000000001"); ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := v.Put(ctx, "a000000000001", "secret-value-1"); err != nil {
		t.Fatal(err)
	}
	if err := v.Put(ctx, "a000000000002", "secret-value-2"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if bytes.Contains(raw, []byte("secret-value")) || bytes.Contains(raw, []byte("a000000000001")) {
		t.Fatalf("the file is not encrypted: %s", raw)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	other, _ := OpenFile(path, key, "default")
	if c, ok, _ := other.Get(ctx, "a000000000001"); !ok || c != "secret-value-1" {
		t.Fatalf("a second reader sees %q", c)
	}
	_ = v.Delete(ctx, "a000000000001")
	if _, ok, _ := other.Get(ctx, "a000000000001"); ok {
		t.Fatal("deleted credential still there")
	}
	wrong := make([]byte, KeySize)
	if w, _ := OpenFile(path, wrong, "default"); w != nil {
		if _, _, err := w.Get(ctx, "a000000000002"); err == nil {
			t.Fatal("opened with the wrong key")
		}
	}
	moved, _ := OpenFile(path, key, "other")
	if _, _, err := moved.Get(ctx, "a000000000002"); err == nil {
		t.Fatal("opened as another space")
	}
	for _, s := range []string{fmt.Sprint(v), fmt.Sprintf("%#v", v), fmt.Sprintf("%+v", v)} {
		if strings.Contains(s, "secret") || strings.Contains(s, hex.EncodeToString(key)) {
			t.Fatalf("formatting leaks: %s", s)
		}
	}
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadKey(keyPath, true); err == nil {
		t.Fatal("a key readable by others was accepted")
	}
	bad := filepath.Join(dir, "bad")
	_ = os.WriteFile(bad, []byte("short"), 0o600)
	if _, err := LoadKey(bad, false); err == nil {
		t.Fatal("a short key was accepted")
	}
	if _, err := LoadKey(filepath.Join(dir, "missing"), false); err == nil {
		t.Fatal("a missing key was created")
	}
	// the raw 32 bytes the Persona shell's own key file once held
	rawPath := filepath.Join(dir, "club.key")
	_ = os.WriteFile(rawPath, key, 0o600)
	if got, err := LoadKey(rawPath, true); err != nil || !bytes.Equal(got, key) {
		t.Fatalf("a raw key: %v", err)
	}
	if again, _ := os.ReadFile(rawPath); !bytes.Equal(again, key) {
		t.Fatal("a raw key file was rewritten")
	}
}

// compareAndPutCases checks CompareAndPut on v: it stores only over the expected credential and never recreates a
// deleted entry.
func compareAndPutCases(t *testing.T, v Vault) {
	t.Helper()
	ctx := context.Background()
	const id = "a000000000001"
	if ok, err := v.CompareAndPut(ctx, id, "", "secret-value-1"); ok || err != nil {
		t.Fatalf("missing entry: stored %v, %v", ok, err)
	}
	if _, found, _ := v.Get(ctx, id); found {
		t.Fatal("CompareAndPut created a missing entry")
	}
	if err := v.Put(ctx, id, "secret-value-1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := v.CompareAndPut(ctx, id, "secret-value-other", "secret-value-2"); ok || err != nil {
		t.Fatalf("mismatch: stored %v, %v", ok, err)
	}
	if c, _, _ := v.Get(ctx, id); c != "secret-value-1" {
		t.Fatalf("mismatch overwrote: %q", c)
	}
	if ok, err := v.CompareAndPut(ctx, id, "secret-value-1", "secret-value-2"); !ok || err != nil {
		t.Fatalf("match: stored %v, %v", ok, err)
	}
	if c, _, _ := v.Get(ctx, id); c != "secret-value-2" {
		t.Fatalf("match stored %q", c)
	}
	if err := v.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if ok, err := v.CompareAndPut(ctx, id, "secret-value-2", "secret-value-3"); ok || err != nil {
		t.Fatalf("deleted entry: stored %v, %v", ok, err)
	}
	if _, found, _ := v.Get(ctx, id); found {
		t.Fatal("CompareAndPut recreated a deleted entry")
	}
}

func TestMemoryCompareAndPut(t *testing.T) { compareAndPutCases(t, NewMemory()) }

func TestFileCompareAndPut(t *testing.T) {
	dir := t.TempDir()
	key, err := LoadKey(filepath.Join(dir, "key"), true)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "credentials.enc")
	v, err := OpenFile(path, key, "default")
	if err != nil {
		t.Fatal(err)
	}
	compareAndPutCases(t, v)
	// What it stored is on disk, not only in the cache.
	if err := v.Put(context.Background(), "a000000000002", "secret-value-1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := v.CompareAndPut(context.Background(), "a000000000002", "secret-value-1", "secret-value-2"); !ok || err != nil {
		t.Fatal(ok, err)
	}
	fresh, err := OpenFile(path, key, "default")
	if err != nil {
		t.Fatal(err)
	}
	if c, _, _ := fresh.Get(context.Background(), "a000000000002"); c != "secret-value-2" {
		t.Fatalf("reopened vault holds %q", c)
	}
}

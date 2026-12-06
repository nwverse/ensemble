//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDataOwnerCheck(t *testing.T) {
	dir := t.TempDir()
	if err := checkDataOwner(dir); err != nil {
		t.Fatalf("own directory refused: %v", err)
	}
	if err := checkDataOwner(filepath.Join(dir, "missing")); err != nil {
		t.Fatalf("a directory still to be created is refused: %v", err)
	}
	if err := ownerMismatch("/d", 1000, 1000); err != nil {
		t.Fatal(err)
	}
	if err := ownerMismatch("/d", 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := ownerMismatch("/d", 1000, 0); err == nil || !strings.Contains(err.Error(), "root") {
		t.Fatalf("root on a user's directory: %v", err)
	}
	if err := ownerMismatch("/d", 1001, 1000); err == nil || !strings.Contains(err.Error(), "same user") {
		t.Fatalf("another user's directory: %v", err)
	}
	_ = os.Remove(dir)
}

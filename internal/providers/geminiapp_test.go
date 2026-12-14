package providers

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/ensemble/internal/provider/geminiapp"
)

// gemini_app is registered only on macOS and only with its helper configured: on Linux CI (and with no helper) it is
// left out, never listed as a broken provider.
func TestGeminiAppRegistration(t *testing.T) {
	r, err := Registry(Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Get(geminiapp.Name); ok {
		t.Fatal("registered without a helper")
	}
	helper := filepath.Join(t.TempDir(), "gemini-ax-helper")
	r, err = Registry(Config{GeminiAppHelper: helper, GeminiAppStateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	_, ok := r.Get(geminiapp.Name)
	if ok != geminiapp.Supported() {
		t.Fatalf("registered = %v on a system where Supported = %v", ok, geminiapp.Supported())
	}
	t.Setenv(EnvGeminiApp, " "+helper+" ")
	t.Setenv(EnvGeminiAppState, "/tmp/state")
	if c := FromEnv(); c.GeminiAppHelper != helper || c.GeminiAppStateDir != "/tmp/state" {
		t.Fatalf("FromEnv = %+v", c)
	}
}

package vault

import (
	"context"
	"path/filepath"
	"testing"
)

func BenchmarkFileVaultGetCached(b *testing.B) {
	ctx := context.Background()
	dir := b.TempDir()
	key, err := LoadKey(filepath.Join(dir, "key"), true)
	if err != nil {
		b.Fatal(err)
	}
	v, err := OpenFile(filepath.Join(dir, "credentials.enc"), key, "default")
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if err := v.Put(ctx, "acct_"+string(rune('a'+i)), `{"machine_id":"local","backend":"ego"}`); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, ok, err := v.Get(ctx, "acct_c"); err != nil || !ok {
			b.Fatal(ok, err)
		}
	}
}

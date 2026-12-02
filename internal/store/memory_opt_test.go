package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/unicode/norm"

	"github.com/nwverse/ensemble/internal/protocol"
)

func legacyCJKTokens(text string) string {
	var cjk []rune
	for _, r := range norm.NFKC.String(indexText(text)) {
		if isCJK(r) {
			cjk = append(cjk, r)
		}
	}
	var tokens []string
	for size := 2; size <= 3; size++ {
		for i := 0; i+size <= len(cjk); i++ {
			tokens = append(tokens, string(cjk[i:i+size]))
		}
	}
	return strings.Join(tokens, " ")
}

func TestCJKTokensExactParityAndSQLitePragmas(t *testing.T) {
	cases := []string{
		"",
		"pure ascii markdown **hello** world 12345",
		"单",
		"双字",
		"三字词",
		"深度审计并极致优化开源项目 Ensemble 的内存占用（Debian 12 + Chromium 渲染进程 PSS/RSS）",
		"全角ｶﾀｶﾅ与中文混合：测试 NFKC 归一化与 2-gram/3-gram 精确一致性！" + strings.Repeat("长对话历史消息内存复用测试。", 500),
	}
	for i, tc := range cases {
		got := CJKTokens(tc)
		want := legacyCJKTokens(tc)
		if got != want {
			t.Fatalf("case %d CJKTokens mismatch:\ngotlen=%d wantlen=%d", i, len(got), len(want))
		}
	}

	// Verify SQLite low-memory pragmas are active on opened stores.
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "club.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var cacheSize, tempStore, mmapSize, autoCkpt int64
	if err := s.db.QueryRow(`PRAGMA cache_size`).Scan(&cacheSize); err != nil || cacheSize != -512 {
		t.Fatalf("PRAGMA cache_size = %d, err=%v, want -512", cacheSize, err)
	}
	if err := s.db.QueryRow(`PRAGMA temp_store`).Scan(&tempStore); err != nil || tempStore != 1 {
		t.Fatalf("PRAGMA temp_store = %d, err=%v, want 1 (FILE)", tempStore, err)
	}
	if err := s.db.QueryRow(`PRAGMA mmap_size`).Scan(&mmapSize); err != nil || mmapSize != 0 {
		t.Fatalf("PRAGMA mmap_size = %d, err=%v, want 0", mmapSize, err)
	}
	if err := s.db.QueryRow(`PRAGMA wal_autocheckpoint`).Scan(&autoCkpt); err != nil || autoCkpt != 256 {
		t.Fatalf("PRAGMA wal_autocheckpoint = %d, err=%v, want 256", autoCkpt, err)
	}
}

func BenchmarkCJKTokens4K(b *testing.B) {
	sample := strings.Repeat("在内存受限的 Linux 服务器上深度优化多账号浏览器渲染进程与 SQLite 索引分配。", 80)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = CJKTokens(sample)
	}
}

func BenchmarkLegacyCJKTokens4K(b *testing.B) {
	sample := strings.Repeat("在内存受限的 Linux 服务器上深度优化多账号浏览器渲染进程与 SQLite 索引分配。", 80)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = legacyCJKTokens(sample)
	}
}

func BenchmarkSQLiteUpsertUnchangedMessages(b *testing.B) {
	ctx := context.Background()
	s, err := OpenSQLite(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.Close()
	_ = s.InsertAccount(ctx, Account{
		AccountID: "a1", Provider: "dots", DisplayName: "Dots", Status: protocol.AccountActive,
		CreatedAt: 1000, UpdatedAt: 1000,
	})
	_, _ = s.UpsertSessions(ctx, []Session{{
		SessionKey: "a1:s1", AccountID: "a1", Provider: "dots", ExternalID: "s1",
		Title: "Bench", Kind: protocol.KindMain, CanSend: true, UpdatedAt: 1000,
	}}, 1000)
	msgs := make([]Message, 32)
	for i := range msgs {
		msgs[i] = Message{
			ExternalID:   fmt.Sprintf("m_%d", i),
			Position:     int64(i + 1),
			Role:         protocol.RoleAssistant,
			CreateTimeMs: int64(1000 + i),
			Blocks:       []protocol.Block{{Type: "text", Text: strings.Repeat("不变的历史消息内容用于测试同步轮询零反序列化开销。", 25)}},
		}
	}
	if _, err := s.UpsertMessages(ctx, "a1:s1", msgs, 2000); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if n, err := s.UpsertMessages(ctx, "a1:s1", msgs, int64(3000+i)); err != nil || n != 0 {
			b.Fatalf("UpsertMessages = %d, %v", n, err)
		}
	}
}

package extension

import (
	"strings"
	"testing"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/provider"
)

// A refused start is explained for the account's own provider: ChatGPT Work's TASK_MODE_UNAVAILABLE is about its 工作
// mode and a ChatGPT account, never Gemini's 任务 mode or a Google account (as 0.7.46 told chatgpt_work users).
func TestStartWordsNameTheRightProvider(t *testing.T) {
	for _, tc := range []struct {
		code, provider string
		want, never    []string
	}{
		{provider.CodeTaskMode, "chatgpt_work", []string{"ChatGPT", "「工作」模式", "chatgpt.com"}, []string{"Gemini", "Google", "任务"}},
		{provider.CodeTaskMode, "chatgpt_chat", []string{"ChatGPT", "「聊天」模式"}, []string{"Gemini", "Google"}},
		{provider.CodeTaskMode, "gemini_tasks", []string{"Gemini", "「任务」模式", "Google 账号"}, []string{"ChatGPT"}},
		{provider.CodeTaskMode, "cue", []string{"没能切换到"}, []string{"Gemini", "Google", "ChatGPT"}},
		{provider.CodeModelUnavailable, "chatgpt_chat", []string{"没能切换到指定的模型", "ChatGPT 账号"}, []string{"Google"}},
		{provider.CodeModelUnavailable, "gemini_tasks", []string{"没能切换到指定的模型", "Google 账号"}, []string{"ChatGPT"}},
		{provider.CodeStartUnconfirmed, "chatgpt_work", []string{"不要重新派活"}, nil},
	} {
		words, ok := startWords(tc.code, tc.provider)
		if !ok {
			t.Errorf("%s %s: no words", tc.code, tc.provider)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(words, w) {
				t.Errorf("%s %s: %q lacks %q", tc.code, tc.provider, words, w)
			}
		}
		for _, w := range tc.never {
			if strings.Contains(words, w) {
				t.Errorf("%s %s: %q says %q", tc.code, tc.provider, words, w)
			}
		}
	}
	if _, ok := startWords(provider.CodeRateLimited, "chatgpt_chat"); ok {
		t.Error("a rate limit has start words")
	}
}

// Why chatgpt.com did not take a message reaches the assistant and the pages in words, not only as a code.
func TestChatGPTPageRefusalsHaveWords(t *testing.T) {
	for code, want := range map[string]string{
		provider.CodeCodexMode:     "停在 Codex 模式",
		provider.CodeProNotOffered: "没有 Pro 这一档",
		provider.CodePageConfirm:   "点「知道了」",
	} {
		err := explain("zh", protocol.Failure(code, "start session failed: "+code), place{Provider: "chatgpt_chat", Browser: true})
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %q lacks %q", code, err, want)
		}
		if notice := core.SendFailedNotice(code); strings.Contains(notice, "（错误码") {
			t.Errorf("%s: a failed send's notice has only the code: %q", code, notice)
		}
	}
}

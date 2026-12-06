package provider

import "testing"

func TestSanitizeProbePath(t *testing.T) {
	for in, want := range map[string]string{
		"/customize/connectors":                           "/customize/connectors",
		"https://gemini.google.com/u/1/apps?hl=en#top":    "/u/1/apps",
		"https://claude.ai":                               "/",
		"/oauth/callback?code=abc123&state=xyz":           "/oauth/callback",
		"/chat/3f2a9c1e-7b4d-4e8a-9c1f-0123456789ab":      "/chat/:id",
		"/share/ghp_0123456789abcdefghij":                 "/share/:id",
		"/u/0/app/abcdef0123456789abcdef0123456789abcdef": "/u/0/app/:id",
		"/settings/Connectors":                            "/settings/Connectors",
		"/a b/<script>":                                   "/:id/:id",
		"":                                                "",
		"customize/connectors":                            "",
		"javascript:alert(1)":                             "",
		"https://user:pw@claude.ai/customize/connectors?token=abc": "/customize/connectors",
	} {
		if got := SanitizeProbePath(in); got != want {
			t.Errorf("SanitizeProbePath(%q) = %q, want %q", in, got, want)
		}
	}
	long := "/"
	for i := 0; i < 40; i++ {
		long += "abc/"
	}
	if got := SanitizeProbePath(long); len(got) > maxProbePathLen {
		t.Errorf("long path kept %d bytes", len(got))
	}
}

func TestMCPProbeReasonOfCode(t *testing.T) {
	for code, want := range map[string]string{
		"":                "",
		CodeAuthFailed:    MCPProbeSignedOut,
		CodeHumanCheck:    MCPProbeHumanCheck,
		CodeBrowserBusy:   MCPProbeBrowserBusy,
		CodeUnavailable:   MCPProbeUnsupported,
		CodeUpstreamError: MCPProbeBrowserError,
		CodeNetworkError:  MCPProbeBrowserError,
		CodeRateLimited:   MCPProbeBrowserError,
	} {
		if got := MCPProbeReasonOfCode(code); got != want {
			t.Errorf("%q: %q, want %q", code, got, want)
		}
	}
}

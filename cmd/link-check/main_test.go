package main

import (
	"bytes"
	"strings"
	"testing"
)

const testHubID = "11111111-1111-4111-8111-111111111111"

func TestRefusesBeforeConnecting(t *testing.T) {
	for name, args := range map[string][]string{
		"nothing":           nil,
		"plain http":        {"-hub", "http://hub.invalid", "-hub-id", testHubID},
		"pairing link":      {"-hub", "persona://link?code=secret-code", "-hub-id", testHubID},
		"query":             {"-hub", "https://hub.invalid/?code=secret-code", "-hub-id", testHubID},
		"user":              {"-hub", "https://me:secret-code@hub.invalid", "-hub-id", testHubID},
		"no hub id":         {"-hub", "https://hub.invalid"},
		"short fingerprint": {"-hub", "https://hub.invalid", "-hub-id", testHubID, "-fp", "abc"},
		"socks":             {"-hub", "https://hub.invalid", "-hub-id", testHubID, "-proxy", "socks5://127.0.0.1:1"},
		"proxy password":    {"-hub", "https://hub.invalid", "-hub-id", testHubID, "-proxy", "http://me:secret-code@127.0.0.1:1"},
		"closed no port":    {"-hub", "https://hub.invalid", "-hub-id", testHubID, "-closed", "host"},
		"extra":             {"-hub", "https://hub.invalid", "-hub-id", testHubID, "secret-code"},
	} {
		var out, errs bytes.Buffer
		if code := run(t.Context(), args, &out, &errs); code != 2 || out.Len() != 0 || strings.Contains(errs.String(), "secret-code") {
			t.Errorf("%s: exit %d, %q, %q", name, code, out.String(), errs.String())
		}
	}
}

func TestExitCodeSaysFailed(t *testing.T) {
	var out, errs bytes.Buffer
	// Nothing listens on the discard port of loopback.
	code := run(t.Context(), []string{"-hub", "https://127.0.0.1:9", "-hub-id", testHubID, "-json"}, &out, &errs)
	if code != 1 || !strings.Contains(out.String(), `"code":"connect_failed"`) || strings.Contains(out.String(), "127.0.0.1") {
		t.Fatalf("exit %d: %s %s", code, out.String(), errs.String())
	}
}

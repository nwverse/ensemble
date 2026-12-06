package provider

import (
	"context"
	"errors"
	"testing"
)

type fakePairer struct {
	begin    MCPPairStage
	beginErr error
	finish   MCPPairStage
	codes    []string
}

func (f *fakePairer) BeginMCPPair(context.Context, string, MCPPairRequest) (MCPPairStage, error) {
	return f.begin, f.beginErr
}

func (f *fakePairer) FinishMCPPair(_ context.Context, _ string, _ MCPPairRequest, code string) (MCPPairStage, error) {
	f.codes = append(f.codes, code)
	return f.finish, nil
}

var pairReq = MCPPairRequest{ServerURL: "https://gw.example.test/mcp", IssuerOrigin: "https://gw.example.test", Name: "Ensemble"}

// A pairing code is minted only once the browser is on the gateway's own authorization page: exact origin, exact
// path, the authorize state. Anything else (another host, a look-alike host, another page of the gateway, a stop
// for sign-in, a human check or a busy tab, an error) mints nothing and types nothing.
func TestRunMCPAutoPairMintsOnlyOnTheGatewayOrigin(t *testing.T) {
	ctx := context.Background()
	at := func(origin, path string) MCPPairStage {
		return MCPPairStage{State: MCPPairAuthorize, Origin: origin, Path: path}
	}
	for _, tc := range []struct {
		name  string
		begin MCPPairStage
		err   error
		want  MCPPairState
	}{
		{"third-party host", at("https://evil.example", "/oauth/authorize"), nil, MCPPairOriginMismatch},
		{"look-alike host", at("https://gw.example.test.evil.example", "/oauth/authorize"), nil, MCPPairOriginMismatch},
		{"plain http", at("http://gw.example.test", "/oauth/authorize"), nil, MCPPairOriginMismatch},
		{"other port", at("https://gw.example.test:8443", "/oauth/authorize"), nil, MCPPairOriginMismatch},
		{"another gateway page", at("https://gw.example.test", "/oauth/register"), nil, MCPPairOriginMismatch},
		{"no origin", at("", "/oauth/authorize"), nil, MCPPairOriginMismatch},
		{"signed out", MCPPairStage{State: MCPPairSignedOut}, nil, MCPPairSignedOut},
		{"human check", MCPPairStage{State: MCPPairHumanCheck}, nil, MCPPairHumanCheck},
		{"busy", MCPPairStage{State: MCPPairBrowserBusy}, nil, MCPPairBrowserBusy},
		{"unrecognized", MCPPairStage{State: MCPPairUnrecognized}, nil, MCPPairUnrecognized},
		{"plan", MCPPairStage{State: MCPPairPlanBlocked}, nil, MCPPairPlanBlocked},
		{"already", MCPPairStage{State: MCPPairAlready}, nil, MCPPairAlready},
		{"error: human check", MCPPairStage{}, &Error{Code: CodeHumanCheck}, MCPPairHumanCheck},
		{"error: signed out", MCPPairStage{}, &Error{Code: CodeAuthFailed}, MCPPairSignedOut},
		{"error: busy", MCPPairStage{}, &Error{Code: CodeBrowserBusy}, MCPPairBrowserBusy},
		{"error: other", MCPPairStage{}, errors.New("boom"), MCPPairFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := &fakePairer{begin: tc.begin, beginErr: tc.err, finish: MCPPairStage{State: MCPPairSubmitted}}
			minted := 0
			st, _ := RunMCPAutoPair(ctx, p, "cred", pairReq, func(context.Context) (string, func(), error) {
				minted++
				return "CODE-SECRET", nil, nil
			})
			if st.State != tc.want || minted != 0 || len(p.codes) != 0 {
				t.Fatalf("state %s minted %d typed %v, want %s and nothing minted", st.State, minted, p.codes, tc.want)
			}
		})
	}
}

// On the gateway's page the code is minted once and handed to the second step; a code not accepted is spent again.
func TestRunMCPAutoPairSuccessAndCancel(t *testing.T) {
	ctx := context.Background()
	begin := MCPPairStage{State: MCPPairAuthorize, Origin: "https://gw.example.test", Path: "/oauth/authorize", SettingsURL: "https://claude.ai/plugins"}
	for _, tc := range []struct {
		finish    MCPPairState
		cancelled bool
	}{
		{MCPPairSubmitted, false},
		{MCPPairCodeRejected, true},
		{MCPPairOriginMismatch, true},
		{MCPPairFailed, true},
	} {
		p := &fakePairer{begin: begin, finish: MCPPairStage{State: tc.finish}}
		minted, cancelled := 0, false
		st, err := RunMCPAutoPair(ctx, p, "cred", pairReq, func(context.Context) (string, func(), error) {
			minted++
			return "TICKET-SECRET", func() { cancelled = true }, nil
		})
		if err != nil || st.State != tc.finish || minted != 1 || len(p.codes) != 1 || p.codes[0] != "TICKET-SECRET" ||
			cancelled != tc.cancelled || st.SettingsURL != begin.SettingsURL {
			t.Fatalf("%s: %+v %v minted %d codes %v cancelled %v", tc.finish, st, err, minted, p.codes, cancelled)
		}
	}
	// A mint that fails types nothing.
	p := &fakePairer{begin: begin, finish: MCPPairStage{State: MCPPairSubmitted}}
	if st, err := RunMCPAutoPair(ctx, p, "cred", pairReq, func(context.Context) (string, func(), error) {
		return "", nil, errors.New("db locked")
	}); err == nil || st.State != MCPPairFailed || len(p.codes) != 0 {
		t.Fatalf("failed mint: %+v %v %v", st, err, p.codes)
	}
}

// The request must name the gateway: the server URL on the issuer's origin at /mcp.
func TestCheckMCPPairRequest(t *testing.T) {
	if err := CheckMCPPairRequest(pairReq); err != nil {
		t.Fatal(err)
	}
	for _, r := range []MCPPairRequest{
		{ServerURL: "https://other.example/mcp", IssuerOrigin: "https://gw.example.test"},
		{ServerURL: "https://gw.example.test/", IssuerOrigin: "https://gw.example.test"},
		{ServerURL: "https://gw.example.test/mcp?x=1", IssuerOrigin: "https://gw.example.test"},
		{ServerURL: "https://gw.example.test/mcp", IssuerOrigin: "https://gw.example.test/path"},
		{ServerURL: "https://gw.example.test/mcp", IssuerOrigin: ""},
		{ServerURL: "ftp://gw.example.test/mcp", IssuerOrigin: "ftp://gw.example.test"},
		{ServerURL: "https://user@gw.example.test/mcp", IssuerOrigin: "https://gw.example.test"},
	} {
		if err := CheckMCPPairRequest(r); err == nil {
			t.Errorf("accepted %+v", r)
		}
		p := &fakePairer{begin: MCPPairStage{State: MCPPairAuthorize, Origin: r.IssuerOrigin, Path: "/oauth/authorize"}}
		if _, err := RunMCPAutoPair(context.Background(), p, "c", r, func(context.Context) (string, func(), error) {
			t.Fatal("minted for a bad request")
			return "", nil, nil
		}); err == nil {
			t.Errorf("ran %+v", r)
		}
	}
	if OriginOf("https://GW.Example.test:443/x?y") != "https://gw.example.test:443" || OriginOf("javascript:alert(1)") != "" {
		t.Fatal("OriginOf")
	}
}

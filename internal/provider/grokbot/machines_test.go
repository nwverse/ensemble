package grokbot

import (
	"context"
	"testing"

	"github.com/nwverse/ensemble/internal/provider"
	"github.com/nwverse/ensemble/internal/provider/providertest"
)

func TestMachineIsTheAccountsOneComputer(t *testing.T) {
	const path = "/aiserver.v1.SandBoxService/GetSandBoxRunState"
	for _, tc := range []struct {
		status int
		body   any
		state  provider.MachineState
		note   provider.MachineNote
		code   string
	}{
		{200, map[string]any{"state": "SANDBOX_RUN_STATE_RUNNING"}, provider.MachineRunning, "", ""},
		{200, map[string]any{"state": "SANDBOX_RUN_STATE_STARTING"}, provider.MachineStarting, "", ""},
		{200, map[string]any{"state": "SANDBOX_RUN_STATE_PAUSED"}, provider.MachineStopped, provider.MachineNoteAsleep, ""},
		{200, map[string]any{"state": "SANDBOX_RUN_STATE_STOPPED"}, provider.MachineStopped, "", ""},
		{200, map[string]any{"state": "SANDBOX_RUN_STATE_NOT_RUNNING"}, provider.MachineUnknown, provider.MachineNoteUnread, ""},
		{200, map[string]any{"state": "SANDBOX_RUN_STATE_UNSPECIFIED"}, provider.MachineUnknown, provider.MachineNoteUnread, ""},
		{200, map[string]any{}, provider.MachineUnknown, provider.MachineNoteUnread, ""},
		{401, map[string]any{}, "", "", provider.CodeAuthFailed},
		{429, map[string]any{}, "", "", provider.CodeRateLimited},
		{503, map[string]any{}, "", "", provider.CodeUpstreamError},
	} {
		srv := providertest.Serve(t, func(c providertest.Call) providertest.Answer {
			if c.Path != path { // EnsureSandBox and every other call could wake it
				t.Errorf("asked %s", c.Path)
			}
			return providertest.Answer{Status: tc.status, Body: tc.body}
		})
		got, err := New(Options{Origin: srv.URL}).ListMachines(context.Background(), "fake-key", 50)
		if n := len(srv.Calls()); n != 1 {
			t.Errorf("%v: %d calls", tc.body, n)
		}
		if tc.code != "" {
			if provider.CodeOf(err) != tc.code {
				t.Errorf("%d: %v", tc.status, err)
			}
			continue
		}
		want := provider.Machine{ID: MachineID, URL: MachineURL, State: tc.state, Note: tc.note}
		if err != nil || got.Partial || len(got.Machines) != 1 || got.Machines[0] != want {
			t.Errorf("%v: %+v %v", tc.body, got, err)
		}
	}
	if _, err := New(Options{Origin: "http://127.0.0.1:1"}).ReadMachine(context.Background(), "fake-key", "other"); provider.CodeOf(err) != provider.CodeNotFound {
		t.Errorf("another id: %v", err)
	}
}

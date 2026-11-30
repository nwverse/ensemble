package provider

import (
	"context"
	"testing"
)

type plainAdapter struct{}

func (plainAdapter) Name() string       { return "plain" }
func (plainAdapter) Connection() string { return "server" }
func (plainAdapter) Verify(context.Context, string) (RemoteAccount, error) {
	return RemoteAccount{}, nil
}
func (plainAdapter) ListSessions(context.Context, string) ([]RemoteSession, error) { return nil, nil }
func (plainAdapter) ListMessages(context.Context, string, SessionRef, ListOptions) (RemotePage, error) {
	return RemotePage{}, nil
}
func (plainAdapter) Send(context.Context, string, SessionRef, Outgoing, SendContext) (SendResult, error) {
	return SendResult{}, nil
}

type creator struct{ plainAdapter }

func (creator) CreateSession(context.Context, string, string, string) (RemoteSession, SendResult, error) {
	return RemoteSession{}, SendResult{}, nil
}

type telling struct {
	creator
	can bool
}

func (t telling) SupportsStart() bool { return t.can }

func TestCanStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    Adapter
		want bool
	}{
		{"no SessionCreator", plainAdapter{}, false},
		{"SessionCreator", creator{}, true},
		{"SessionCreator that can", telling{can: true}, true},
		{"SessionCreator that cannot", telling{can: false}, false},
	} {
		if got := CanStart(tc.a); got != tc.want {
			t.Errorf("%s: CanStart = %v, want %v", tc.name, got, tc.want)
		}
	}
}

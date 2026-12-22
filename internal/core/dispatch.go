package core

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/nwverse/ensemble/internal/protocol"
)

// Call answers one protocol call in a space: method is the full name (agentsrc.status, club.info, …), params its
// JSON (empty or null for none). Errors are *protocol.Error for the four protocol codes; anything else carries only a
// message. Both shells answer through here.
func (c *Club) Call(ctx context.Context, space, method string, params json.RawMessage) (any, error) {
	if method == protocol.MethodClubInfo {
		return c.Info(), nil
	}
	ns, name, _ := strings.Cut(method, ".")
	if ns != protocol.AgentSourceNamespace && ns != protocol.ClubNamespace {
		return nil, protocol.Unsupported("unknown method " + method)
	}
	if _, ok := GroupMethod(method); ok {
		s, err := c.Space(ctx, space)
		if err != nil {
			return nil, err
		}
		return s.groupCall(ctx, method, params)
	}
	if ns == protocol.ClubNamespace && !slices.Contains(clubMethods, method) {
		return nil, protocol.Unsupported("unknown method " + method)
	}
	if ns == protocol.AgentSourceNamespace && !slices.Contains(protocol.AgentSourceMethods, name) {
		return nil, protocol.Unsupported("unknown method " + method)
	}
	s, err := c.Space(ctx, space)
	if err != nil {
		return nil, err
	}
	res, err := s.call(ctx, method, name, params)
	if err != nil && !errorIsProtocol(err) {
		c.opts.Log.Warn("call failed", "space", space, "method", method, "err", err)
	}
	return res, err
}

// clubMethods are the club.* methods this version knows (answered or stubbed).
var clubMethods = append(slices.Clone(protocol.ClubMethods), protocol.ClubStubMethods...)

func (s *Space) call(ctx context.Context, method, name string, params json.RawMessage) (any, error) {
	if strings.HasPrefix(method, protocol.ClubNamespace+".") {
		return s.callClub(ctx, method, params)
	}
	switch name {
	case protocol.MethodStatus:
		return s.Status(ctx)
	case protocol.MethodSessions:
		return s.Sessions(ctx)
	case protocol.MethodMessages:
		var p protocol.MessagesParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		page, err := s.Messages(ctx, p)
		if err == nil && p.Cursor == "" && UserFacing(ctx) {
			// The owner opened the session (its newest page): refresh it in the background (stale-while-revalidate).
			// Only here, never in Messages itself, which the club's own scans call too.
			_, _ = s.RefreshSession(ctx, p.SessionKey, false)
		}
		return page, err
	case protocol.MethodSend:
		var p protocol.SendParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.Send(ctx, p)
	case protocol.MethodDeleteMessage:
		var p protocol.DeleteMessageParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return protocol.Empty{}, s.DeleteMessage(ctx, p)
	case protocol.MethodMarkRead:
		var p protocol.MarkReadParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return protocol.Empty{}, s.MarkRead(ctx, p)
	case protocol.MethodSearch:
		var p protocol.SearchParams
		if err := decode(params, &p); err != nil {
			return nil, err
		}
		return s.Search(ctx, p)
	}
	return nil, protocol.Unsupported("unknown method " + method)
}

func (s *Space) callClub(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case protocol.MethodClubAccountsAdd:
		return call(params, func(p protocol.AddAccountParams) (any, error) { return s.AddAccount(ctx, p) })
	case protocol.MethodClubAccountsUpdate:
		return call(params, func(p protocol.UpdateAccountParams) (any, error) { return s.UpdateAccount(ctx, p) })
	case protocol.MethodClubAccountsReplaceCred:
		return call(params, func(p protocol.ReplaceCredentialParams) (any, error) { return s.ReplaceCredential(ctx, p) })
	case protocol.MethodClubAccountsRemove:
		return call(params, func(p protocol.RemoveAccountParams) (any, error) { return protocol.Empty{}, s.RemoveAccount(ctx, p) })
	case protocol.MethodClubAccountsSync:
		return call(params, func(p protocol.AccountParams) (any, error) {
			if err := s.SyncAccount(ctx, p.AccountID); err != nil {
				return nil, err
			}
			return s.Account(ctx, p.AccountID)
		})
	case protocol.MethodClubAccountsModels:
		return call(params, func(p protocol.AccountParams) (any, error) { return s.RefreshAccountModels(ctx, p) })
	case protocol.MethodClubSessionsRefresh:
		return call(params, func(p protocol.SessionParams) (any, error) {
			started, err := s.RefreshSession(ctx, p.SessionKey, true)
			if err != nil {
				return nil, err
			}
			return protocol.RefreshResult{Started: started}, nil
		})
	case protocol.MethodClubLive:
		return call(params, func(p protocol.SessionParams) (any, error) { return s.Live(ctx, p) })
	case protocol.MethodClubSettingsGet:
		return s.Settings(ctx)
	case protocol.MethodClubSettingsSet:
		return call(params, func(p protocol.SettingsParams) (any, error) { return s.SetSettings(ctx, p) })
	case protocol.MethodClubOutboxDismiss:
		return call(params, func(p protocol.OutboxParams) (any, error) { return protocol.Empty{}, s.DismissOutbox(ctx, p) })
	case protocol.MethodClubLoginsGrokBotStart:
		return call(params, func(p protocol.GrokBotLoginStartParams) (any, error) { return s.StartGrokBotLogin(ctx, p) })
	case protocol.MethodClubLoginsGrokBotPoll:
		return call(params, func(p protocol.LoginParams) (any, error) { return s.PollGrokBotLogin(ctx, p) })
	case protocol.MethodClubLoginsGrokBotCancel:
		return call(params, func(p protocol.LoginParams) (any, error) { return protocol.Empty{}, s.CancelGrokBotLogin(ctx, p) })
	case protocol.MethodClubImport:
		return call(params, func(p protocol.ImportParams) (any, error) {
			return s.Import(ctx, p.Path, ImportOptions{OnlyProviders: p.OnlyProviders, DryRun: p.DryRun})
		})
	case protocol.MethodClubSessionsStart:
		return call(params, func(p protocol.StartSessionParams) (any, error) { return s.StartSession(ctx, p) })
	case protocol.MethodClubSessionsInterrupt:
		return call(params, func(p protocol.SessionParams) (any, error) { return protocol.Empty{}, s.InterruptSession(ctx, p) })
	case protocol.MethodClubAssistantSessionsSet:
		return call(params, func(p protocol.AssistantSessionsParams) (any, error) {
			return protocol.Empty{}, s.SetAssistantSessionKeys(ctx, p.SessionKeys)
		})
	case protocol.MethodClubLeasesList:
		return call(params, func(p protocol.ListFollowLeasesParams) (any, error) { return s.ListFollowLeases(ctx, p) })
	case protocol.MethodClubLeasesGrant:
		return call(params, func(p protocol.GrantFollowLeaseParams) (any, error) { return s.GrantFollowLease(ctx, p) })
	case protocol.MethodClubLeasesRevoke:
		return call(params, func(p protocol.RevokeFollowLeaseParams) (any, error) { return s.RevokeFollowLease(ctx, p) })
	case protocol.MethodClubBrowserMachines:
		return s.club.BrowserMachines(ctx)
	case protocol.MethodClubAccountsOpenBrowser:
		return call(params, func(p protocol.OpenBrowserParams) (any, error) { return s.OpenBrowser(ctx, p) })
	case protocol.MethodClubActionsRead:
		return call(params, func(p protocol.SessionParams) (any, error) { return s.ReadAction(ctx, p) })
	case protocol.MethodClubActionsResolve:
		return call(params, func(p protocol.ResolveActionParams) (any, error) { return s.ResolveAction(ctx, p) })
	}
	return nil, protocol.Unsupported(method + " is not implemented yet")
}

func call[P any](params json.RawMessage, f func(P) (any, error)) (any, error) {
	var p P
	if err := decode(params, &p); err != nil {
		return nil, err
	}
	return f(p)
}

func decode(params json.RawMessage, v any) error {
	params = bytes.TrimSpace(params)
	if len(params) == 0 || string(params) == "null" {
		return nil
	}
	if err := json.Unmarshal(params, v); err != nil {
		return badInput("invalid params: " + err.Error())
	}
	return nil
}

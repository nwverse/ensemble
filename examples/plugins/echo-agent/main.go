// Command echo-agent is the reference Ensemble agent plugin: a made-up service whose every reply echoes the message
// it was sent. It keeps everything in memory, so it only lives as long as the process, and it shows each part of the
// protocol a real plugin has: verifying a credential, listing sessions and messages, sending (with refusals and an
// unconfirmed send), and the optional quota, confirm_send, live_state, start and models capabilities.
//
// Build it with "go build -o echo-agent ." and see README.md for how Ensemble finds it.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/ensemble/pluginsdk"
)

func main() {
	if err := pluginsdk.Serve(newEchoAgent()); err != nil {
		log.Fatal(err)
	}
}

// Credentials look like this: a prefix, then at least credentialMinLen characters in all.
const (
	credentialPrefix = "echo-agent-"
	credentialMinLen = 16
	quotaLimit       = 100
	defaultModel     = "echo-small"
)

var models = []pluginsdk.ModelOption{
	{ID: "echo-small", Name: "Echo Small", Description: "Echoes quickly."},
	{ID: "echo-large", Name: "Echo Large", Description: "Echoes just the same, only larger."},
}

// echoAgent is the plugin. One mutex guards all its state: requests are handled concurrently.
type echoAgent struct {
	mu       sync.Mutex
	accounts map[string]*account // by account id
}

// account is one credential's state. Each credential is its own account.
type account struct {
	sessions    map[string]*session
	order       []string // session ids, in the order they were made
	sends       int      // messages stored, for the quota
	nextSession int      // sessions started, for the next one's id
}

type session struct {
	info      pluginsdk.Session
	messages  []pluginsdk.Message
	clientIDs map[string]string // client id → the external id of the user message it stored
}

func newEchoAgent() *echoAgent {
	return &echoAgent{accounts: map[string]*account{}}
}

func (e *echoAgent) Info() pluginsdk.Info {
	return pluginsdk.Info{
		Name:           "echo_agent",
		Label:          "Echo Agent",
		Version:        "0.1.0",
		CredentialHint: "Any text starting with echo-agent-, at least 16 characters (for example echo-agent-12345678).",
	}
}

// accountID is the account's id: derived from the credential, never the credential itself, since ids are stored and
// shown where a credential must not be.
func accountID(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return "echo-" + hex.EncodeToString(sum[:8])
}

// account checks the credential and returns its account, made on first use. The caller holds e.mu.
func (e *echoAgent) account(credential string) (*account, error) {
	if !strings.HasPrefix(credential, credentialPrefix) || len(credential) < credentialMinLen {
		return nil, &pluginsdk.Error{Code: pluginsdk.ReasonAuthFailed, HTTPStatus: 401}
	}
	id := accountID(credential)
	if a, ok := e.accounts[id]; ok {
		return a, nil
	}
	a := &account{sessions: map[string]*session{}}
	a.add(&session{info: pluginsdk.Session{ExternalID: "main", Title: "Main", Kind: pluginsdk.KindMain, CanSend: true}})
	notes := &session{info: pluginsdk.Session{ExternalID: "notes", Title: "Notes", Kind: pluginsdk.KindSide}}
	notes.append(pluginsdk.RoleAssistant, "This session is read-only.")
	a.add(notes)
	e.accounts[id] = a
	return a, nil
}

func (a *account) add(s *session) {
	s.clientIDs = map[string]string{}
	a.sessions[s.info.ExternalID] = s
	a.order = append(a.order, s.info.ExternalID)
}

func (a *account) session(ref pluginsdk.SessionRef) (*session, error) {
	s, ok := a.sessions[ref.ExternalID]
	if !ok {
		return nil, &pluginsdk.Error{Code: pluginsdk.ReasonNotFound, HTTPStatus: 404}
	}
	return s, nil
}

func (s *session) append(role, text string) pluginsdk.Message {
	now := time.Now().UnixMilli()
	n := int64(len(s.messages) + 1)
	m := pluginsdk.Message{
		ExternalID:   fmt.Sprintf("%s-m%d", s.info.ExternalID, n),
		Role:         role,
		Blocks:       []pluginsdk.Block{pluginsdk.TextBlock(text)},
		CreateTimeMs: now,
		Position:     n,
	}
	s.messages = append(s.messages, m)
	s.info.LastActivityMs = now
	return m
}

func (e *echoAgent) Verify(_ context.Context, credential string) (pluginsdk.Account, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, err := e.account(credential)
	if err != nil {
		return pluginsdk.Account{}, err
	}
	return pluginsdk.Account{ExternalAccountID: accountID(credential), Alias: "Echo " + accountID(credential)[5:13],
		Quota: a.quota()}, nil
}

func (e *echoAgent) ListSessions(_ context.Context, credential string) ([]pluginsdk.Session, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, err := e.account(credential)
	if err != nil {
		return nil, err
	}
	sessions := make([]pluginsdk.Session, 0, len(a.order))
	for _, id := range a.order {
		sessions = append(sessions, a.sessions[id].info)
	}
	return sessions, nil
}

func (e *echoAgent) ListMessages(_ context.Context, p pluginsdk.ListMessagesParams) ([]pluginsdk.Message, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, err := e.account(p.Credential)
	if err != nil {
		return nil, err
	}
	s, err := a.session(p.Session)
	if err != nil {
		return nil, err
	}
	messages := s.messages
	if p.Limit > 0 && len(messages) > p.Limit {
		messages = messages[len(messages)-p.Limit:]
	}
	return append([]pluginsdk.Message(nil), messages...), nil
}

func (e *echoAgent) Send(_ context.Context, p pluginsdk.SendParams) (pluginsdk.SendResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, err := e.account(p.Credential)
	if err != nil {
		return pluginsdk.SendResult{}, err
	}
	s, err := a.session(p.Session)
	if err != nil {
		return pluginsdk.SendResult{}, err
	}
	return a.send(s, p.ClientID, p.Text, p.Model)
}

// send is one message to s. Everything that can refuse is checked before anything is stored: a refusal promises the
// host nothing was sent.
func (a *account) send(s *session, clientID, text, model string) (pluginsdk.SendResult, error) {
	if model != "" && !knownModel(model) {
		return pluginsdk.SendResult{}, &pluginsdk.Error{Code: pluginsdk.ReasonModelUnavailable, HTTPStatus: 400}
	}
	if !s.info.CanSend {
		return pluginsdk.SendResult{}, &pluginsdk.Error{Code: pluginsdk.ReasonReadOnly, HTTPStatus: 403}
	}
	if id, ok := s.clientIDs[clientID]; ok && clientID != "" {
		// The same client id is the same message: it is stored once, and sending it again only says it arrived.
		return pluginsdk.SendResult{Status: pluginsdk.StatusSent, ExternalID: id, Model: model}, nil
	}
	if strings.Contains(text, "#fail") {
		return pluginsdk.SendResult{}, &pluginsdk.Error{Code: "ECHO_REFUSED", HTTPStatus: 400}
	}
	user := s.append(pluginsdk.RoleUser, text)
	if clientID != "" {
		s.clientIDs[clientID] = user.ExternalID
	}
	a.sends++
	if strings.Contains(text, "#unconfirmed") {
		// The message is stored but the answer is "do not know": the host then asks confirm_send.
		return pluginsdk.SendResult{Status: pluginsdk.StatusUnconfirmed, Error: "ECHO_UNCONFIRMED"}, nil
	}
	reply := s.append(pluginsdk.RoleAssistant, "echo: "+text)
	return pluginsdk.SendResult{
		Status:     pluginsdk.StatusSent,
		ExternalID: user.ExternalID,
		Messages:   []pluginsdk.Message{user, reply},
		Quota:      a.quota(),
		Model:      model,
	}, nil
}

func knownModel(id string) bool {
	for _, m := range models {
		if m.ID == id {
			return true
		}
	}
	return false
}

func (a *account) quota() []pluginsdk.Quota {
	remaining := max(quotaLimit-a.sends, 0)
	return []pluginsdk.Quota{{Kind: "requests", Limit: quotaLimit, Remaining: float64(remaining), Window: "day",
		Exhausted: remaining == 0}}
}

// ReadQuota is the quota capability.
func (e *echoAgent) ReadQuota(_ context.Context, credential string) ([]pluginsdk.Quota, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, err := e.account(credential)
	if err != nil {
		return nil, err
	}
	return a.quota(), nil
}

// ConfirmSend is the confirm_send capability: a send arrived when its client id is stored. Never "failed": the echo
// service cannot tell a send that never came from one still on its way.
func (e *echoAgent) ConfirmSend(_ context.Context, p pluginsdk.ConfirmSendParams) (pluginsdk.Confirmation, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, err := e.account(p.Credential)
	if err != nil {
		return pluginsdk.Confirmation{}, err
	}
	s, err := a.session(p.Session)
	if err != nil {
		return pluginsdk.Confirmation{}, err
	}
	if _, ok := s.clientIDs[p.ClientID]; ok {
		return pluginsdk.Confirmation{Status: pluginsdk.ConfirmSent}, nil
	}
	return pluginsdk.Confirmation{Status: pluginsdk.ConfirmUnknown}, nil
}

// LiveState is the live_state capability. The echo answers within the send, so a session is never running.
func (e *echoAgent) LiveState(_ context.Context, p pluginsdk.SessionParams) (pluginsdk.LiveState, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, err := e.account(p.Credential)
	if err != nil {
		return pluginsdk.LiveState{}, err
	}
	if _, err := a.session(p.Session); err != nil {
		return pluginsdk.LiveState{}, err
	}
	return pluginsdk.LiveState{}, nil
}

// StartSession is the start capability: a new session, then its first message.
func (e *echoAgent) StartSession(_ context.Context, p pluginsdk.StartParams) (pluginsdk.Session, pluginsdk.SendResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	a, err := e.account(p.Credential)
	if err != nil {
		return pluginsdk.Session{}, pluginsdk.SendResult{}, err
	}
	title := p.Title
	if title == "" {
		title = "Echo"
	}
	s := &session{info: pluginsdk.Session{ExternalID: fmt.Sprintf("s%d", a.nextSession+1), Title: title,
		Kind: pluginsdk.KindMain, CanSend: true}}
	a.add(s)
	r, err := a.send(s, "", p.Text, p.Model)
	if err != nil {
		// Refused: the session is taken back too, so nothing at all was made.
		delete(a.sessions, s.info.ExternalID)
		a.order = a.order[:len(a.order)-1]
		return pluginsdk.Session{}, pluginsdk.SendResult{}, err
	}
	a.nextSession++
	return s.info, r, nil
}

// ListModels is the models capability.
func (e *echoAgent) ListModels(_ context.Context, credential string) (pluginsdk.ModelCatalog, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, err := e.account(credential); err != nil {
		return pluginsdk.ModelCatalog{}, err
	}
	catalog := pluginsdk.ModelCatalog{Current: defaultModel}
	for _, m := range models {
		m.Current = m.ID == defaultModel
		catalog.Models = append(catalog.Models, m)
	}
	return catalog, nil
}

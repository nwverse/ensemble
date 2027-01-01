package core

import (
	"context"
	"encoding/json"
	"slices"
)

// StartReceipt is what became of one request to open a new session (club_agent_start). A send has its outbox row; a
// start has none, so this is how a repeat of the request is told from a new one after a restart.
type StartReceipt struct {
	ID   string `json:"id"`   // the request's client id
	Call string `json:"call"` // a hash of the tool and its arguments
	At   int64  `json:"at"`
	// Text is the answer given, Error and Code the failure; all empty while the outcome is not known.
	Text  string `json:"text,omitempty"`
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

const (
	settingStartReceipts = "club.start_receipts.v1"
	startReceiptsMost    = 64
)

// StartReceipt is the receipt of the request with this client id.
func (s *Space) StartReceipt(ctx context.Context, id string) (StartReceipt, bool, error) {
	s.startReceiptsMu.Lock()
	defer s.startReceiptsMu.Unlock()
	list, err := s.startReceiptsLocked(ctx)
	if err != nil {
		return StartReceipt{}, false, err
	}
	i := slices.IndexFunc(list, func(r StartReceipt) bool { return r.ID == id })
	if i < 0 {
		return StartReceipt{}, false, nil
	}
	return list[i], true, nil
}

// PutStartReceipt writes r, replacing the one with its id. The latest startReceiptsMost are kept.
func (s *Space) PutStartReceipt(ctx context.Context, r StartReceipt) error {
	s.startReceiptsMu.Lock()
	defer s.startReceiptsMu.Unlock()
	list, err := s.startReceiptsLocked(ctx)
	if err != nil {
		return err
	}
	list = append(slices.DeleteFunc(list, func(o StartReceipt) bool { return o.ID == r.ID }), r)
	if n := len(list) - startReceiptsMost; n > 0 {
		list = list[n:]
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.store.PutSetting(ctx, settingStartReceipts, string(b))
}

func (s *Space) startReceiptsLocked(ctx context.Context) ([]StartReceipt, error) {
	raw, ok, err := s.store.Setting(ctx, settingStartReceipts)
	if err != nil || !ok {
		return nil, err
	}
	var list []StartReceipt
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, err
	}
	return list, nil
}

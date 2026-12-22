package companion

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

func TestGroupPageRequiresOwnerAndCorrectChannel(t *testing.T) {
	ctx := context.Background()
	denied := errors.New("not authorized")
	for _, authorize := range []func(context.Context, string, json.RawMessage) error{
		nil, func(context.Context, string, json.RawMessage) error { return denied },
	} {
		p := Page(nil, authorize)
		for _, method := range []string{"agentsrc.messages", "agentsrc.sessions", "agentsrc.send", "club.groups.list", "club.groups.create", "club.accounts.update", "club.cursor.receipt", "club.cursor.prepare", "club.cursor.names", "club.cursor.add", "club.cursor.check", "club.cursor.start"} {
			var q ext.QueryRequest
			q.Query = method
			if _, err := p.Query(ctx, &q); err == nil {
				t.Fatalf("query accepted %s", method)
			}
			var a ext.UIRequest
			a.Action = method
			if _, err := p.BundleAction(ctx, &a); err == nil {
				t.Fatalf("action accepted %s", method)
			}
		}
	}
}

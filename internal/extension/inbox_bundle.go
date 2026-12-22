package extension

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/web/companion"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const inboxID = "ensemble-inbox"

// Persona checks the owner's privileged bundle lease and confirms each write.
// Bind the request to this initialized PAC and retain the lease cancellation
// through dispatch, including the last authorization check before a group send.
func inboxPage(club *core.Club, current *atomic.Pointer[ext.Hub]) ext.Page {
	type hubKey struct{}
	page := companion.Page(club, func(ctx context.Context, _ string, _ json.RawMessage) error {
		h, _ := ctx.Value(hubKey{}).(*ext.Hub)
		if h == nil || h != current.Load() {
			return protocol.Unsupported("inbox requires an active owner page")
		}
		return ctx.Err()
	})
	bind := func(ctx context.Context, h *ext.Hub, id, placement string) context.Context {
		if id != inboxID || placement != "nav_page" {
			h = nil
		}
		return context.WithValue(ctx, hubKey{}, h)
	}
	return ext.Page{
		Query: func(ctx context.Context, r *ext.QueryRequest) (*wire.UIQueryResult, error) {
			return page.Query(bind(ctx, r.Hub, r.Contribution, r.Placement), r)
		},
		BundleAction: func(ctx context.Context, r *ext.UIRequest) (*wire.UIBundleActionResult, error) {
			return page.BundleAction(bind(ctx, r.Hub, r.Contribution, r.Placement), r)
		},
	}
}

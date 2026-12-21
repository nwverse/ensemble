// Package companion binds the shared inbox to an already owner-scoped PAC.
// The host mounts a dedicated bundle page and supplies its live permission check.
// Never attach BundleAction to an existing declarative contribution.
package companion

import (
	"context"
	"encoding/json"

	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/extension"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/ensemble/internal/web/cursorflow"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Page requires a separate club per owner. authorize must reject collection reads
// unless the caller can see the full collection in that owner's default space.
func Page(club *core.Club, authorize func(context.Context, string, json.RawMessage) error) ext.Page {
	cursor := cursorflow.New(club, core.DefaultSpace, authorize)
	groups := extension.GroupBundle(club, authorize)
	single := func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if authorize == nil {
			return nil, protocol.Unsupported("owner authorization required")
		}
		if err := authorize(ctx, method, params); err != nil {
			return nil, err
		}
		result, err := club.Call(ctx, core.DefaultSpace, method, params)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	}
	return ext.Page{
		Query: func(ctx context.Context, r *ext.QueryRequest) (*wire.UIQueryResult, error) {
			switch r.Query {
			case cursorflow.Receipt, cursorflow.Names, cursorflow.Prepare, cursorflow.Check:
				v, err := cursor.Call(ctx, r.Query, r.Params)
				if err != nil {
					return nil, err
				}
				data, err := json.Marshal(v)
				return &wire.UIQueryResult{Data: data}, err
			case "agentsrc.status", "agentsrc.sessions", "agentsrc.messages", "agentsrc.search":
				data, err := single(ctx, r.Query, r.Params)
				if err != nil {
					return nil, err
				}
				return &wire.UIQueryResult{Data: data}, nil
			default:
				return groups.Query(ctx, r)
			}
		},
		BundleAction: func(ctx context.Context, r *ext.UIRequest) (*wire.UIBundleActionResult, error) {
			if r.Action == cursorflow.Add || r.Action == cursorflow.Start {
				v, err := cursor.Call(ctx, r.Action, r.Params)
				if err != nil {
					return nil, err
				}
				data, err := json.Marshal(v)
				return &wire.UIBundleActionResult{Data: data}, err
			}
			if r.Action != "agentsrc.send" {
				return groups.BundleAction(ctx, r)
			}
			data, err := single(ctx, r.Action, r.Params)
			if err != nil {
				return nil, err
			}
			return &wire.UIBundleActionResult{Data: data}, nil
		},
	}
}

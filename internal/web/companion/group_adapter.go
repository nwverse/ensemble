package companion

import (
	"context"
	"encoding/json"
	"github.com/nwverse/ensemble/internal/core"
	"github.com/nwverse/ensemble/internal/protocol"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// GroupBundle binds the shared Web bundle to this PAC instance only. The host
// must check live owner authorization on each user action and read. Do not set
// BundleAction on a legacy declarative page (it replaces its Action handler).
func GroupBundle(club *core.Club, authorize func(context.Context, string, json.RawMessage) error) ext.Page {
	invoke := func(ctx context.Context, method string, p json.RawMessage, query bool) (json.RawMessage, error) {
		read, ok := core.GroupMethod(method)
		if !ok || read != query || authorize == nil {
			return nil, protocol.Unsupported("unauthorized group operation")
		}
		if err := authorize(ctx, method, p); err != nil {
			return nil, err
		}
		ctx = core.WithGroupAuthorization(ctx, func(ctx context.Context) error { return authorize(ctx, method, p) })
		result, err := club.Call(ctx, core.DefaultSpace, method, p)
		if err != nil {
			return nil, err
		}
		return json.Marshal(result)
	}
	return ext.Page{
		Query: func(ctx context.Context, r *ext.QueryRequest) (*wire.UIQueryResult, error) {
			data, err := invoke(ctx, r.Query, r.Params, true)
			if err != nil {
				return nil, err
			}
			return &wire.UIQueryResult{Data: data}, nil
		},
		BundleAction: func(ctx context.Context, r *ext.UIRequest) (*wire.UIBundleActionResult, error) {
			data, err := invoke(ctx, r.Action, r.Params, false)
			if err != nil {
				return nil, err
			}
			return &wire.UIBundleActionResult{Data: data}, nil
		},
	}
}

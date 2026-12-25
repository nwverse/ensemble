// ensemble-companion-bridge exposes the fixed Ensemble companion contract.
// Persona controls account permissions and decides each individual send.
package main

import (
	"context"
	_ "embed"
	"encoding/json"

	"github.com/nwverse/ensemble/internal/companion"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed persona-extension.json
var manifest json.RawMessage

func main() {
	ext.Main(ext.Program{
		ID: companion.BridgeID, Version: "0.1.2", Manifest: manifest,
		UI: map[string]ext.Page{"status": {Render: func(context.Context, *ext.UIRequest) (*wire.View, error) {
			return &wire.View{Title: "Ensemble Companion", Sections: []wire.Section{{Title: "伴生桥接已启动", Footer: "仅支持已授权账号，发送须逐条确认。关闭此扩展即可断开。"}}}, nil
		}}},
		Init: func(ctx context.Context, init *ext.Init, _ *ext.Hub) (map[string]any, error) {
			c, err := companion.NewPersonaClient(init.Hub.URL, init.Hub.Token, init.Hub.Scopes)
			if err != nil {
				return nil, err
			}
			if _, err = companion.StartBridge(ctx, init.Info().DataDir, c); err != nil {
				return nil, err
			}
			return map[string]any{}, nil
		},
	})
}

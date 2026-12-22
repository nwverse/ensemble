package provider

import "context"

// BrowserCheckpoint identifies one provider operation; it is not an acknowledgement by itself.
type BrowserCheckpoint struct{ marker byte }
type browserCheckpointKey struct{}

func WithBrowserCheckpoint(ctx context.Context) context.Context {
	return context.WithValue(ctx, browserCheckpointKey{}, &BrowserCheckpoint{})
}
func BrowserCheckpointFrom(ctx context.Context) *BrowserCheckpoint {
	v, _ := ctx.Value(browserCheckpointKey{}).(*BrowserCheckpoint)
	return v
}

//go:build !linux

package plugin

// landlockAvailable: only Linux has Landlock, so elsewhere a plugin's program runs unconfined (Options.RequireSandbox
// refuses to start it).
func landlockAvailable() bool { return false }

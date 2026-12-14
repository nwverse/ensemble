//go:build !darwin

package geminiapp

// platformSupported: Gemini.app exists only on macOS; elsewhere every call answers UNAVAILABLE without running
// anything.
const platformSupported = false

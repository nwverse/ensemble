//go:build windows

package geminiapp

import "os"

// Gemini.app is macOS only: on Windows the package compiles, and nothing here is ever reached (platformSupported).

func checkHelperOwner(string, os.FileInfo) error { return nil }

func tryLockFile(*os.File) (bool, error) { return true, nil }

func unlockFile(*os.File) error { return nil }

func processAlive(pid int) bool { return pid == os.Getpid() }

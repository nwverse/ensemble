package main

import (
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

// defaultSoftMemLimit (128 MiB) and defaultGOGC (75) keep the Go daemon's heap and OS page retention compact on small
// 4–16 GB Linux VPS / ARM hosts when the operator has not explicitly set GOMEMLIMIT or GOGC.
const (
	defaultSoftMemLimit = 128 << 20
	defaultGOGC         = 75
	envClubMemLimit     = "PERSONAL_AGENT_CLUB_MEMLIMIT"
)

func applyMemoryDefaults() {
	if strings.TrimSpace(os.Getenv("GOGC")) == "" {
		debug.SetGCPercent(defaultGOGC)
	}
	if strings.TrimSpace(os.Getenv("GOMEMLIMIT")) != "" {
		return
	}
	if raw := strings.TrimSpace(os.Getenv(envClubMemLimit)); raw != "" {
		if raw == "0" || strings.EqualFold(raw, "off") {
			return
		}
		if b, ok := parseByteSize(raw); ok && b > 0 {
			debug.SetMemoryLimit(b)
			return
		}
	}
	debug.SetMemoryLimit(defaultSoftMemLimit)
}

func parseByteSize(raw string) (int64, bool) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "GIB"):
		mult, s = 1<<30, strings.TrimSuffix(s, "GIB")
	case strings.HasSuffix(s, "GB"), strings.HasSuffix(s, "G"):
		mult, s = 1<<30, strings.TrimRight(s, "GB")
	case strings.HasSuffix(s, "MIB"):
		mult, s = 1<<20, strings.TrimSuffix(s, "MIB")
	case strings.HasSuffix(s, "MB"), strings.HasSuffix(s, "M"):
		mult, s = 1<<20, strings.TrimRight(s, "MB")
	case strings.HasSuffix(s, "KIB"):
		mult, s = 1<<10, strings.TrimSuffix(s, "KIB")
	case strings.HasSuffix(s, "KB"), strings.HasSuffix(s, "K"):
		mult, s = 1<<10, strings.TrimRight(s, "KB")
	case strings.HasSuffix(s, "B"):
		s = strings.TrimSuffix(s, "B")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n * mult, true
}

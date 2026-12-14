package geminiapp

import (
	"errors"
	"os"
	"path/filepath"
)

// accountConfigMax bounds the account_config file read: it holds a handful of small fields.
const accountConfigMax = 64 << 10

// AccountConfigPath is where Gemini.app keeps which of its signed-in Google accounts is active:
// ~/Library/Application Support/com.google.GeminiMacOS/account_config ("" when there is no home directory).
func AccountConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "Library", "Application Support", "com.google.GeminiMacOS", "account_config")
}

// errAccountConfig says account_config could not be read as Gemini.app writes it.
var errAccountConfig = errors.New("geminiapp: unreadable account_config")

// ReadActiveAlias is the active account's alias ("user2") in the account_config file at path, "" when the file
// names none. Gemini.app keeps it as a protobuf message (argo.auth.AccountManagerConfig) whose field 4 is the alias
// (as GeminiDock's ax_helper reads it); the alias also names the account's own settings in Gemini.app's
// preferences (<alias>_connected_folders_bookmarks).
func ReadActiveAlias(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, accountConfigMax+1)
	n, _ := f.Read(buf)
	if n > accountConfigMax {
		return "", errAccountConfig
	}
	return parseActiveAlias(buf[:n])
}

// parseActiveAlias walks the protobuf fields of b and answers field 4's string. It fails closed: a wire type it does
// not know, a length past the end, or an alias that is not printable ASCII without spaces (0x21–0x7E) is an error,
// never a guess.
func parseActiveAlias(b []byte) (string, error) {
	for i := 0; i < len(b); {
		tag, n := uvarint(b[i:])
		if n <= 0 {
			return "", errAccountConfig
		}
		i += n
		field, wire := tag>>3, tag&7
		switch wire {
		case 0:
			_, n := uvarint(b[i:])
			if n <= 0 {
				return "", errAccountConfig
			}
			i += n
		case 1:
			if i+8 > len(b) {
				return "", errAccountConfig
			}
			i += 8
		case 5:
			if i+4 > len(b) {
				return "", errAccountConfig
			}
			i += 4
		case 2:
			l, n := uvarint(b[i:])
			if n <= 0 || l > uint64(len(b)-i-n) {
				return "", errAccountConfig
			}
			i += n
			v := b[i : i+int(l)]
			i += int(l)
			if field != 4 {
				continue
			}
			if len(v) == 0 || len(v) > 64 {
				return "", errAccountConfig
			}
			for _, c := range v {
				if c < 0x21 || c > 0x7e {
					return "", errAccountConfig
				}
			}
			return string(v), nil
		default:
			return "", errAccountConfig
		}
	}
	return "", nil
}

// uvarint is binary.Uvarint without its 10-byte overflow quirk mattering here: n <= 0 is an error.
func uvarint(b []byte) (uint64, int) {
	var x uint64
	var s uint
	for i, c := range b {
		if i == 10 {
			return 0, -1
		}
		if c < 0x80 {
			return x | uint64(c)<<s, i + 1
		}
		x |= uint64(c&0x7f) << s
		s += 7
	}
	return 0, 0
}

package mcpgw

import "encoding/base64"

func decodeB64(s string) ([]byte, error) {
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

func encodeB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

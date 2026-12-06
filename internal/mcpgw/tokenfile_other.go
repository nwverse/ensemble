//go:build !unix

package mcpgw

import "errors"

// LoadGitHubTokenFile fails closed where file ownership and permission bits cannot be checked: public allowlisted
// repositories still work without a token.
func LoadGitHubTokenFile(path, dataDir string) (string, error) {
	return "", errors.New("-github-ro-token-file is only supported on Linux and macOS (its owner and mode must be checked)")
}

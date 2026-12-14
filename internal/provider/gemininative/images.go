package gemininative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Generated pictures: the answer names them by an lh3.googleusercontent.com/gg-dl/ address that only the account's
// own OAuth token can fetch, so the adapter fetches each one (at its original size, =s0) and keeps it in its media
// directory; the message carries the local file as an attachment, as gemini_app's pictures do.

const (
	// ImageHost is where generated pictures are served from.
	ImageHost          = "lh3.googleusercontent.com"
	maxGeneratedImages = 4
	maxImageBytes      = 20 << 20
	imageTimeout       = 30 * time.Second
)

var (
	generatedPath = regexp.MustCompile(`^/gg-dl/[A-Za-z0-9_-]{16,1000}(=[A-Za-z0-9_-]{1,32})?$`)
	// placeholders are the links Gemini writes into the text where a generated picture goes.
	placeholders = regexp.MustCompile(`(?i)https?://googleusercontent\.com/(generated_image_content|image_generation_content)/\S+`)
	errUnsafeURL = errors.New("gemininative: generated image address refused")
)

// safeImageURL is u at its original size when it is a generated picture's https address on imageHost, else an
// error: nothing else is ever fetched with the account's token.
func safeImageURL(raw, imageHost string) (string, error) {
	if len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n") {
		return "", errUnsafeURL
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != imageHost || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!generatedPath.MatchString(u.Path) {
		return "", errUnsafeURL
	}
	p := u.Path
	if !strings.Contains(p, "=") {
		p += "=s0"
	}
	return "https://" + imageHost + p, nil
}

// sniff is a picture's type by its first bytes, "" when it is not one.
func sniff(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		return "png"
	case bytes.HasPrefix(b, []byte{0xff, 0xd8, 0xff}):
		return "jpg"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "webp"
	case bytes.HasPrefix(b, []byte("GIF87a")) || bytes.HasPrefix(b, []byte("GIF89a")):
		return "gif"
	}
	return ""
}

// saveImage fetches one generated picture with token and writes it into the media directory (0600, named by its
// content's hash): the path, or an error. Redirects are refused by the client, so the token never follows one.
func (a *Adapter) saveImage(ctx context.Context, token, raw string) (string, error) {
	if a.mediaDir == "" {
		return "", errors.New("gemininative: no media directory")
	}
	target, err := safeImageURL(raw, a.imageHost)
	if err != nil {
		return "", err
	}
	if a.imageOrigin != "" { // tests: the same path on a local server
		target = a.imageOrigin + strings.TrimPrefix(target, "https://"+a.imageHost)
	}
	ctx, cancel := context.WithTimeout(ctx, imageTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("user-agent", userAgent)
	req.Header.Set("accept", "image/png, image/jpeg, image/webp, image/gif")
	resp, err := a.client.Do(req)
	if err != nil {
		return "", errors.New("gemininative: image download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("gemininative: image download refused")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxImageBytes {
		return "", errors.New("gemininative: image download incomplete or too large")
	}
	ext := sniff(data)
	if ext == "" {
		return "", errors.New("gemininative: downloaded file is not a picture")
	}
	if err := os.MkdirAll(a.mediaDir, 0o700); err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	path := filepath.Join(a.mediaDir, hex.EncodeToString(sum[:12])+"."+ext)
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	tmp, err := os.CreateTemp(a.mediaDir, ".img-*")
	if err != nil {
		return "", err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp.Name())
		return "", errors.Join(werr, cerr)
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		_ = os.Remove(tmp.Name())
		return "", err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return "", err
	}
	return path, nil
}

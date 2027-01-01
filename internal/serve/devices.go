package serve

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Remembered devices: with -tokens, the Web Hub can keep a browser signed in for DeviceTTL. The browser gets a random
// secret in an HttpOnly, SameSite=Strict cookie, never the token, so no script on the page can read either. The server
// keeps the secret's hash, a mark of the token that signed in, and the end date. Every request looks the mark up among
// the tokens serve runs with now: a token taken out of the tokens file ends its devices, and one moved to another level
// moves them too. Signing out deletes the entry, so a copied cookie is worthless as well.
const (
	// DeviceTTL is how long a browser stays signed in, counted from the sign-in and not extended by use.
	DeviceTTL = 30 * 24 * time.Hour
	// deviceCookiePrefix starts the cookie's name; the rest is derived from the Host, as cookies are not scoped by port.
	deviceCookiePrefix = "ensemble_device_"
	maxDevices         = 200
)

type device struct {
	Mark    string    `json:"token_mark"`
	Expires time.Time `json:"expires"`
}

// devices are the remembered devices by the hash of their secret, kept in the file at path ("" keeps them in memory).
type devices struct {
	path string
	now  func() time.Time

	mu   sync.Mutex
	byID map[string]device
}

// openDevices reads the file at path and drops what is over. An unreadable file means that nobody is remembered.
func openDevices(path string, tokens *Tokens) *devices {
	d := &devices{path: path, now: time.Now, byID: map[string]device{}}
	if path == "" {
		return d
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &d.byID) != nil || d.byID == nil {
		d.byID = map[string]device{}
		return d
	}
	n := len(d.byID)
	for id, dev := range d.byID {
		if !d.now().Before(dev.Expires) || tokens.markLevel(dev.Mark) == LevelNone {
			delete(d.byID, id)
		}
	}
	if len(d.byID) != n {
		_ = d.save()
	}
	return d
}

func deviceID(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// save writes the file through a temporary one. d.mu is held, or d is not shared yet.
func (d *devices) save() error {
	if d.path == "" {
		return nil
	}
	b, err := json.Marshal(d.byID)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(d.path), ".web-devices-*") // mode 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), d.path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// add remembers a device signed in with the token of mark and returns its secret.
func (d *devices) add(mark string) (string, time.Time, error) {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never fails.
	secret := base64.RawURLEncoding.EncodeToString(b)
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	oldest := ""
	for id, dev := range d.byID {
		if !now.Before(dev.Expires) {
			delete(d.byID, id)
		} else if oldest == "" || dev.Expires.Before(d.byID[oldest].Expires) {
			oldest = id
		}
	}
	if len(d.byID) >= maxDevices {
		delete(d.byID, oldest)
	}
	until := now.Add(DeviceTTL)
	d.byID[deviceID(secret)] = device{Mark: mark, Expires: until}
	if err := d.save(); err != nil {
		delete(d.byID, deviceID(secret))
		return "", time.Time{}, err
	}
	return secret, until, nil
}

// mark is the mark of the token that secret's device signed in with; "" when it is not remembered (any more).
func (d *devices) mark(secret string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	dev, ok := d.byID[deviceID(secret)]
	if !ok || !d.now().Before(dev.Expires) {
		return ""
	}
	return dev.Mark
}

// remove forgets secret's device.
func (d *devices) remove(secret string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	id := deviceID(secret)
	if _, ok := d.byID[id]; !ok {
		return nil
	}
	delete(d.byID, id)
	return d.save()
}

func deviceCookie(r *http.Request) string {
	h := sha256.Sum256([]byte(strings.ToLower(r.Host)))
	return deviceCookiePrefix + hex.EncodeToString(h[:4])
}

func setDeviceCookie(w http.ResponseWriter, r *http.Request, secret string, maxAge int) {
	// A proxy may pass plain HTTP and a loopback Host on, so the page's own origin counts too.
	origin, _ := url.Parse(r.Header.Get("Origin"))
	http.SetCookie(w, &http.Cookie{
		Name:     deviceCookie(r),
		Value:    secret,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   r.TLS != nil || !isLoopbackHost(r.Host) || origin != nil && origin.Scheme == "https",
		SameSite: http.SameSiteStrictMode,
	})
}

// fromHub reports whether a request that carries a cookie comes from the Web Hub's own page: no other site can add
// webCSRFHeader, and SameSite alone lets in other ports of the same host.
func fromHub(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return r.Header.Get(webCSRFHeader) == "1" && (site == "" || site == "same-origin")
}

// deviceLevel is the level of the remembered device whose cookie r carries.
func (s *Server) deviceLevel(r *http.Request) Level {
	if s.devices == nil || !fromHub(r) {
		return LevelNone
	}
	c, err := r.Cookie(deviceCookie(r))
	if err != nil {
		return LevelNone
	}
	return s.tokens.markLevel(s.devices.mark(c.Value))
}

// dropDeadDevice clears r's device cookie once it opens nothing any more.
func (s *Server) dropDeadDevice(w http.ResponseWriter, r *http.Request) {
	if s.devices == nil || !fromHub(r) || s.deviceLevel(r) != LevelNone {
		return
	}
	if c, err := r.Cookie(deviceCookie(r)); err == nil {
		_ = s.devices.remove(c.Value)
		setDeviceCookie(w, r, "", -1)
	}
}

// rememberDevice answers POST /v1/web/device: it signs this browser in for DeviceTTL. It takes the token itself, so a
// remembered device cannot extend its own time.
func (s *Server) rememberDevice(w http.ResponseWriter, r *http.Request) {
	tok, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	tok = strings.TrimSpace(tok)
	if !fromHub(r) || s.tokens.Level(tok) == LevelNone {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"code": "unauthorized"})
		return
	}
	if c, err := r.Cookie(deviceCookie(r)); err == nil {
		_ = s.devices.remove(c.Value)
	}
	secret, until, err := s.devices.add(tokenMark(sha256.Sum256([]byte(tok))))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "not_saved"})
		return
	}
	setDeviceCookie(w, r, secret, int(DeviceTTL/time.Second))
	writeJSON(w, http.StatusOK, map[string]time.Time{"expires": until})
}

// forgetDevice answers DELETE /v1/web/device: it signs this browser out, on the server and in the browser.
func (s *Server) forgetDevice(w http.ResponseWriter, r *http.Request) {
	if !fromHub(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden"})
		return
	}
	if c, err := r.Cookie(deviceCookie(r)); err == nil {
		setDeviceCookie(w, r, "", -1)
		if s.devices.remove(c.Value) != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"code": "not_saved"})
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

package serve

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/nwverse/ensemble/internal/companion"
)

func (s *Server) companionRPC(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	fail := func(status int, code string) { writeJSON(w, status, map[string]string{"code": code}) }
	if s.tokens == nil || s.level(r) < LevelRead {
		fail(http.StatusUnauthorized, "workspace_token_required")
		return
	}
	if r.URL.RawQuery != "" {
		fail(http.StatusBadRequest, "invalid_request")
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		fail(http.StatusForbidden, "same_origin_required")
		return
	}
	ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || ct != "application/json" {
		fail(http.StatusUnsupportedMediaType, "application_json_required")
		return
	}
	var in companion.Request
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.Decode(new(any)) != io.EOF || !in.Valid() {
		fail(http.StatusBadRequest, "invalid_request")
		return
	}
	if (in.Op == "submit" || in.Op == "dispatch") && s.level(r) < LevelWrite {
		fail(http.StatusForbidden, "workspace_write_required")
		return
	}
	if s.companion == nil || s.demo {
		fail(http.StatusServiceUnavailable, "persona_companion_not_configured")
		return
	}
	out, err := s.companion.Call(r.Context(), in)
	switch {
	case errors.Is(err, companion.ErrInvalid):
		fail(http.StatusBadRequest, "invalid_request")
	case errors.Is(err, companion.ErrDenied):
		fail(http.StatusForbidden, "persona_scope_denied")
	case errors.Is(err, companion.ErrNotFound):
		fail(http.StatusNotFound, "persona_target_not_found")
	case errors.Is(err, companion.ErrConflict):
		fail(http.StatusConflict, "companion_request_conflict")
	case err != nil || !out.ValidFor(in):
		fail(http.StatusServiceUnavailable, "persona_companion_unavailable")
	default:
		if s.level(r) < LevelWrite {
			for i := range out.Accounts {
				out.Accounts[i].CanStart = false
			}
			for i := range out.Sessions {
				out.Sessions[i].CanSend = false
			}
		}
		writeJSON(w, http.StatusOK, out)
	}
}

package serve

import (
	"github.com/nwverse/ensemble/internal/conformance"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCursorWebOwnerBoundary(t *testing.T) {
	club, _ := conformance.NewClub(t)
	admin, reader := strings.Repeat("a", 40), strings.Repeat("r", 40)
	tokens, err := NewTokens(TokensFile{Admin: []string{admin}, Read: []string{reader}})
	if err != nil {
		t.Fatal(err)
	}
	handler := NewWithOptions(club, Options{Web: true, Space: "default", Tokens: tokens}).Handler()
	for _, tc := range []struct {
		token, space, marker, ip string
		want                     int
	}{
		{reader, "default", "1", "127.0.0.1", 403},
		{admin, "other", "1", "127.0.0.1", 403},
		{admin, "default", "", "127.0.0.1", 403},
		{admin, "default", "1", "192.0.2.2", 403},
		{admin, "default", "1", "127.0.0.1", 200},
	} {
		req := httptest.NewRequest("POST", "http://127.0.0.1/v1/spaces/"+tc.space+"/rpc", strings.NewReader(`{"method":"club.cursor.prepare","params":{}}`))
		req.RemoteAddr = tc.ip + ":1234"
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(webCSRFHeader, tc.marker)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("got %d want %d", w.Code, tc.want)
		}
	}
}

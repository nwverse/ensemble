// Package web embeds the zero-dependency Standalone Conversational Hub Web UI served by `personal-agent-club serve -web`
// and `personal-agent-club serve -demo`.
package web

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"

	"github.com/nwverse/ensemble/internal/names"
)

//go:embed assets/*
var rawAssets embed.FS

// Meta describes the standalone instance state handed to the browser shell at startup.
type Meta struct {
	Version      string `json:"version,omitempty"`
	Space        string `json:"space,omitempty"`
	Demo         bool   `json:"demo"`
	AuthRequired bool   `json:"authRequired"`
	// LocalKeyRequired says the tokenless Web Hub needs the local key from serve's startup log URL (#128);
	// LocalKeyOK says this request carried it. Without it, Version and Space are left out.
	LocalKeyRequired bool `json:"localKeyRequired,omitempty"`
	LocalKeyOK       bool `json:"localKeyOK,omitempty"`
}

const cspHeader = "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'"

// Router is where Register attaches its routes: an *http.ServeMux, or a wrapper of one that guards every handler.
type Router interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Register attaches the standalone Web UI routes (`/`, `/assets/*`, `/v1/web/meta`, `/v1/tiles/*`) onto mux.
func Register(mux Router, meta func(*http.Request) Meta) {
	sub, err := fs.Sub(rawAssets, "assets")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(sub))

	mux.HandleFunc("GET /v1/web/meta", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(meta(r))
	})

	mux.HandleFunc("GET /v1/tiles/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSpace(r.PathValue("name"))
		name = strings.TrimSuffix(name, ".png")
		data, ok := names.Tile("tile/" + name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(data)
	})

	mux.HandleFunc("GET /assets/{file...}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", cspHeader)
		w.Header().Set("Cache-Control", "no-cache")
		r2 := new(http.Request)
		*r2 = *r
		u := *r.URL
		u.Path = "/" + r.PathValue("file")
		r2.URL = &u
		fileServer.ServeHTTP(w, r2)
	})

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		index, err := rawAssets.ReadFile("assets/index.html")
		if err != nil {
			http.Error(w, "missing index", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", cspHeader)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(index)
	})
}

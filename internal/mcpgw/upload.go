package mcpgw

import "net/http"

// upload is PUT /upload/{ticket}; artifacts arrive in a later phase.
func (g *Gateway) upload(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }

package guestlogin

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
)

// ServeToken handles authorization-code exchanges for registered workspaces.
// The caller mounts it on the configured token endpoint.
func (i *Issuer) ServeToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeTokenError(w, http.StatusMethodNotAllowed, "invalid_request")
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || r.URL.RawQuery != "" {
		writeTokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		writeTokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	form := r.PostForm
	for _, name := range []string{"grant_type", "client_id", "redirect_uri", "code", "code_verifier"} {
		if len(form[name]) != 1 || form.Get(name) == "" {
			writeTokenError(w, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	if form.Get("grant_type") != "authorization_code" {
		writeTokenError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	token, err := i.Redeem(form.Get("client_id"), form.Get("redirect_uri"), form.Get("code"), form.Get("code_verifier"))
	if errors.Is(err, ErrInvalidGrant) {
		writeTokenError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if err != nil {
		writeTokenError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
		return
	}
	// The OIDC response includes a bearer token. No Drop resource accepts it
	// and there is no userinfo or refresh endpoint for these clients.
	var access [32]byte
	rand.Read(access[:])
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id_token": token, "access_token": base64.RawURLEncoding.EncodeToString(access[:]),
		"token_type": "Bearer", "expires_in": 60, "scope": "openid",
	})
}

func writeTokenError(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

package guestlogin

import (
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
)

const (
	DiscoveryPath = "/.well-known/openid-configuration"
	JWKSPath      = "/oidc/jwks"
	TokenPath     = "/oidc/token"
)

func (i *Issuer) ServeDiscovery(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"issuer":                                i.origin,
		"authorization_endpoint":                i.origin + "/",
		"token_endpoint":                        i.origin + TokenPath,
		"jwks_uri":                              i.origin + JWKSPath,
		"scopes_supported":                      []string{"openid"},
		"response_types_supported":              []string{"code"},
		"response_modes_supported":              []string{"fragment"},
		"grant_types_supported":                 []string{"authorization_code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"code_challenge_methods_supported":      []string{"S256"},
	})
}

func (i *Issuer) ServeJWKS(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	jwks := make([]map[string]string, 0, 1+len(i.additionalKeys))
	public := i.key.PublicKey
	jwks = append(jwks, map[string]string{
		"kty": "RSA", "use": "sig", "alg": "RS256", "kid": i.keyID,
		"n": base64.RawURLEncoding.EncodeToString(public.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(public.E)).Bytes()),
	})
	for _, extra := range i.additionalKeys {
		jwks = append(jwks, map[string]string{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": extra.KeyID,
			"n": base64.RawURLEncoding.EncodeToString(extra.Key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(extra.Key.E)).Bytes()),
		})
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"keys": jwks})
}

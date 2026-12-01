package dropapi

// IdentityAuthorizeInput contains the publicly visible parameters of a
// registered guest's browser authorization request.
type IdentityAuthorizeInput struct {
	ClientID    string `json:"client_id"`
	RedirectURI string `json:"redirect_uri"`
	Challenge   string `json:"code_challenge"`
	Nonce       string `json:"nonce"`
}

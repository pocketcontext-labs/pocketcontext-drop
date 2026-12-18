package guestlogin

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
)

// GuestConfiguration returns the public verification configuration for an eligible workspace owner.
func (i *Issuer) GuestConfiguration(subject, clientID string) (string, error) {
	if i == nil || subject == "" {
		return "", nil
	}
	der, err := x509.MarshalPKIXPublicKey(&i.key.PublicKey)
	if err != nil {
		return "", err
	}
	payload := map[string]any{
		"issuer": i.origin, "authorization_url": i.origin + "/", "token_url": i.origin + TokenPath,
		"subject": subject, "key_id": i.keyID, "public_key": base64.StdEncoding.EncodeToString(der),
	}
	if clientID != "" {
		payload["client_id"] = clientID
	}
	if len(i.additionalKeys) > 0 {
		keys := map[string]string{i.keyID: base64.StdEncoding.EncodeToString(der)}
		for _, extra := range i.additionalKeys {
			extraDER, err := x509.MarshalPKIXPublicKey(extra.Key)
			if err != nil {
				return "", err
			}
			keys[extra.KeyID] = base64.StdEncoding.EncodeToString(extraDER)
		}
		payload["keys"] = keys
	}
	data, err := json.Marshal(payload)
	return string(data), err
}

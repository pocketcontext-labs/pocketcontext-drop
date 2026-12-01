package guestlogin

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
)

// GuestConfiguration returns the public verification configuration for an
// explicitly registered workspace and its owner.
func (i *Issuer) GuestConfiguration(clientID, subject, callback string) (string, error) {
	if i == nil || subject == "" || i.clients[clientID] == "" || i.clients[clientID] != callback {
		return "", nil
	}
	der, err := x509.MarshalPKIXPublicKey(&i.key.PublicKey)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(map[string]string{
		"issuer": i.origin, "authorization_url": i.origin + "/", "token_url": i.origin + TokenPath,
		"subject": subject, "key_id": i.keyID, "public_key": base64.StdEncoding.EncodeToString(der),
	})
	return string(data), err
}

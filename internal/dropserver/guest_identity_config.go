package dropserver

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"os"

	"ganigeorgiev.com/pocketbase/pocketbase/core"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/guestlogin"
)

func configureGuestIdentity(app core.App, domain string) error {
	path := os.Getenv("DROP_GUEST_IDENTITY_FILE")
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return errors.New("cannot open workspace identity configuration")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 32<<10 {
		return errors.New("workspace identity configuration must be a private regular file of at most 32 KiB")
	}
	var config struct {
		KeyID          string `json:"key_id"`
		PrivateKey     string `json:"private_key"`
		AdditionalKeys []struct {
			KeyID     string `json:"key_id"`
			PublicKey string `json:"public_key"`
		} `json:"additional_keys"`
		LegacyClients json.RawMessage `json:"clients"` // Accepted during upgrade.
	}
	decoder := json.NewDecoder(io.LimitReader(file, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return errors.New("invalid workspace identity configuration")
	}
	var extra json.RawMessage
	if decoder.Decode(&extra) != io.EOF {
		return errors.New("invalid trailing data in workspace identity configuration")
	}
	block, rest := pem.Decode([]byte(config.PrivateKey))
	if block == nil || block.Type != "PRIVATE KEY" || len(rest) != 0 {
		return errors.New("workspace identity configuration requires one PKCS#8 private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return errors.New("invalid workspace identity signing key")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return errors.New("workspace identity signing key must be RSA")
	}
	issuer, err := NewGuestIdentityIssuer(app, "https://"+domain, config.KeyID, key)
	if err != nil {
		return err
	}
	if len(config.AdditionalKeys) > 0 {
		var extras []guestlogin.VerificationKey
		for _, item := range config.AdditionalKeys {
			pb, prem := pem.Decode([]byte(item.PublicKey))
			if pb == nil || pb.Type != "PUBLIC KEY" || len(prem) != 0 {
				return errors.New("additional workspace identity keys must be PEM PKIX public keys")
			}
			pub, err := x509.ParsePKIXPublicKey(pb.Bytes)
			if err != nil {
				return errors.New("invalid additional workspace identity public key")
			}
			rsaPub, ok := pub.(*rsa.PublicKey)
			if !ok {
				return errors.New("additional workspace identity keys must be RSA")
			}
			extras = append(extras, guestlogin.VerificationKey{KeyID: item.KeyID, Key: rsaPub})
		}
		if err := issuer.SetAdditionalKeys(extras); err != nil {
			return err
		}
	}
	services := servicesOf(app)
	services.GuestIdentity = issuer
	SetServices(app, services)
	return nil
}

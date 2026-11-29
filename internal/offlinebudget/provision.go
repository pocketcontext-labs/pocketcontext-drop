package offlinebudget

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

// Provision initializes a fresh ledger under a private temporary directory,
// then publishes the fully checkpointed database exclusively. The epoch is
// generated on this disk. A provisioning retry cannot replace an existing DB.
func Provision(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", ErrUnavailable
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, ".grant-init-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	s, err := Open(tmp)
	if err != nil {
		return "", err
	}
	epoch := s.Epoch()
	if err := s.Close(); err != nil {
		return "", err
	}
	file := "offline-grants.db"
	if err := os.Chmod(filepath.Join(tmp, file), 0600); err != nil {
		return "", err
	}
	if err := os.Link(filepath.Join(tmp, file), filepath.Join(dir, file)); err != nil {
		return "", err
	}
	d, err := os.Open(dir)
	if err != nil {
		return "", err
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		return "", err
	}
	return epoch, nil
}

// ProvisionedEpoch returns a previously initialized identity without creating
// or repairing state. It is used only to resume interrupted initial provisioning.
func ProvisionedEpoch(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", ErrUnavailable
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "offline-grants.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return "", err
	}
	defer db.Close()
	var epoch string
	if err := db.QueryRow("SELECT epoch FROM identity WHERE singleton=1").Scan(&epoch); err != nil {
		return "", err
	}
	if !dropapi.GrantIDPattern.MatchString(epoch) {
		return "", errors.New("invalid ledger identity")
	}
	return epoch, nil
}

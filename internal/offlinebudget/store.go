// Package offlinebudget stores node spending authority independently of the
// control plane. The agent and its host-services process share the local SQLite
// database; every spend commits before any funded activity starts.
package offlinebudget

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
)

var ErrUnavailable = errors.New("offline grant unavailable or insufficient")

type Store struct {
	db    *sql.DB
	epoch string
	now   func() time.Time
}

func Open(stateDir string) (*Store, error) {
	if !filepath.IsAbs(stateDir) {
		return nil, errors.New("offline grant state directory must be absolute")
	}
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(stateDir, "offline-grants.db"), RawQuery: "_busy_timeout=5000&_journal_mode=WAL&_synchronous=FULL&_txlock=immediate"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now}
	if err := s.initialize(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) initialize() error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS identity (singleton INTEGER PRIMARY KEY CHECK(singleton=1),epoch TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS acknowledged(id TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS compute_enrollments (app TEXT NOT NULL, deployment TEXT NOT NULL, PRIMARY KEY(app,deployment));
CREATE TABLE IF NOT EXISTS grants (
 id TEXT PRIMARY KEY, body TEXT NOT NULL, starts INTEGER NOT NULL, ends INTEGER NOT NULL,
 compute INTEGER NOT NULL, s3 INTEGER NOT NULL, compute_spent INTEGER NOT NULL DEFAULT 0,
 s3_spent INTEGER NOT NULL DEFAULT 0, pending INTEGER NOT NULL DEFAULT 0, closed INTEGER NOT NULL DEFAULT 0,
 CHECK(compute_spent>=0 AND compute_spent<=compute), CHECK(s3_spent>=0 AND pending>=0 AND s3_spent+pending<=s3));
INSERT OR IGNORE INTO identity(singleton,epoch) VALUES(1,?)`, hex.EncodeToString(id[:]))
	if err != nil {
		return err
	}
	if err = tx.QueryRow("SELECT epoch FROM identity WHERE singleton=1").Scan(&s.epoch); err != nil {
		return err
	}
	if !dropapi.GrantIDPattern.MatchString(s.epoch) {
		return errors.New("invalid offline grant ledger identity")
	}
	return tx.Commit()
}

func (s *Store) Close() error  { return s.db.Close() }
func (s *Store) Epoch() string { return s.epoch }

// Apply may replay the identical grant; an identity can never gain a new
// amount, start time, recipient or pricing through a repeated desired document.
func (s *Store) Apply(node, app, deployment string, g dropapi.OfflineGrant) error {
	if err := g.Validate(node, s.epoch, app, deployment); err != nil {
		return err
	}
	body, err := json.Marshal(g)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`INSERT INTO grants (id,body,starts,ends,compute,s3) VALUES(?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET body=grants.body WHERE grants.body=excluded.body`,
		g.ID, string(body), g.Starts, g.Ends, g.Compute, g.S3)
	return changed(res, err)
}

func changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrUnavailable
	}
	return nil
}

// SpendCompute pre-pays a bounded interval. Repeating a call incurs a new
// spend, so a lost acknowledgement cannot authorize free runtime.
func (s *Store) SpendCompute(id string, amount int64) error {
	if amount <= 0 || amount > dropapi.MaxGrantMicrocredits {
		return ErrUnavailable
	}
	now := s.now().Unix()
	return changed(s.db.Exec(`UPDATE grants SET compute_spent=compute_spent+? WHERE id=? AND closed=0
AND starts<=? AND ends>? AND compute-compute_spent>=?`, amount, id, now, now, amount))
}

// ReserveS3 charges the full request ceiling before forwarding. The returned
// observation is usable once in this process. Crashes and ambiguous deliveries
// leave the durable ceiling held, without creating per-request database rows.
func (s *Store) ReserveS3(id string, amount int64) (func(int64) error, error) {
	if amount < 0 || amount > dropapi.MaxGrantMicrocredits {
		return nil, ErrUnavailable
	}
	now := s.now().Unix()
	err := changed(s.db.Exec(`UPDATE grants SET pending=pending+? WHERE id=? AND closed=0
AND starts<=? AND ends>? AND s3-s3_spent-pending>=?`, amount, id, now, now, amount))
	if err != nil {
		return nil, err
	}
	var once sync.Once
	return func(actual int64) error {
		if actual < 0 || actual > amount {
			return ErrUnavailable
		}
		result := ErrUnavailable
		once.Do(func() {
			result = changed(s.db.Exec(`UPDATE grants SET pending=pending-?,s3_spent=s3_spent+?
WHERE id=? AND closed=0 AND pending>=?`, amount, actual, id, amount))
		})
		return result
	}, nil
}

// CloseGrant permanently retires the authorization. Pending S3 calls are
// treated as fully used. Their subsequent callbacks can never reduce a receipt.
func (s *Store) CloseGrant(id string) error {
	return changed(s.db.Exec(`UPDATE grants SET closed=1,s3_spent=s3_spent+pending,pending=0 WHERE id=?`, id))
}

func (s *Store) Receipts() ([]dropapi.GrantReceipt, error) {
	rows, err := s.db.Query("SELECT id,compute_spent,s3_spent,closed FROM grants WHERE id NOT IN (SELECT id FROM acknowledged) ORDER BY closed DESC,starts,id LIMIT ?", dropapi.MaxReportApps)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []dropapi.GrantReceipt
	for rows.Next() {
		var r dropapi.GrantReceipt
		if err := rows.Scan(&r.ID, &r.Compute, &r.S3, &r.Closed); err != nil {
			return nil, fmt.Errorf("read offline receipt: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CloseExpired fences the authority in durable state as soon as the node
// observes expiry, even if its wall clock is subsequently corrected backwards.
func (s *Store) CloseExpired() error {
	_, err := s.db.Exec("UPDATE grants SET closed=1,s3_spent=s3_spent+pending,pending=0 WHERE closed=0 AND ends<=?", s.now().Unix())
	return err
}

func (s *Store) CloseDeployment(app, deployment string) error {
	_, err := s.db.Exec("UPDATE grants SET closed=1,s3_spent=s3_spent+pending,pending=0 WHERE closed=0 AND json_extract(body,'$.app')=? AND json_extract(body,'$.deployment')=?", app, deployment)
	return err
}

func (s *Store) AcknowledgeClosed(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec("INSERT OR IGNORE INTO acknowledged SELECT id FROM grants WHERE closed=1 AND id=?", id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type Deployment struct{ App, ID string }

// ActiveDeployments lists only scopes that can still spend.
func (s *Store) ActiveDeployments() ([]Deployment, error) {
	rows, err := s.db.Query("SELECT DISTINCT json_extract(body,'$.app'),json_extract(body,'$.deployment') FROM grants WHERE closed=0")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		var d Deployment
		if err := rows.Scan(&d.App, &d.ID); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

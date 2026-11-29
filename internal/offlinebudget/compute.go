package offlinebudget

import (
	"database/sql"
	"errors"
	"github.com/pocketcontext-labs/pocketcontext-drop/internal/dropapi"
	"net/url"
	"path/filepath"
	"time"

	"github.com/pocketcontext-labs/pocketcontext-drop/internal/appspec"
)

// Enrollment outlives every grant for this deployment, including an unfunded
// first desired document. No replay or closure converts it back to legacy.
func (s *Store) EnrollCompute(app, deployment string) error {
	if !appspec.AppIDPattern.MatchString(app) || !appspec.DeploymentIDOK(app, deployment) {
		return ErrUnavailable
	}
	_, err := s.db.Exec("INSERT OR IGNORE INTO compute_enrollments(app,deployment) VALUES(?,?)", app, deployment)
	return err
}

func (s *Store) ComputeEnrolled(app, deployment string) (bool, error) {
	var enrolled bool
	err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM compute_enrollments WHERE app=? AND deployment=?)", app, deployment).Scan(&enrolled)
	return enrolled, err
}

// PrepayCompute buys VM wall time at the grant's immutable rate (one credit
// per unit-hour). From is the end of the previous slice during early renewal.
func (s *Store) PrepayCompute(app, deployment string, from time.Time) (time.Time, error) {
	const quantum int64 = 5
	now := s.now()
	if from.Before(now) {
		from = now
	}
	if from.Sub(now) > time.Duration(quantum)*time.Second {
		return time.Time{}, ErrUnavailable
	}
	tx, err := s.db.Begin()
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback()
	var grant string
	var ends, units, left int64
	err = tx.QueryRow(`SELECT id,ends,json_extract(body,'$.computeUnits'),compute-compute_spent FROM grants
 WHERE closed=0 AND starts<=? AND ends>=? AND json_extract(body,'$.epoch')=? AND json_extract(body,'$.app')=?
 AND json_extract(body,'$.deployment')=? AND json_extract(body,'$.computeUnits') BETWEEN 1 AND 16
 AND (compute-compute_spent)*3600 >= json_extract(body,'$.computeUnits')*1000000
 ORDER BY ends,id LIMIT 1`, now.Unix(), from.Add(2*time.Second-time.Nanosecond).Unix(), s.epoch, app, deployment).Scan(&grant, &ends, &units, &left)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, ErrUnavailable
	}
	if err != nil {
		return time.Time{}, err
	}
	rate := units * 1_000_000
	seconds := min(quantum, left*3600/rate, int64(time.Unix(ends, 0).Sub(from)/time.Second))
	if seconds < 1 {
		return time.Time{}, ErrUnavailable
	}
	amount := (seconds*rate + 3599) / 3600
	if err := changed(tx.Exec("UPDATE grants SET compute_spent=compute_spent+? WHERE id=? AND closed=0 AND compute-compute_spent>=?", amount, grant, amount)); err != nil {
		return time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return time.Time{}, err
	}
	return from.Add(time.Duration(seconds) * time.Second), nil
}

// OpenComputeGuard only opens an already provisioned ledger. A lost or
// replaced database must never make a budgeted deployment appear legacy.
func OpenComputeGuard(dir, epoch string) (*Store, error) {
	if !filepath.IsAbs(dir) || !dropapi.GrantIDPattern.MatchString(epoch) {
		return nil, ErrUnavailable
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(dir, "offline-grants.db"), RawQuery: "mode=rw&_busy_timeout=500&_synchronous=FULL&_txlock=immediate"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var current string
	if err = db.QueryRow("SELECT epoch FROM identity WHERE singleton=1").Scan(&current); err != nil || current != epoch {
		db.Close()
		if err != nil {
			return nil, err
		}
		return nil, ErrUnavailable
	}
	return &Store{db: db, epoch: epoch, now: time.Now}, nil
}

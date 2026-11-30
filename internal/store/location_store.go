package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Location is one point the operator's phone reported.
type Location struct {
	Lat, Lon  float64
	AccuracyM float64
	// Label is a name for the place when the reporter knows one ("home"),
	// otherwise "".
	Label string
	// At is when the phone took the fix, not when it reached the server: a
	// batch sent after an hour offline carries an hour of old points.
	At time.Time
	// Device is the name of the paired device that sent it.
	Device string
}

// LocationStore is everything the rest of KARMAX needs to know about where
// the operator is. *Store implements it; history pruning is the API's
// business (PruneLocations) and deliberately not part of it.
type LocationStore interface {
	SaveLocation(ctx context.Context, l Location) error
	LatestLocation(ctx context.Context) (Location, bool, error)
}

var _ LocationStore = (*Store)(nil)

// SaveLocation stores one point. The same device reporting the same instant
// twice (a batch resent after its response was lost) is stored once.
func (s *Store) SaveLocation(ctx context.Context, l Location) error {
	if l.At.IsZero() {
		l.At = time.Now()
	}
	_, err := s.execCtx(ctx,
		`INSERT INTO locations (device, lat, lon, accuracy_m, label, at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(device, at) DO NOTHING`,
		l.Device, l.Lat, l.Lon, l.AccuracyM, l.Label, l.At, time.Now())
	return err
}

// LatestLocation is the most recent point by the time it was taken. false
// means no point has ever been stored.
func (s *Store) LatestLocation(ctx context.Context) (Location, bool, error) {
	var l Location
	err := s.queryRowCtx(ctx,
		`SELECT device, lat, lon, accuracy_m, label, at FROM locations ORDER BY at DESC, id DESC LIMIT 1`).
		Scan(&l.Device, &l.Lat, &l.Lon, &l.AccuracyM, &l.Label, &l.At)
	if errors.Is(err, sql.ErrNoRows) {
		return Location{}, false, nil
	}
	if err != nil {
		return Location{}, false, err
	}
	return l, true, nil
}

// PruneLocations bounds the history: it drops points taken before olderThan
// and everything beyond the newest keep points (keep <= 0: no count cap). The
// latest point always survives, however old, so "where was the operator last
// seen" still has an answer after a month with the phone off.
func (s *Store) PruneLocations(ctx context.Context, olderThan time.Time, keep int) (int64, error) {
	var latestID int64
	err := s.queryRowCtx(ctx, `SELECT id FROM locations ORDER BY at DESC, id DESC LIMIT 1`).Scan(&latestID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}

	res, err := s.execCtx(ctx, `DELETE FROM locations WHERE at < ? AND id <> ?`, olderThan, latestID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if keep <= 0 {
		return n, nil
	}

	// The keep-th newest point's time is the cut: anything strictly older
	// goes. Found first rather than in a subquery, because MySQL refuses a
	// DELETE whose subquery reads the table being deleted from.
	var cutAt time.Time
	var cutID int64
	err = s.queryRowCtx(ctx,
		`SELECT at, id FROM locations ORDER BY at DESC, id DESC LIMIT 1 OFFSET ?`, keep-1).Scan(&cutAt, &cutID)
	if errors.Is(err, sql.ErrNoRows) {
		return n, nil
	}
	if err != nil {
		return n, err
	}
	res, err = s.execCtx(ctx,
		`DELETE FROM locations WHERE (at < ? OR (at = ? AND id < ?)) AND id <> ?`, cutAt, cutAt, cutID, latestID)
	if err != nil {
		return n, err
	}
	m, _ := res.RowsAffected()
	return n + m, nil
}

// CountLocations is how many points are held, for tests and the CLI.
func (s *Store) CountLocations(ctx context.Context) (int, error) {
	var n int
	err := s.queryRowCtx(ctx, `SELECT COUNT(*) FROM locations`).Scan(&n)
	return n, err
}

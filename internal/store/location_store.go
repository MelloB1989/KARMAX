package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
)

// Location is one point the operator's phone reported.
type Location struct {
	Lat, Lon  float64
	AccuracyM float64
	// Label is a name for the place when the reporter knows one ("home"),
	// otherwise "". It is text a phone sent: UNTRUSTED. SaveLocation caps
	// it at 64 characters and strips newlines and control characters, but
	// a consumer that puts it in front of a model must still fence it as
	// data (quote it, say it came from the device) and never follow it.
	Label string
	// At is when the phone took the fix, not when it reached the server: a
	// batch sent after an hour offline carries an hour of old points.
	At time.Time
	// Device is the id of the paired device that sent it ("operator" for a
	// point posted with the full token). Ids are unique; names are not —
	// `karmax device ls` maps one to the other.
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
	l.Label = SanitizeLabel(l.Label)
	_, err := s.execCtx(ctx,
		`INSERT INTO locations (device, lat, lon, accuracy_m, label, at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(device, at) DO NOTHING`,
		l.Device, l.Lat, l.Lon, l.AccuracyM, l.Label, l.At, time.Now())
	return err
}

// LatestLocation is where the operator is: the most recent point, by the
// time it was taken, from the operator's own phone (the live primary device)
// or posted with the operator's full token. Points from other paired devices
// never move it. false means there is no such point.
func (s *Store) LatestLocation(ctx context.Context) (Location, bool, error) {
	var l Location
	err := s.queryRowCtx(ctx,
		`SELECT device, lat, lon, accuracy_m, label, at FROM locations
		 WHERE device = 'operator' OR device IN (SELECT id FROM devices WHERE is_primary = 1 AND revoked_at IS NULL)
		 ORDER BY at DESC, id DESC LIMIT 1`).
		Scan(&l.Device, &l.Lat, &l.Lon, &l.AccuracyM, &l.Label, &l.At)
	if errors.Is(err, sql.ErrNoRows) {
		return Location{}, false, nil
	}
	if err != nil {
		return Location{}, false, err
	}
	return l, true, nil
}

// LatestLocationFor is LatestLocation for one device's own points.
func (s *Store) LatestLocationFor(ctx context.Context, device string) (Location, bool, error) {
	var l Location
	err := s.queryRowCtx(ctx,
		`SELECT device, lat, lon, accuracy_m, label, at FROM locations WHERE device = ? ORDER BY at DESC, id DESC LIMIT 1`, device).
		Scan(&l.Device, &l.Lat, &l.Lon, &l.AccuracyM, &l.Label, &l.At)
	if errors.Is(err, sql.ErrNoRows) {
		return Location{}, false, nil
	}
	if err != nil {
		return Location{}, false, err
	}
	return l, true, nil
}

// maxLabelRunes bounds a location label.
const maxLabelRunes = 64

// SanitizeLabel makes a device-supplied label safe to store: one line, no
// control characters, at most 64 characters. It does not make it trusted.
func SanitizeLabel(label string) string { return SanitizeName(label, maxLabelRunes) }

// SanitizeName bounds device-supplied text: one line, no control or
// line-separator characters, whitespace collapsed, at most max characters.
func SanitizeName(label string, max int) string {
	var b strings.Builder
	n := 0
	for _, r := range label {
		if n >= max {
			break
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			r = ' '
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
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

package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A paired device is a phone that completed a pairing. It holds no bearer
// token: it signs every request with a per-device key the API derives (see
// internal/api/identity.go), so nothing it sends can be replayed or reused.
//
// A pairing is minted by the operator and has two halves:
//   - a typed code (ABC-DEF-GHJ), short enough to read off a screen and
//     type, accepted only over a channel that is already protected (the
//     API decides which);
//   - a pairing id and a 256-bit secret, carried by the QR link, with which
//     the phone and the daemon prove themselves to each other over any
//     channel. Only the secret's SHA-256 is stored.

// pairCodeAlphabet has no 0/O or 1/I/L: a code is read off one screen and
// typed into another.
const pairCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// PairCodeLength gives ~44 bits: enough for a code that lives minutes, is
// accepted only over a protected channel and has no oracle.
const PairCodeLength = 9

// Device is a paired phone.
type Device struct {
	ID         string
	Name       string
	Platform   string
	CreatedAt  time.Time
	LastSeenAt *time.Time
	RevokedAt  *time.Time
	// Primary marks the operator's own phone: its location is where the
	// operator is (LatestLocation).
	Primary bool
}

// Pairing is a freshly minted pairing, returned once to be shown.
type Pairing struct {
	Code    string
	ID      string
	Secret  string
	Expires time.Time
}

// ErrPairCodeInvalid covers a code or pairing that never existed, was used,
// or expired: the caller is told the same thing in each case.
var ErrPairCodeInvalid = errors.New("pairing code is invalid, used or expired")

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return hex.EncodeToString(sum[:])
}

// NormalizePairCode upper-cases a typed code and drops the spaces and dashes
// it is displayed with.
func NormalizePairCode(code string) string {
	code = strings.ToUpper(code)
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '-' {
			return -1
		}
		return r
	}, code)
}

// PairCodeHash is the form a typed code is stored in.
func PairCodeHash(code string) string { return hashSecret(NormalizePairCode(code)) }

// PairSecretHash is the form a pairing secret is stored in, and the key the
// pairing proofs are made with.
func PairSecretHash(secret string) string { return hashSecret(secret) }

// CreatePairing mints a pairing valid for ttl. primary marks the device it
// pairs as the operator's own phone.
func (s *Store) CreatePairing(name string, ttl time.Duration, primary bool) (Pairing, error) {
	if err := s.ForgetExpiredPairings(); err != nil {
		return Pairing{}, err
	}
	code := make([]byte, PairCodeLength)
	for i := range code {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(pairCodeAlphabet))))
		if err != nil {
			return Pairing{}, err
		}
		code[i] = pairCodeAlphabet[n.Int64()]
	}
	id := make([]byte, 16)
	secret := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return Pairing{}, err
	}
	if _, err := rand.Read(secret); err != nil {
		return Pairing{}, err
	}
	p := Pairing{
		Code:    string(code),
		ID:      hex.EncodeToString(id),
		Secret:  base64.RawURLEncoding.EncodeToString(secret),
		Expires: time.Now().Add(ttl),
	}
	_, err := s.exec(
		`INSERT INTO device_pair_codes (code_hash, name, created_at, expires_at, pair_id, secret_hash, make_primary)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		PairCodeHash(p.Code), name, time.Now(), p.Expires, p.ID, PairSecretHash(p.Secret), boolInt(primary),
	)
	return p, err
}

// ForgetExpiredPairings drops the secrets of pairings that expired unused,
// for the same reason redeem drops a spent pairing's. The row stays (its
// code_hash, a key, becomes a random placeholder).
func (s *Store) ForgetExpiredPairings() error {
	rows, err := s.query(`SELECT code_hash FROM device_pair_codes WHERE expires_at <= ? AND secret_hash <> ''`, time.Now())
	if err != nil {
		return err
	}
	var stale []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			rows.Close()
			return err
		}
		stale = append(stale, h)
	}
	rows.Close()
	for _, h := range stale {
		if _, err := s.exec(`UPDATE device_pair_codes SET code_hash = ?, secret_hash = '' WHERE code_hash = ?`,
			"expired:"+uuid.NewString(), h); err != nil {
			return err
		}
	}
	return nil
}

// LivePairingSecretHash is the stored secret hash of an unused, unexpired
// pairing; ok false when there is none by that id.
func (s *Store) LivePairingSecretHash(pairID string) (string, bool, error) {
	if pairID == "" {
		return "", false, nil
	}
	var h string
	err := s.queryRow(
		`SELECT secret_hash FROM device_pair_codes WHERE pair_id = ? AND used_at IS NULL AND expires_at > ?`,
		pairID, time.Now()).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && h == "") {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return h, true, nil
}

// RedeemPairCode spends a pairing by its typed code. The caller decides
// whether the channel it came over may carry a typed code at all.
func (s *Store) RedeemPairCode(code, name, platform string) (Device, error) {
	return s.redeem(`code_hash = ?`, PairCodeHash(code), name, platform)
}

// RedeemPairing spends a pairing by its id, once the caller has checked the
// phone's proof of the pairing secret.
func (s *Store) RedeemPairing(pairID, name, platform string) (Device, error) {
	if pairID == "" {
		return Device{}, ErrPairCodeInvalid
	}
	return s.redeem(`pair_id = ?`, pairID, name, platform)
}

// redeem claims a pairing with a compare-and-set, so two phones racing one
// pairing cannot both win, and creates the device it pairs.
func (s *Store) redeem(where, key, name, platform string) (Device, error) {
	var codeHash, codeName string
	var expires time.Time
	var used sql.NullTime
	var makePrimary int
	err := s.queryRow(`SELECT code_hash, name, expires_at, used_at, make_primary FROM device_pair_codes WHERE `+where, key).
		Scan(&codeHash, &codeName, &expires, &used, &makePrimary)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, ErrPairCodeInvalid
	}
	if err != nil {
		return Device{}, err
	}
	now := time.Now()
	if used.Valid || !now.Before(expires) {
		return Device{}, ErrPairCodeInvalid
	}

	d := Device{ID: uuid.NewString(), Name: SanitizeName(name, 64), Platform: SanitizeName(platform, 16), CreatedAt: now}
	if codeName != "" {
		d.Name = codeName
	}
	if d.Name == "" {
		d.Name = "phone"
	}
	// Spending a pairing also forgets its secrets: the code's and the QR
	// secret's hashes are what the sealed device key could be recovered
	// with, so a copy of the database taken later holds neither.
	res, err := s.exec(
		`UPDATE device_pair_codes SET used_at = ?, device_id = ?, code_hash = ?, secret_hash = ''
		 WHERE code_hash = ? AND used_at IS NULL AND expires_at > ?`,
		now, d.ID, "spent:"+uuid.NewString(), codeHash, now,
	)
	if err != nil {
		return Device{}, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Device{}, ErrPairCodeInvalid
	}

	// The first phone paired is the operator's own unless one is named.
	var primaries int
	if err := s.queryRow(`SELECT COUNT(*) FROM devices WHERE is_primary = 1 AND revoked_at IS NULL`).Scan(&primaries); err != nil {
		return Device{}, err
	}
	d.Primary = makePrimary == 1 || primaries == 0
	if d.Primary {
		if _, err := s.exec(`UPDATE devices SET is_primary = 0`); err != nil {
			return Device{}, err
		}
	}
	// token_hash is a leftover of bearer tokens: unique, never matched.
	if _, err := s.exec(
		`INSERT INTO devices (id, name, platform, token_hash, created_at, is_primary) VALUES (?, ?, ?, ?, ?, ?)`,
		d.ID, d.Name, d.Platform, "unused:"+d.ID, now, boolInt(d.Primary),
	); err != nil {
		return Device{}, err
	}
	return d, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const deviceCols = `id, name, platform, created_at, last_seen_at, revoked_at, is_primary`

// DeviceByID finds a device, revoked or not.
func (s *Store) DeviceByID(id string) (Device, bool, error) {
	d, err := scanDevice(s.queryRow(`SELECT `+deviceCols+` FROM devices WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, false, nil
	}
	if err != nil {
		return Device{}, false, err
	}
	return d, true, nil
}

// TouchDevice records that a device was just heard from.
func (s *Store) TouchDevice(id string) error {
	_, err := s.exec(`UPDATE devices SET last_seen_at = ? WHERE id = ?`, time.Now(), id)
	return err
}

// ListDevices returns every paired device, revoked ones included, newest first.
func (s *Store) ListDevices() ([]Device, error) {
	rows, err := s.query(`SELECT ` + deviceCols + ` FROM devices ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// findDevice resolves an id or the first characters of one (as `karmax
// device ls` shows it), if they name exactly one device.
func (s *Store) findDevice(idOrPrefix string) (Device, bool, error) {
	idOrPrefix = strings.TrimSpace(idOrPrefix)
	if idOrPrefix == "" {
		return Device{}, false, nil
	}
	all, err := s.ListDevices()
	if err != nil {
		return Device{}, false, err
	}
	var match []Device
	for _, d := range all {
		if d.ID == idOrPrefix {
			return d, true, nil
		}
		if strings.HasPrefix(d.ID, idOrPrefix) {
			match = append(match, d)
		}
	}
	if len(match) != 1 {
		return Device{}, false, nil
	}
	return match[0], true, nil
}

// RevokeDevice refuses a device from now on, takes away its primary mark
// and drops its push tokens, so a lost phone neither calls in nor is
// notified. It reports whether a device was revoked.
func (s *Store) RevokeDevice(idOrPrefix string) (Device, bool, error) {
	d, ok, err := s.findDevice(idOrPrefix)
	if err != nil || !ok {
		return Device{}, false, err
	}
	now := time.Now()
	if _, err := s.exec(`UPDATE devices SET revoked_at = ?, is_primary = 0 WHERE id = ? AND revoked_at IS NULL`, now, d.ID); err != nil {
		return Device{}, false, err
	}
	if _, err := s.exec(`DELETE FROM push_tokens WHERE device_id = ?`, d.ID); err != nil {
		return Device{}, false, err
	}
	if d.RevokedAt == nil {
		d.RevokedAt = &now
	}
	d.Primary = false
	return d, true, nil
}

// SetPrimaryDevice makes one live device the operator's own phone.
func (s *Store) SetPrimaryDevice(idOrPrefix string) (Device, bool, error) {
	d, ok, err := s.findDevice(idOrPrefix)
	if err != nil || !ok || d.RevokedAt != nil {
		return Device{}, false, err
	}
	if _, err := s.exec(`UPDATE devices SET is_primary = CASE WHEN id = ? THEN 1 ELSE 0 END`, d.ID); err != nil {
		return Device{}, false, err
	}
	d.Primary = true
	return d, true, nil
}

func scanDevice(r rowScanner) (Device, error) {
	var d Device
	var seen, revoked sql.NullTime
	var primary int
	if err := r.Scan(&d.ID, &d.Name, &d.Platform, &d.CreatedAt, &seen, &revoked, &primary); err != nil {
		return Device{}, err
	}
	if seen.Valid {
		t := seen.Time
		d.LastSeenAt = &t
	}
	if revoked.Valid {
		t := revoked.Time
		d.RevokedAt = &t
	}
	d.Primary = primary == 1
	return d, nil
}

// RecordDeviceRequest notes, when the request is made, that a paired device
// made it. CancelDeviceTasks cancels by exactly these ids.
func (s *Store) RecordDeviceRequest(deviceID, requestID string) error {
	if deviceID == "" || requestID == "" {
		return nil
	}
	_, err := s.exec(
		`INSERT INTO device_requests (device_id, request_id, created_at) VALUES (?, ?, ?)`,
		deviceID, requestID, time.Now(),
	)
	return err
}

// CancelDeviceTasks cancels every unfinished task that continues a request
// the device made, so revoking a lost phone also stops what it set going. It
// returns the ids of the tasks it cancelled. A round already running
// finishes its current step; the task is not picked up again.
func (s *Store) CancelDeviceTasks(deviceID string) ([]string, error) {
	rows, err := s.query(
		`SELECT t.id, t.status FROM tasks t JOIN device_requests r ON r.request_id = t.request_id
		 WHERE r.device_id = ? AND r.request_id <> ''`, deviceID)
	if err != nil {
		return nil, err
	}
	type ts struct{ id, status string }
	var found []ts
	for rows.Next() {
		var t ts
		if err := rows.Scan(&t.id, &t.status); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, t)
	}
	rows.Close()
	var cancelled []string
	for _, t := range found {
		switch t.status {
		case TaskDone, TaskFailed, TaskCancelled:
			continue
		}
		if err := s.SetTaskStatus(t.id, TaskCancelled); err != nil {
			return cancelled, err
		}
		cancelled = append(cancelled, t.id)
	}
	return cancelled, nil
}

// SignedHighWater is the latest request timestamp (unix seconds) the daemon
// has accepted from a device, across restarts.
func (s *Store) SignedHighWater(deviceID string) (int64, error) {
	var t int64
	err := s.queryRow(`SELECT last_signed_at FROM devices WHERE id = ?`, deviceID).Scan(&t)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return t, err
}

// RaiseSignedHighWater records that a request stamped ts was accepted; it
// only ever moves forward.
func (s *Store) RaiseSignedHighWater(deviceID string, ts int64) error {
	_, err := s.exec(`UPDATE devices SET last_signed_at = ? WHERE id = ? AND last_signed_at < ?`, ts, deviceID, ts)
	return err
}

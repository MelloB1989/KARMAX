package store

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// A paired device is a phone that exchanged a one-time pairing code for a
// token of its own. The token is narrower than KARMAX_API_TOKEN (the API
// decides what it may reach) and is stored only as a hash.

// DeviceTokenPrefix marks a device token, so a token is recognisable as one
// in a log or a settings screen without a lookup.
const DeviceTokenPrefix = "kmxd_"

// pairCodeAlphabet has no 0/O or 1/I/L: a code is read off one screen and
// typed into another.
const pairCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// PairCodeLength gives ~44 bits: with a code living minutes and the exchange
// rate-limited, guessing one is not a way in.
const PairCodeLength = 9

// Device is a paired phone.
type Device struct {
	ID         string
	Name       string
	Platform   string
	CreatedAt  time.Time
	LastSeenAt *time.Time
	RevokedAt  *time.Time
}

// ErrPairCodeInvalid covers a code that never existed, was used, or expired:
// the caller is told the same thing in each case.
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

// CreatePairCode mints a one-time code valid for ttl. Only its hash is kept;
// the plain code is returned once, to be shown to the operator.
func (s *Store) CreatePairCode(name string, ttl time.Duration) (code string, expires time.Time, err error) {
	b := make([]byte, PairCodeLength)
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	out := make([]byte, PairCodeLength)
	for i, v := range b {
		out[i] = pairCodeAlphabet[int(v)%len(pairCodeAlphabet)]
	}
	code = string(out)
	now := time.Now()
	expires = now.Add(ttl)
	_, err = s.exec(
		`INSERT INTO device_pair_codes (code_hash, name, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hashSecret(code), name, now, expires,
	)
	return code, expires, err
}

// RedeemPairCode spends a code and creates the device it pairs, returning
// the device and its token (shown to the phone once, never stored). The code
// is claimed with a compare-and-set, so two phones racing one code cannot
// both win.
func (s *Store) RedeemPairCode(code, name, platform string) (Device, string, error) {
	h := hashSecret(NormalizePairCode(code))
	var codeName string
	var expires time.Time
	var used sql.NullTime
	err := s.queryRow(`SELECT name, expires_at, used_at FROM device_pair_codes WHERE code_hash = ?`, h).
		Scan(&codeName, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, "", ErrPairCodeInvalid
	}
	if err != nil {
		return Device{}, "", err
	}
	now := time.Now()
	if used.Valid || !now.Before(expires) {
		return Device{}, "", ErrPairCodeInvalid
	}

	d := Device{ID: uuid.NewString(), Name: strings.TrimSpace(name), Platform: platform, CreatedAt: now}
	if codeName != "" {
		d.Name = codeName
	}
	if d.Name == "" {
		d.Name = "phone"
	}
	res, err := s.exec(
		`UPDATE device_pair_codes SET used_at = ?, device_id = ? WHERE code_hash = ? AND used_at IS NULL AND expires_at > ?`,
		now, d.ID, h, now,
	)
	if err != nil {
		return Device{}, "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return Device{}, "", ErrPairCodeInvalid
	}

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Device{}, "", err
	}
	token := DeviceTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	if _, err := s.exec(
		`INSERT INTO devices (id, name, platform, token_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
		d.ID, d.Name, d.Platform, hashSecret(token), now,
	); err != nil {
		return Device{}, "", err
	}
	return d, token, nil
}

// DeviceByToken finds the live (not revoked) device a token belongs to.
func (s *Store) DeviceByToken(token string) (Device, bool, error) {
	if !strings.HasPrefix(token, DeviceTokenPrefix) {
		return Device{}, false, nil
	}
	d, err := scanDevice(s.queryRow(
		`SELECT id, name, platform, created_at, last_seen_at, revoked_at FROM devices WHERE token_hash = ? AND revoked_at IS NULL`,
		hashSecret(token)))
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
	rows, err := s.query(`SELECT id, name, platform, created_at, last_seen_at, revoked_at FROM devices ORDER BY created_at DESC`)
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

// RevokeDevice refuses a device's token from now on and drops its push
// tokens, so a lost phone neither calls in nor is notified. idOrPrefix may be
// the first characters of the id, as `karmax device ls` shows it, if they
// name exactly one device. It reports whether a device was revoked.
func (s *Store) RevokeDevice(idOrPrefix string) (Device, bool, error) {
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
			match = []Device{d}
			break
		}
		if strings.HasPrefix(d.ID, idOrPrefix) {
			match = append(match, d)
		}
	}
	if len(match) != 1 {
		return Device{}, false, nil
	}
	d := match[0]
	now := time.Now()
	if _, err := s.exec(`UPDATE devices SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, now, d.ID); err != nil {
		return Device{}, false, err
	}
	if _, err := s.exec(`DELETE FROM push_tokens WHERE device_id = ?`, d.ID); err != nil {
		return Device{}, false, err
	}
	if d.RevokedAt == nil {
		d.RevokedAt = &now
	}
	return d, true, nil
}

func scanDevice(r rowScanner) (Device, error) {
	var d Device
	var seen, revoked sql.NullTime
	if err := r.Scan(&d.ID, &d.Name, &d.Platform, &d.CreatedAt, &seen, &revoked); err != nil {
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
	return d, nil
}

// RecordDeviceRequest notes that a paired device made a chat request: by its
// request id when the API made the request, by its conversation id when the
// runtime did (a streamed chat). CancelDeviceTasks reads these back.
func (s *Store) RecordDeviceRequest(deviceID, requestID, conversationID string) error {
	_, err := s.exec(
		`INSERT INTO device_requests (device_id, request_id, conversation_id, created_at) VALUES (?, ?, ?, ?)`,
		deviceID, requestID, conversationID, time.Now(),
	)
	return err
}

// CancelDeviceTasks cancels every unfinished task that continues a request a
// device made, so revoking a lost phone also stops what it set going. It
// returns the ids of the tasks it cancelled. A round already running finishes
// its current step; the task is not picked up again.
func (s *Store) CancelDeviceTasks(deviceID string) ([]string, error) {
	rows, err := s.query(`SELECT request_id, conversation_id FROM device_requests WHERE device_id = ?`, deviceID)
	if err != nil {
		return nil, err
	}
	var requestIDs, conversations []string
	for rows.Next() {
		var rid, cid string
		if err := rows.Scan(&rid, &cid); err != nil {
			rows.Close()
			return nil, err
		}
		if rid != "" {
			requestIDs = append(requestIDs, rid)
		}
		if cid != "" {
			conversations = append(conversations, cid)
		}
	}
	rows.Close()

	// A streamed chat's request is journalled by the runtime with its
	// conversation in Where: "… (conversation <id>)".
	for _, cid := range conversations {
		r, err := s.query(`SELECT event_id FROM agent_turns WHERE event_kind = 'request.chat' AND event_json LIKE ?`,
			"%(conversation "+likeEscape(cid)+")%")
		if err != nil {
			return nil, err
		}
		for r.Next() {
			var id string
			if err := r.Scan(&id); err == nil {
				requestIDs = append(requestIDs, id)
			}
		}
		r.Close()
	}

	var cancelled []string
	for _, rid := range requestIDs {
		r, err := s.query(`SELECT id, status FROM tasks WHERE request_id = ?`, rid)
		if err != nil {
			return cancelled, err
		}
		type ts struct{ id, status string }
		var found []ts
		for r.Next() {
			var t ts
			if err := r.Scan(&t.id, &t.status); err == nil {
				found = append(found, t)
			}
		}
		r.Close()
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
	}
	return cancelled, nil
}

// likeEscape keeps a value from acting as a LIKE pattern. Conversation ids
// are uuids, so this is belt and braces.
func likeEscape(s string) string {
	return strings.NewReplacer("%", "", "_", "").Replace(s)
}

// LivePairCodeHashes are the hashes of the pairing codes still unused and
// unexpired — what the daemon proves knowledge of to a pairing phone.
func (s *Store) LivePairCodeHashes() ([]string, error) {
	rows, err := s.query(`SELECT code_hash FROM device_pair_codes WHERE used_at IS NULL AND expires_at > ?`, time.Now())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// DeviceByID finds a device, revoked or not.
func (s *Store) DeviceByID(id string) (Device, bool, error) {
	d, err := scanDevice(s.queryRow(
		`SELECT id, name, platform, created_at, last_seen_at, revoked_at FROM devices WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Device{}, false, nil
	}
	if err != nil {
		return Device{}, false, err
	}
	return d, true, nil
}

// PairCodeHash is the form a code is stored and proven in.
func PairCodeHash(code string) string { return hashSecret(NormalizePairCode(code)) }

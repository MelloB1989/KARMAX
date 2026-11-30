package store

import (
	"database/sql"
	"time"
)

// PushToken is a registered mobile push token (e.g. an Expo push token) used to
// deliver notifications to the operator's phone.
type PushToken struct {
	Token     string
	Platform  string
	DeviceID  string // the paired device that registered it; "" for a full-token caller
	UpdatedAt time.Time
	DeadAt    *time.Time // when the push service last said it no longer reaches a phone
}

// RegisterPushToken upserts a push token, refreshing its platform and
// timestamp. Registering a token again brings it back to life: the phone
// re-registers on every launch, so a token Expo rejected once and the app
// still holds is retried rather than lost for good.
func (s *Store) RegisterPushToken(token, platform string) error {
	return s.RegisterDevicePushToken(token, platform, "")
}

// RegisterDevicePushToken is RegisterPushToken for a token a paired device
// sent, so revoking the device drops its tokens too.
func (s *Store) RegisterDevicePushToken(token, platform, deviceID string) error {
	_, err := s.exec(
		`INSERT INTO push_tokens (token, platform, device_id) VALUES (?, ?, ?)
		 ON CONFLICT(token) DO UPDATE SET platform = excluded.platform, device_id = excluded.device_id, dead_at = NULL, updated_at = datetime('now')`,
		token, platform, deviceID,
	)
	return err
}

// MarkPushTokenDead records that the push service refused a token as no
// longer registered. It stops being sent to until the phone registers it again.
func (s *Store) MarkPushTokenDead(token string) error {
	_, err := s.exec(`UPDATE push_tokens SET dead_at = ? WHERE token = ?`, time.Now(), token)
	return err
}

// ListPushTokens returns the live push tokens, most recently updated first.
func (s *Store) ListPushTokens() ([]PushToken, error) {
	return s.listPushTokens(`WHERE dead_at IS NULL`)
}

// ListAllPushTokens returns every push token, dead ones included.
func (s *Store) ListAllPushTokens() ([]PushToken, error) {
	return s.listPushTokens(``)
}

func (s *Store) listPushTokens(where string) ([]PushToken, error) {
	rows, err := s.query(`SELECT token, COALESCE(platform, ''), device_id, updated_at, dead_at FROM push_tokens ` + where + ` ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tokens []PushToken
	for rows.Next() {
		var t PushToken
		var dead sql.NullTime
		if err := rows.Scan(&t.Token, &t.Platform, &t.DeviceID, &t.UpdatedAt, &dead); err != nil {
			return nil, err
		}
		if dead.Valid {
			d := dead.Time
			t.DeadAt = &d
		}
		tokens = append(tokens, t)
	}
	return tokens, rows.Err()
}

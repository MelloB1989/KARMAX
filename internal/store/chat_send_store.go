package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// How far a message may stand from the moment its send was written down, while
// the send has no message id yet.
const (
	sendSettles = 10 * time.Minute
	sendSkew    = 2 * time.Minute
)

func sendHash(text string) string {
	h := sha256.Sum256([]byte(strings.Join(strings.Fields(text), " ")))
	return hex.EncodeToString(h[:])
}

// SendStarts and SendEnds keep comms.SendLog. The text is kept as a hash only.
func (s *Store) SendStarts(service, account, producer, text string, at time.Time) (string, error) {
	if err := s.EnsurePeopleAsks(); err != nil {
		return "", err
	}
	id := uuid.New().String()
	_, err := s.peopleAskSet(`INSERT INTO own_sends (id, service, account, producer, text_hash, message, sent_at) VALUES (?, ?, ?, ?, ?, '', ?)`,
		id, service, strings.ToLower(account), producer, sendHash(text), at.UTC())
	return id, err
}

func (s *Store) SendEnds(id, message string, sent bool) error {
	if !sent {
		_, err := s.peopleAskSet(`DELETE FROM own_sends WHERE id = ?`, id)
		return err
	}
	_, err := s.peopleAskSet(`UPDATE own_sends SET message = ? WHERE id = ?`, message, id)
	return err
}

// OwnSend reports whether KARMAX itself wrote a message, by its id, or by its
// words and time while that send's id is not known; and who in KARMAX did.
func (s *Store) OwnSend(service, message, text string, at time.Time) (producer string, own bool, err error) {
	if err := s.EnsurePeopleAsks(); err != nil {
		return "", false, err
	}
	err = s.queryRow(`SELECT producer FROM own_sends WHERE service = ? AND (message = ?
	OR (message = '' AND text_hash = ? AND sent_at BETWEEN ? AND ?)) ORDER BY message DESC LIMIT 1`,
		service, message, sendHash(text), at.Add(-sendSettles).UTC(), at.Add(sendSkew).UTC()).Scan(&producer)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return producer, err == nil, err
}

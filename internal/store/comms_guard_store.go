package store

import (
	"database/sql"
	"errors"
	"fmt"
	"github.com/MelloB1989/karmax/internal/withheld"
	"strings"
	"time"
)

// claimEnd is when a claim of ttl made now ends, in the whole seconds the
// store keeps: rounded up, so a claim never ends sooner than it was asked for.
func claimEnd(ttl time.Duration) string {
	return time.Now().Add(ttl + time.Second - time.Nanosecond).UTC().Format("2006-01-02 15:04:05")
}

// KVClaim takes a key for the caller alone: it writes value only when the key
// is absent or its time has passed, and reports whether this caller won. Two
// processes claiming one key over one database never both win: the claim is a
// single INSERT that the key's uniqueness decides. lapsed is the value of an
// expired entry this claim replaced, so the caller can tell what was there.
func (s *Store) KVClaim(group, key, value string, ttl time.Duration) (won bool, lapsed string, err error) {
	group, key = strings.TrimSpace(group), strings.TrimSpace(key)
	if group == "" || key == "" {
		return false, "", sql.ErrNoRows
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	// An expired entry is cleared first; whoever then inserts wins. Clearing
	// an entry another process just claimed cannot happen: a fresh claim has
	// not expired.
	err = s.queryRow(`
SELECT value FROM kv_memory
WHERE grp = ? AND key = ? AND expires_at IS NOT NULL AND expires_at <= datetime('now')`, group, key).Scan(&lapsed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, "", err
	}
	if _, err := s.exec(`
DELETE FROM kv_memory
WHERE grp = ? AND key = ? AND expires_at IS NOT NULL AND expires_at <= datetime('now')`, group, key); err != nil {
		return false, "", err
	}
	var expires any
	if ttl > 0 {
		expires = claimEnd(ttl)
	}
	res, err := s.exec(`
INSERT OR IGNORE INTO kv_memory (grp, key, value, expires_at, created_at, updated_at)
VALUES (?, ?, ?, ?, datetime('now'), datetime('now'))`, group, key, value, expires)
	if err != nil {
		return false, "", err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, "", err
	}
	if n != 1 {
		lapsed = ""
	}
	return n == 1, lapsed, nil
}

// BlankChannelMessage overwrites the text of a chat's stored messages, by any
// of the ids given: how a message the sender deleted leaves the history.
func (s *Store) BlankChannelMessage(channelID string, ids []string, content string) error {
	if len(ids) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	args := []any{withheld.Mask(content), channelID}
	marks := make([]string, len(ids))
	for i, id := range ids {
		marks[i] = "?"
		args = append(args, id)
	}
	_, err := s.exec(`UPDATE channel_messages SET content = ? WHERE channel_id = ? AND id IN (`+
		strings.Join(marks, ", ")+`)`, args...)
	return err
}

// ChannelMessageByID is a chat's stored message under the first of the ids
// given that names one, however long ago it was stored.
func (s *Store) ChannelMessageByID(channelID string, ids []string) (StoredChannelMessage, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, id := range ids {
		var m StoredChannelMessage
		err := s.queryRow(`SELECT cm.id, cm.channel_id, cm.channel_type, cm.sender_id, cm.sender_name, cm.direction, `+shownContent+`, cm.reply_to_id, cm.metadata, cm.created_at FROM channel_messages cm WHERE cm.channel_id = ? AND cm.id = ?`,
			channelID, id).Scan(&m.ID, &m.ChannelID, &m.ChannelType, &m.SenderID, &m.SenderName, &m.Direction, &m.Content, &m.ReplyToID, &m.Metadata, &m.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return StoredChannelMessage{}, false, fmt.Errorf("channel message by id: %w", err)
		}
		return m, true, nil
	}
	return StoredChannelMessage{}, false, nil
}

// MarkMessageID keeps a provider's bare message id taken, in no chat and with
// no words. A KARMAX from before ids named their account stores a message
// under that id and takes a taken one for a redelivery, so a downgrade does
// not answer twice what this one answered. Nothing here reads the mark.
func (s *Store) MarkMessageID(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`INSERT OR IGNORE INTO channel_messages (id, channel_id, channel_type, direction, content) VALUES (?, '', '', '', '')`, id)
	return err
}

// PruneMessageMarks removes the marks MarkMessageID made before a time.
func (s *Store) PruneMessageMarks(before time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.exec(`DELETE FROM channel_messages WHERE channel_id = '' AND channel_type = '' AND direction = '' AND content = '' AND created_at < ?`,
		before.UTC().Format("2006-01-02 15:04:05"))
	return err
}

// ChannelMessageExists reports whether a message with this id was stored
// after a moment.
func (s *Store) ChannelMessageExists(id string, since time.Time) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n int
	err := s.queryRow(`SELECT COUNT(*) FROM channel_messages WHERE id = ? AND channel_id <> '' AND created_at > ?`,
		id, since.UTC().Format("2006-01-02 15:04:05")).Scan(&n)
	return n > 0, err
}

// claimLike is the pattern of a value that carries a claim id. Claim ids are
// hex, so they hold no pattern characters.
func claimLike(claim string) string { return `%"Claim":"` + claim + `"%` }

// KVReplaceIf overwrites a key only while it still holds the given claim,
// checked in the same statement, and reports whether it did. A claim another
// process has taken over is left alone.
func (s *Store) KVReplaceIf(group, key, claim, value string, ttl time.Duration) (bool, error) {
	if claim == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var expires any
	if ttl > 0 {
		expires = claimEnd(ttl)
	}
	res, err := s.exec(`UPDATE kv_memory SET value = ?, expires_at = ?, updated_at = datetime('now')
WHERE grp = ? AND key = ? AND value LIKE ?`, value, expires, group, key, claimLike(claim))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// KVDeleteIf deletes a key only while it still holds the given claim, checked
// in the same statement.
func (s *Store) KVDeleteIf(group, key, claim string) (bool, error) {
	if claim == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.exec(`DELETE FROM kv_memory WHERE grp = ? AND key = ? AND value LIKE ?`, group, key, claimLike(claim))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

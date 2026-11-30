package store

// Contact is one entry of the phone's contact directory (synced from the app),
// used to resolve WhatsApp numbers to the operator's saved names.
type Contact struct {
	Phone string `json:"phone"` // normalized digits
	Name  string `json:"name"`
}

// Contact sources: a name the operator gave (the app with the full token, or
// anything other than a paired phone) and a name a paired phone sent.
const (
	ContactFromOperator = "operator"
	ContactFromDevice   = "device"
)

// DeviceNameMarker follows a contact name a paired phone supplied, wherever
// LookupContactName hands it out.
const DeviceNameMarker = " (name from the phone's contacts)"

// maxContactName bounds a contact name: one line, no control characters.
const maxContactName = 80

// UpsertContacts inserts/updates contacts as the operator's and returns how
// many were written.
func (s *Store) UpsertContacts(cs []Contact) (int, error) {
	return s.upsertContacts(cs, ContactFromOperator)
}

// UpsertDeviceContacts is UpsertContacts for names a paired phone sent. They
// are marked as the phone's and never overwrite a name from anywhere else:
// a phone can name a number KARMAX has no name for, or rename one it named
// itself, and that is all.
func (s *Store) UpsertDeviceContacts(cs []Contact) (int, error) {
	return s.upsertContacts(cs, ContactFromDevice)
}

func (s *Store) upsertContacts(cs []Contact, source string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.begin()
	if err != nil {
		return 0, err
	}
	// A device's names go in only where there is no name, or where the
	// name is a device's too: an insert that skips an existing phone, then
	// an update restricted to device rows (portable across the backends,
	// which do not all take a WHERE on an upsert).
	q := `INSERT INTO contacts (phone, name, source) VALUES (?, ?, ?)
		ON CONFLICT(phone) DO UPDATE SET name=excluded.name, source=excluded.source, updated_at=datetime('now')`
	if source == ContactFromDevice {
		q = `INSERT INTO contacts (phone, name, source) VALUES (?, ?, ?) ON CONFLICT(phone) DO NOTHING`
	}
	stmt, err := tx.Prepare(q)
	if err != nil {
		tx.Rollback()
		return 0, err
	}
	defer stmt.Close()
	var upd *Stmt
	if source == ContactFromDevice {
		upd, err = tx.Prepare(`UPDATE contacts SET name = ?, updated_at = datetime('now') WHERE phone = ? AND source = 'device'`)
		if err != nil {
			tx.Rollback()
			return 0, err
		}
		defer upd.Close()
	}
	n := 0
	for _, c := range cs {
		c.Name = SanitizeName(c.Name, maxContactName)
		if c.Phone == "" || c.Name == "" {
			continue
		}
		if _, err := stmt.Exec(c.Phone, c.Name, source); err != nil {
			tx.Rollback()
			return 0, err
		}
		if upd != nil {
			if _, err := upd.Exec(c.Name, c.Phone); err != nil {
				tx.Rollback()
				return 0, err
			}
		}
		n++
	}
	return n, tx.Commit()
}

// LookupContactName resolves a phone number (digits) to a saved name. It tries
// an exact match, then a last-10-digits suffix match to tolerate country-code
// differences (e.g. WhatsApp "12025550123" vs a contact saved as "2025550123").
func (s *Store) LookupContactName(phone string) string {
	if phone == "" {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var name, source string
	_ = s.queryRow(`SELECT name, source FROM contacts WHERE phone = ? LIMIT 1`, phone).Scan(&name, &source)
	if name == "" && len(phone) >= 10 {
		suffix := phone[len(phone)-10:]
		_ = s.queryRow(`SELECT name, source FROM contacts WHERE phone LIKE ? LIMIT 1`, "%"+suffix).Scan(&name, &source)
	}
	if name != "" && source == ContactFromDevice {
		// Whoever sees this name — the agent, a WhatsApp sender line — sees
		// that a paired phone supplied it, not KARMAX's own knowledge.
		name += DeviceNameMarker
	}
	return name
}

// CountContacts returns how many contacts are synced.
func (s *Store) CountContacts() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n int
	_ = s.queryRow(`SELECT COUNT(*) FROM contacts`).Scan(&n)
	return n
}

// ContactNames returns every saved contact name.
//
// Used to build the list of people a public post may not name. The address book
// is the honest source for that: it is who is actually in this person's life,
// which no general-purpose list of names could know.
func (s *Store) ContactNames() ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.query(`SELECT name FROM contacts WHERE name != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

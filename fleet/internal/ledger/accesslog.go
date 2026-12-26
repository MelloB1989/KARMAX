package ledger

import "slices"

// AccessEvents are the details of a kind's last events, oldest first: of one
// login, however many others' came after them, or of all.
func (db *DB) AccessEvents(kind, login string, limit int) ([]string, error) {
	rows, err := db.sql.Query(`SELECT detail FROM events WHERE kind=? AND (?='' OR json_valid(detail) AND lower(json_extract(detail,'$.login'))=lower(?))
		ORDER BY id DESC LIMIT ?`, kind, login, login, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

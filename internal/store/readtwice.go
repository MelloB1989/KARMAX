package store

import "time"

// readPause is what ReadTwice waits between its two tries.
const readPause = 50 * time.Millisecond

// ReadTwice is a read tried once more when it failed. It is for a record whose
// reader must say that nobody can tell when it cannot be read, which a moment's
// trouble is no reason for.
func ReadTwice[T any](read func() (T, error)) (T, error) {
	out, err := read()
	if err != nil {
		time.Sleep(readPause)
		out, err = read()
	}
	return out, err
}

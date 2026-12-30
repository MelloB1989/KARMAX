package lan

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// ErrKeyTaken is Give's error for a key another device holds.
var ErrKeyTaken = errors.New("this key is given in for another device")

// provedEvery is how often a device's proof is written at most.
const provedEvery = time.Minute

// Device is a device's key, given in over Tailscale, and its last proof.
type Device struct {
	ID     string    `json:"device"` // Tailscale's stable device id
	Login  string    `json:"login"`  // the person it belonged to when the key was given
	Node   string    `json:"node"`   // its tailnet name, shown only
	Key    string    `json:"key"`    // hex SHA-256 of its SPKI
	SPKI   []byte    `json:"spki"`
	Given  time.Time `json:"given"`
	Proved time.Time `json:"proved"` // last time Tailscale said this device is still there, untagged, this login's
}

// storeFile is the store's file.
type storeFile struct {
	Version int      `json:"version"`
	Devices []Device `json:"devices"`
}

// Store is the device keys given in, kept in a JSON file. It is safe for
// concurrent use.
type Store struct {
	path string

	mu      sync.Mutex
	devs    map[string]Device    // by device id
	keys    map[string]string    // device id by key id
	written map[string]time.Time // the proof last written, by device id
}

// OpenStore reads the store kept at path; a missing file is an empty store,
// written at the first change. A file others may read or write is refused.
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, devs: map[string]Device{}, keys: map[string]string{}, written: map[string]time.Time{}}
	err := checkFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f storeFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, d := range f.Devices {
		if err := d.check(); err != nil {
			return nil, fmt.Errorf("%s: device %q: %w", path, d.ID, err)
		}
		if _, dup := s.devs[d.ID]; dup {
			return nil, fmt.Errorf("%s: device %q is there twice", path, d.ID)
		}
		if _, dup := s.keys[d.Key]; dup {
			return nil, fmt.Errorf("%s: device %q: %w", path, d.ID, ErrKeyTaken)
		}
		s.devs[d.ID], s.keys[d.Key] = d, d.ID
		s.written[d.ID] = d.Proved
	}
	return s, nil
}

// check tells whether d has an id and a P-256 key whose id is d.Key.
func (d *Device) check() error {
	if strings.TrimSpace(d.ID) == "" {
		return errors.New("no device id")
	}
	pub, err := x509.ParsePKIXPublicKey(d.SPKI)
	if err != nil || !isP256(pub) {
		return errors.New("not a P-256 key")
	}
	id, err := KeyID(pub)
	if err != nil {
		return err
	}
	if d.Key != id {
		return errors.New("the key's id is not its key's")
	}
	return nil
}

// Give keeps d's key, in place of the key d.ID held before. A key another
// device holds is ErrKeyTaken. An empty d.Key is filled in from d.SPKI.
func (s *Store) Give(d Device) error {
	d.SPKI = slices.Clone(d.SPKI)
	if d.Key == "" {
		if pub, err := x509.ParsePKIXPublicKey(d.SPKI); err == nil {
			d.Key, _ = KeyID(pub)
		}
	}
	if err := d.check(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if other, ok := s.keys[d.Key]; ok && other != d.ID {
		return ErrKeyTaken
	}
	old, had := s.devs[d.ID]
	oldWritten, hadWritten := s.written[d.ID]
	if had {
		delete(s.keys, old.Key)
	}
	s.devs[d.ID], s.keys[d.Key], s.written[d.ID] = d, d.ID, d.Proved
	if err := s.save(); err != nil {
		delete(s.keys, d.Key)
		delete(s.devs, d.ID)
		delete(s.written, d.ID)
		if had {
			s.devs[d.ID], s.keys[old.Key] = old, d.ID
		}
		if hadWritten {
			s.written[d.ID] = oldWritten
		}
		return err
	}
	return nil
}

// Drop forgets device's key. A device with none is no error.
func (s *Store) Drop(device string) error { return s.drop(device, "") }

// drop forgets device's key, only when it is key if key is not empty.
func (s *Store) drop(device, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devs[device]
	if !ok || (key != "" && d.Key != key) {
		return nil
	}
	w, hadW := s.written[device]
	delete(s.devs, device)
	delete(s.keys, d.Key)
	delete(s.written, device)
	if err := s.save(); err != nil {
		s.devs[device], s.keys[d.Key] = d, device
		if hadW {
			s.written[device] = w
		}
		return err
	}
	return nil
}

// ByKey is the device whose key's id is id.
func (s *Store) ByKey(id string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dev, ok := s.keys[id]
	if !ok {
		return Device{}, false
	}
	return s.devs[dev].clone(), true
}

// Get is device's key.
func (s *Store) Get(device string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devs[device]
	return d.clone(), ok
}

// Proved records that Tailscale vouched for device at at. It is written to
// the file at the first proof and then at most once a minute; a device with
// no key is no error.
func (s *Store) Proved(device string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devs[device]
	future := d.Proved.After(at.Add(clockSlack)) // written by a clock that was ahead: replaced
	if !ok || !at.After(d.Proved) && !future {
		return nil
	}
	d.Proved = at
	if future {
		delete(s.written, device) // written at once
	}
	s.devs[device] = d
	if w := s.written[device]; !w.IsZero() && at.Sub(w) < provedEvery {
		return nil
	}
	if err := s.save(); err != nil {
		return err
	}
	s.written[device] = at
	return nil
}

// All is every device's key, by device id.
func (s *Store) All() []Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.all()
}

func (s *Store) all() []Device {
	out := make([]Device, 0, len(s.devs))
	for _, d := range s.devs {
		out = append(out, d.clone())
	}
	slices.SortFunc(out, func(a, b Device) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// save writes the store to its file; s.mu is held.
func (s *Store) save() error {
	b, err := json.MarshalIndent(storeFile{Version: 1, Devices: s.all()}, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.path, append(b, '\n'))
}

// clone is d with its own copy of SPKI.
func (d Device) clone() Device {
	d.SPKI = slices.Clone(d.SPKI)
	return d
}

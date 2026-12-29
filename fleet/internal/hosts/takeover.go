package hosts

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// LegacyTokenFile is the single token the migration reads (tests repoint it).
var LegacyTokenFile = OperatorTokenFile

// MigrateSingleFiles copies, once, the files an older fleetctl kept for every
// fleet to the one they were for: the saved server's, else the only one.
// Whose they are is decided the first time and never again. The token is then
// set aside, off a fleet host: nothing else may send it.
func MigrateSingleFiles() error {
	defer LockFleets()()
	dir, err := ConfigDir()
	if err != nil {
		return err
	}
	mark := filepath.Join(dir, "fleet-legacy") // not under fleets/, whose names are tailnets'
	b, err := os.ReadFile(mark)
	if errors.Is(err, os.ErrNotExist) {
		owner := SavedServer()
		if all := LoadFleets(); owner == "" && len(all) == 1 {
			owner = all[0].URL
		}
		if err := os.MkdirAll(filepath.Dir(mark), 0o700); err != nil {
			return err
		}
		b = []byte(owner + "\n")
		err = WriteWhole(mark, b, 0o600)
	}
	if err != nil {
		return err
	}
	owner, rest, _ := strings.Cut(string(b), "\n")
	if owner == "" || strings.TrimSpace(rest) == "applied" {
		return nil
	}
	f, ok := FleetWithURL(owner)
	if !ok {
		return nil
	}
	to, err := FleetDir(f.Tailnet)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for _, n := range []string{DeskUIFile, FilesUIFile} {
		if b, err := os.ReadFile(filepath.Join(dir, n)); err == nil {
			if err := writeNew(filepath.Join(to, n), b); err != nil {
				return err
			}
		}
	}
	tok, err := ReadOperatorToken(LegacyTokenFile())
	if err == nil && tok != "" {
		if err := writeNew(filepath.Join(to, TokenFile), []byte(tok+"\n")); err != nil {
			return err
		}
	}
	if err := WriteWhole(mark, []byte(owner+"\napplied\n"), 0o600); err != nil {
		return err
	}
	if host, herr := HasFleetYAML(); tok == "" || host || herr != nil {
		return nil
	}
	aside := LegacyTokenFile() + ".migrated"
	if _, err := os.Lstat(aside); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(LegacyTokenFile(), aside)
}

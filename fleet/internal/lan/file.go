// Package lan is fleetd's local network: its key and certificate, the check
// of the address it listens on, the device keys given in over Tailscale, the
// rule that keeps a device's proof fresh, and a listener that bounds TLS
// handshakes.
package lan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// checkFile refuses a file at path that is not a regular file, that others
// may read or write, or (on unix) that another user owns. A missing file
// gives an error that matches os.ErrNotExist.
func checkFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return checkPrivate(path, fi)
}

// writeAtomic writes data to path through a temporary file, made 0600 in
// the same folder, that is then renamed over it.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

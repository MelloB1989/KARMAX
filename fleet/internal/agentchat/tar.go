package agentchat

import (
	"archive/tar"
	"io"
)

// oneFile writes a file as a tar of its own; others may follow it (tar -i).
func oneFile(w io.Writer, name, text string) error {
	t := tar.NewWriter(w)
	if err := t.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(text))}); err != nil {
		return err
	}
	if _, err := io.WriteString(t, text); err != nil {
		return err
	}
	return t.Close()
}

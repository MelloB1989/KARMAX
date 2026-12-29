package devpods

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// A chat's folder has the backup, and beside it which one that is.
const (
	backupFile = "backup.tar.gz"
	backupMark = "backup.json"
	backupNew  = ".new-" // and more: one that is being written

	keepBackup = 30 * 24 * time.Hour
)

// BackupUntil is when the backup of a chat in dir (Options.Dir) will be removed,
// 30 days after it was saved or the chat was last opened here; zero for none.
func BackupUntil(dir, chat string) time.Time {
	if !chatID.MatchString(chat) {
		return time.Time{}
	}
	i, err := os.Lstat(filepath.Join(dir, chat, backupFile))
	if err != nil || !i.Mode().IsRegular() {
		return time.Time{}
	}
	return i.ModTime().Add(keepBackup)
}

// renew begins the 30 days of a chat's backup anew.
func renew(dir, chat string, now time.Time) {
	if !BackupUntil(dir, chat).IsZero() {
		_ = os.Chtimes(filepath.Join(dir, chat, backupFile), now, now)
	}
}

// sweep removes the backups in dir that are older than 30 days, but the one of
// the chat that is being opened. It touches nothing but what this package wrote.
func sweep(dir, but string, now time.Time) {
	chats, _ := os.ReadDir(dir)
	for _, c := range chats {
		if !c.IsDir() || !chatID.MatchString(c.Name()) || c.Name() == but { // a link is no folder
			continue
		}
		in := filepath.Join(dir, c.Name())
		files, _ := os.ReadDir(in)
		old := func(f os.DirEntry) bool {
			i, err := f.Info()
			return err == nil && i.Mode().IsRegular() && now.Sub(i.ModTime()) > keepBackup
		}
		// The mark goes with its backup.
		gone := !slices.ContainsFunc(files, func(f os.DirEntry) bool { return f.Name() == backupFile && !old(f) })
		for _, f := range files {
			own := gone && (f.Name() == backupFile || f.Name() == backupMark) || strings.HasPrefix(f.Name(), backupNew)
			if own && old(f) {
				os.Remove(filepath.Join(in, f.Name()))
			}
		}
		if len(files) > 0 {
			os.Remove(in) // only if nothing is left in it
		}
	}
}

// mark names the backup in the file. SHA is the file's own hash: two programs
// may save at one moment, and then a mark must not stand for the other's file.
type mark struct {
	Sum string `json:"sum"` // fleetd's
	SHA string `json:"sha256"`
}

func (h *Chat) dir() string { return filepath.Join(h.opt.Dir, h.id) }

// saved says whether there is a backup here, and its sum if that is known. The caller is in the gate saving.
func (h *Chat) saved() (sum string, ok bool) {
	f, err := os.Open(filepath.Join(h.dir(), backupFile))
	if err != nil {
		return "", false
	}
	defer f.Close()
	var m mark
	b, err := os.ReadFile(filepath.Join(h.dir(), backupMark))
	if err != nil || json.Unmarshal(b, &m) != nil {
		return "", true
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil || hex.EncodeToString(hash.Sum(nil)) != m.SHA {
		return "", true
	}
	return m.Sum, true
}

// save fetches a backup that the stream spoke of.
func (h *Chat) save(ctx context.Context, b Backup) {
	if h.saving.enter(ctx) != nil {
		return
	}
	defer h.saving.leave()
	var err error
	for n := range 6 {
		if err = h.fetch(ctx, b); !again(err) {
			break
		}
		if pause(ctx, n) != nil {
			return
		}
	}
	// 409: a turn runs again, and after it comes the next one.
	if err != nil && ctx.Err() == nil && !is(err, http.StatusConflict) {
		h.tell(EventProblem, Problem{"the backup of this chat could not be saved: " + err.Error()})
	}
}

func (h *Chat) fetch(ctx context.Context, b Backup) error {
	have, _ := h.saved()
	if have != "" && have == b.Sum {
		return nil
	}
	ctx, touch, cancel := h.c.stall(ctx)
	defer cancel()
	header := map[string]string{}
	if have != "" {
		header["If-None-Match"] = `"` + have + `"`
	}
	res, err := h.c.request(ctx, "GET", h.path(PathBackup), nil, 0, header)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotModified {
		return nil
	}
	sum := strings.Trim(strings.TrimPrefix(res.Header.Get("ETag"), "W/"), `"`)
	if sum == "" {
		return &StatusError{Code: res.StatusCode, Message: "the backup came without its sum"}
	}
	hash := sha256.New()
	body := io.TeeReader(touching{res.Body, touch}, hash)
	if err := writeFile(h.dir(), backupFile, body); err != nil {
		return err
	}
	m, err := json.Marshal(mark{Sum: sum, SHA: hex.EncodeToString(hash.Sum(nil))})
	if err != nil {
		return err
	}
	return writeFile(h.dir(), backupMark, strings.NewReader(string(m)))
}

// writeFile puts a whole file in place of the old one, or leaves the old one as it is.
func writeFile(dir, name string, from io.Reader) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, backupNew+"*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // nothing is there once it is renamed
	n, err := io.Copy(f, io.LimitReader(from, MostBackup+1))
	if err == nil && n > MostBackup {
		err = &StatusError{Code: http.StatusRequestEntityTooLarge, Message: "the backup is larger than 200 MB"}
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, name))
}

// Resume makes a new devpod from the backup that is here when the chat's is
// gone, and does nothing when it is not. Send does it by itself. When the
// newest backup is not the one here it is ErrOlderBackup, unless older says to
// take what there is: the work since then is lost.
func (h *Chat) Resume(ctx context.Context, older bool) error {
	h.resuming.Lock()
	defer h.resuming.Unlock()
	for n := 0; ; n++ {
		var s Session
		if err := until(ctx, func() (err error) { s, err = h.Session(ctx); return err }); err != nil {
			return err
		}
		if s.Devpod == nil {
			return ErrNoDevpod
		}
		if s.Status == "ended" {
			return ErrEnded
		}
		if s.Devpod.State != Lost {
			return nil
		}
		err := h.restore(ctx, s.Devpod.Backup, older)
		// 409: another client of the person's was first, which the state shows.
		if err == nil || !again(err) && !(is(err, http.StatusConflict) && n < 3) {
			return err
		}
		if pause(ctx, n) != nil {
			return err
		}
	}
}

func (h *Chat) restore(ctx context.Context, newest string, older bool) error {
	if err := h.saving.enter(ctx); err != nil {
		return err
	}
	defer h.saving.leave()
	if h.opt.Dir == "" {
		return here{ErrNoBackup}
	}
	sum, ok := h.saved()
	if !ok {
		return here{ErrNoBackup}
	}
	if newest != "" && sum != newest && !older {
		return here{ErrOlderBackup}
	}
	f, err := os.Open(filepath.Join(h.dir(), backupFile))
	if err != nil {
		return here{err}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return here{err}
	}
	ctx, touch, cancel := h.c.stall(ctx)
	defer cancel()
	res, err := h.c.request(ctx, "PUT", h.path(PathBackup), touching{f, touch}, info.Size(), map[string]string{"Content-Type": "application/gzip"})
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// here is an error of this machine's, which no second try changes.
type here struct{ error }

func (e here) Unwrap() error { return e.error }

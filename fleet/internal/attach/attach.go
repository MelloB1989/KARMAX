// Package attach is the files that people attach to what they write to a
// session: kept in a store (S3), laid down where the session that gets the
// message can read them, and taken away there when it closes. The store keeps
// them: nothing here deletes an object.
package attach

import (
	"archive/tar"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const (
	putFor    = 15 * time.Minute // a signed PUT is good for
	getFor    = 5 * time.Minute  // a signed GET
	unsent    = 24 * time.Hour   // a file that goes with no message is given up after
	sweepAt   = time.Minute      // how often what is over is looked for
	sweepMost = 30 * time.Second // for one session's folder
	mostOpen  = 100              // files of one login that are announced and not sent
	alertGap  = time.Hour        // between two alerts of a store that comes and goes
)

// The errors a caller is told; each has its status in the API.
var (
	ErrTooLarge  = errors.New("the file is too large")
	ErrType      = errors.New("files of this type are not taken")
	ErrBad       = errors.New("not a file that can be attached")
	ErrNotThere  = errors.New("the file is not uploaded yet")
	ErrDiffers   = errors.New("what was uploaded is not the file that was announced: attach it again")
	ErrStore     = errors.New("the file store cannot be reached now: nothing is lost, try again")
	ErrNotLaid   = errors.New("the file could not be laid down for the session: nothing is lost, try again")
	ErrMany      = errors.New("too many files")
	ErrFull      = errors.New("the session has as many files as it may have")
	ErrDisk      = errors.New("there is too little room on the disk for the file: nothing is lost, try again later")
	ErrElsewhere = errors.New("the file belongs to another chat")
)

// The kinds of what files go to.
const (
	KindDesk  = "desk"  // a session on fleetd's host
	KindAgent = "agent" // an agent's slot, at a task
	KindChat  = "chat"  // a chat with an agent, which lays its own files (internal/agentchat)
)

// At is what a file belongs to. Of tells apart what has had the same id.
type At struct {
	Chat, Of, Kind string
	User           string // of a session of the desk: its OS user, "" for fleetd's own
	Task           string // of an agent's slot
}

// Shell runs a script with args as $1…, as whoever runs the session.
type Shell func(ctx context.Context, stdin io.Reader, script string, args ...string) ([]byte, error)

// Conf is what may be attached.
type Conf struct {
	Prefix string
	Limits fleetapi.FileLimits
	// MaxSession is how many bytes lie in one session's folder at most.
	MaxSession int64
}

// TimeFor is how long the files of a message may take on their way: at least 1 MB a second.
func TimeFor(sizes ...int64) (d time.Duration) {
	for _, n := range sizes {
		d += 2*time.Minute + time.Duration(n>>20)*time.Second
	}
	return d
}

// Manager is the files of one fleetd.
type Manager struct {
	DB    *ledger.DB
	Store Store
	Conf  Conf
	Log   func(format string, args ...any)
	Now   func() time.Time
	// URL is where a session on this host reaches fleetd.
	URL string
	// Desk runs a script as a session's OS user, Agent as a slot's in its container.
	Desk  func(user string) Shell
	Agent func(slot string) Shell
	// Over says that what files were laid for is closed; an error is not known now.
	// stopped is a session that is still there and does not run.
	Over func(ctx context.Context, p ledger.FilePlace) (over, stopped bool, err error)
	// Free is the bytes free where fleetd spools a file, -1 when not known; nil asks nobody.
	Free func() int64
	// Alert tells the operator.
	Alert func(text string)

	mu      sync.Mutex
	laying  map[string]chan struct{} // chat → one delivery at a time
	failing bool                     // the store, when last asked
	alerted time.Time
	told    map[string]bool // places whose removal failed, and was logged
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Limits are what a client is told.
func (m *Manager) Limits() *fleetapi.FileLimits { l := m.Conf.Limits; return &l }

// store notes how the store answered. A failure is the operator's to know
// once, and in plain words the caller's each time.
func (m *Manager) store(what string, err error) error {
	if err == nil || errors.Is(err, ErrMissing) {
		m.mu.Lock()
		m.failing = false
		m.mu.Unlock()
		return err
	}
	if errors.Is(err, context.Canceled) {
		return ErrStore // the caller went away: it says nothing of the store
	}
	m.Log("files: %s: %v", what, err)
	m.mu.Lock()
	tell := !m.failing && (m.alerted.IsZero() || m.now().Sub(m.alerted) >= alertGap)
	m.failing = true
	if tell {
		m.alerted = m.now()
	}
	m.mu.Unlock()
	if tell && m.Alert != nil {
		why := "it does not answer as it should"
		if errors.Is(err, ErrLogin) {
			why = "it refuses fleetd's login, or the command for it gave none"
		}
		m.Alert("The store of attached files (fleet.yaml files.store) cannot be used: " + why + ". Nobody can attach or open a file until it can. fleetd's log says more; you are told once.")
	}
	return ErrStore
}

var sha = regexp.MustCompile(`^[0-9a-f]{64}$`)

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// New announces a file of owner's for at, and signs its upload.
func (m *Manager) New(ctx context.Context, owner string, at At, in fleetapi.FileNew) (fleetapi.AttachPut, error) {
	typ := CleanType(in.Type)
	sum := strings.ToLower(in.SHA256)
	switch {
	case in.Size > m.Conf.Limits.MaxBytes:
		return fleetapi.AttachPut{}, fmt.Errorf("%w: at most %d bytes", ErrTooLarge, m.Conf.Limits.MaxBytes)
	case in.Size == 0:
		return fleetapi.AttachPut{}, fmt.Errorf("%w: it is empty", ErrBad)
	case in.Size < 0:
		return fleetapi.AttachPut{}, fmt.Errorf("%w: size: want its bytes", ErrBad)
	case typ == "":
		return fleetapi.AttachPut{}, fmt.Errorf("%w: type: want a media type, as image/png", ErrBad)
	case !TypeAllowed(m.Conf.Limits.Types, typ):
		return fleetapi.AttachPut{}, fmt.Errorf("%w (%s)", ErrType, typ)
	case !sha.MatchString(sum):
		return fleetapi.AttachPut{}, fmt.Errorf("%w: sha256: want its 64 hex digits", ErrBad)
	}
	if n, err := m.DB.OpenFiles(owner); err != nil {
		return fleetapi.AttachPut{}, err
	} else if n >= mostOpen {
		return fleetapi.AttachPut{}, fmt.Errorf("%w: %d of yours are uploaded or begun, and sent with no message", ErrMany, n)
	}
	now := m.now().UTC()
	f := ledger.File{ID: "f-" + random(16), Owner: owner, Chat: at.Chat, Of: at.Of, Name: CleanName(in.Name), Size: in.Size, Type: typ, SHA256: sum,
		State: ledger.FileNew, At: now}
	// The folder is a random id of its own: who sees a key learns no file's id.
	f.Key = strings.TrimPrefix(path.Join(m.Conf.Prefix, now.Format("2006/01"), random(16), FileName(Without(f.Name, owner))), "/") // a signed address shows it to all who may open the file
	put, err := m.Store.SignPut(ctx, f.Key, Object{Size: f.Size, Type: f.Type, SHA256: f.SHA256}, putFor)
	if err != nil {
		return fleetapi.AttachPut{}, m.store("signing an upload", err)
	}
	if err := m.DB.AddFile(f); err != nil {
		return fleetapi.AttachPut{}, err
	}
	return fleetapi.AttachPut{ID: f.ID, Put: request(put)}, nil
}

func request(s Signed) fleetapi.FileRequest {
	return fleetapi.FileRequest{URL: s.URL, Headers: s.Headers, Expires: s.Expires}
}

// Done looks whether the store has a file as it was announced.
func (m *Manager) Done(ctx context.Context, f ledger.File) (fleetapi.ChatFile, error) {
	if f.State == ledger.FileReady {
		return Facts(f, true), nil
	}
	o, err := m.Store.Head(ctx, f.Key)
	if err = m.store("looking for an upload", err); errors.Is(err, ErrMissing) {
		return fleetapi.ChatFile{}, ErrNotThere
	} else if err != nil {
		return fleetapi.ChatFile{}, err
	}
	if o.Size != f.Size || o.SHA256 != "" && o.SHA256 != f.SHA256 {
		return fleetapi.ChatFile{}, ErrDiffers
	}
	if o.SHA256 == "" { // a store that keeps no checksums: its bytes are read
		t, err := m.Fetch(ctx, f)
		if err != nil {
			return fleetapi.ChatFile{}, err
		}
		t.Close()
	}
	if err := m.DB.FileIsReady(f.ID); err != nil {
		return fleetapi.ChatFile{}, err
	}
	f.State = ledger.FileReady
	return Facts(f, true), nil
}

// Facts are what a message says of a file, and with state PathFiles too.
func Facts(f ledger.File, state bool) fleetapi.ChatFile {
	out := fleetapi.ChatFile{ID: f.ID, Name: f.Name, Size: f.Size, Type: f.Type}
	if state {
		out.State = f.State
	}
	return out
}

// Info is a file as PathFiles has it.
func Info(f ledger.File) fleetapi.AttachInfo {
	return fleetapi.AttachInfo{ChatFile: Facts(f, true), SHA256: f.SHA256, Chat: f.Chat, Owner: f.Owner, Time: f.At, Sent: f.Sent}
}

// Open signs a download.
func (m *Manager) Open(ctx context.Context, f ledger.File) (fleetapi.AttachGet, error) {
	if f.State != ledger.FileReady {
		return fleetapi.AttachGet{}, ErrNotThere
	}
	get, err := m.Store.SignGet(ctx, f.Key, f.Name, f.Type, getFor)
	if err != nil {
		return fleetapi.AttachGet{}, m.store("signing a download", err)
	}
	return fleetapi.AttachGet{AttachInfo: Info(f), Get: request(get)}, nil
}

// Take is the files of a message that owner writes to at, each once.
func (m *Manager) Take(owner string, at At, ids []string) (out []ledger.File, err error) {
	var each []string
	for _, id := range ids {
		if !slices.Contains(each, id) {
			each = append(each, id)
		}
		if len(each) > m.Conf.Limits.MaxPerMessage {
			return nil, fmt.Errorf("%w: at most %d go with one message", ErrMany, m.Conf.Limits.MaxPerMessage)
		}
	}
	for _, id := range each {
		f, err := m.DB.File(id)
		switch {
		case err != nil:
			return nil, err
		case f.State == ledger.FileGone:
			return nil, ledger.ErrNoFile
		case !strings.EqualFold(f.Owner, owner) || f.Chat != "" && (f.Chat != at.Chat || f.Of != at.Of):
			return nil, ErrElsewhere
		case f.State != ledger.FileReady:
			return nil, ErrNotThere
		}
		out = append(out, f)
	}
	return out, nil
}

// Sending binds files to the chat whose message is about to go. back undoes
// it, for a message that did not.
func (m *Manager) Sending(at At, files []ledger.File) (back func(), err error) {
	var done []ledger.File
	back = func() {
		for _, f := range done {
			if err := m.DB.UnsendFile(f); err != nil {
				m.Log("files: %s did not go to %s, and the ledger says it did: %v", f.ID, at.Chat, err)
			}
		}
	}
	for _, f := range files {
		if f.Sent {
			continue
		}
		if err := m.DB.SendFile(f.ID, at.Chat, at.Of); err != nil {
			back()
			return nil, err
		}
		done = append(done, f)
	}
	return back, nil
}

// Spool is a file's bytes on fleetd's own disk, checked. It has no name there
// any more: a fleetd that is killed leaves nothing of it.
type Spool struct{ *os.File }

// Fetch brings a file from the store, whole and as it was announced.
func (m *Manager) Fetch(ctx context.Context, f ledger.File) (s Spool, err error) {
	ctx, cancel := context.WithTimeout(ctx, TimeFor(f.Size))
	defer cancel()
	if m.Free != nil {
		if free := m.Free(); free >= 0 && free < f.Size+keepFree {
			m.Log("files: %s is not fetched: fleetd's own disk has %d MB free", f.ID, free>>20)
			return s, ErrDisk
		}
	}
	body, err := m.Store.Get(ctx, f.Key)
	if errors.Is(err, ErrMissing) { // it was there when it was uploaded
		err = fmt.Errorf("the store has no %s any more, or does not let fleetd read it: %w", f.ID, errGoneThere)
	}
	if err = m.store("fetching a file", err); err != nil {
		return s, err
	}
	defer body.Close()
	t, err := os.CreateTemp("", "fleet-file-*")
	if err != nil {
		return s, err
	}
	s = Spool{t}
	if err := os.Remove(t.Name()); err != nil { // where an open file can lose its name
		return s, errors.Join(err, s.Close())
	}
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(t, sum), io.LimitReader(body, f.Size+1))
	switch {
	case err != nil:
		err = m.store("fetching a file", err)
	case n != f.Size || hex.EncodeToString(sum.Sum(nil)) != f.SHA256:
		err = ErrDiffers
	default:
		err = image(t, f)
	}
	if err == nil {
		_, err = t.Seek(0, io.SeekStart)
	}
	if err != nil {
		s.Close()
		return Spool{}, err
	}
	return s, nil
}

var errGoneThere = errors.New("an object is missing")

// image refuses an image that is none: Claude Code would send it to the model
// as one, which refuses it from then on in every turn of that session.
func image(t *os.File, f ledger.File) error {
	switch strings.ToLower(path.Ext(FileName(f.Name))) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
	default:
		return nil
	}
	head := make([]byte, 512)
	n, err := t.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return err
	}
	switch http.DetectContentType(head[:n]) {
	case "image/png", "image/jpeg", "image/gif", "image/webp": // all that the model takes
		return nil
	}
	return fmt.Errorf("%w: %s is no PNG, JPEG, GIF or WebP image, though its name says so", ErrBad, f.Name)
}

// Tar is one file as a tar, under <id>/<name>; the reader is to be read to its end or closed.
func Tar(f ledger.File, from io.Reader, under string) io.ReadCloser {
	r, w := io.Pipe()
	go func() {
		t := tar.NewWriter(w)
		err := t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: path.Join(under, f.ID, FileName(f.Name)), Mode: 0o600, Size: f.Size, ModTime: f.At})
		if err == nil {
			_, err = io.Copy(t, from)
		}
		w.CloseWithError(errors.Join(err, t.Close()))
	}()
	return r
}

// keepFree is what is left free on a disk, in bytes.
const keepFree = 200 << 20

// Room is a part of a script that says whether $size KB more go into folder
// $d: it prints full when that is more than $most KB together, or disk when
// the disk would have too little left, and ends.
var Room = fmt.Sprintf(`used=$(du -sk "$d" | cut -f1)
[ $((${used:-0} + size)) -le "$most" ] || { echo full; exit 0; }
free=$(df -Pk "$d" | { read -r _; read -r _ _ _ a _; echo "$a"; })
[ "${free:-0}" -ge $((size + %d)) ] || { echo disk; exit 0; }
`, keepFree>>10)

// KB is a size for Room.
func KB(n int64) string { return strconv.FormatInt((n+1023)>>10, 10) }

// RoomErr is what a script with Room printed, as an error; nil when there was room.
func RoomErr(out []byte) error {
	switch strings.TrimSpace(string(out)) {
	case "full":
		return ErrFull
	case "disk":
		return ErrDisk
	}
	return nil
}

// layScript puts file $2, of $3 KB, from a tar into the session's folder $1,
// whole or not at all, when they are $4 KB at most together. The folder is in
// the ledger before it is made here. It prints other for a folder that is not
// the session's own any more.
var layScript = `umask 077
d=$1 id=$2 size=$3 most=$4
case $d in /tmp/fleet-files-*) ;; *) exit 1 ;; esac
[ -e "$d" ] || [ -L "$d" ] || mkdir -m 700 "$d" || exit 1
[ -d "$d" ] && [ ! -L "$d" ] && [ -O "$d" ] || { echo other; exit 0; }
rm -rf "$d"/.new.* "$d/$id"
` + Room + `n=$(mktemp -d "$d/.new.XXXXXX") || exit 1
trap 'rm -rf "$n"' EXIT
tar -xf - -C "$n" && mv "$n/$id" "$d/$id" || exit 1
echo laid
`

// keyScript keeps a desk session's key file, from stdin: a command line is everybody's to read.
const keyScript = `set -eu; umask 077
mkdir -p "$HOME/.fleet-files"; f="$HOME/.fleet-files/$1.json"
rm -f "$f.part"; cat > "$f.part"; mv -f "$f.part" "$f"
`

// clearScript removes a session's folder $1, and with $2 its key file. rm goes
// through no link; a folder that is another's, or a link now, is left alone.
const clearScript = `d=$1
case $d in /tmp/fleet-files-*) if [ -d "$d" ] && [ ! -L "$d" ] && [ -O "$d" ]; then rm -rf -- "$d" || exit 1; fi ;; esac
[ -z "$2" ] || rm -f "$HOME/.fleet-files/$2.json" "$HOME/.fleet-files/$2.json.part"
`

var (
	laidDir   = regexp.MustCompile(`^/tmp/fleet-files-[A-Za-z0-9]{12}$`)
	plainName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,200}$`)
)

func (m *Manager) shell(kind, user, chat string) Shell {
	if kind == KindAgent {
		return m.Agent(chat)
	}
	return m.Desk(user)
}

func (m *Manager) enter(ctx context.Context, chat string) (leave func(), err error) {
	m.mu.Lock()
	if m.laying == nil {
		m.laying = map[string]chan struct{}{}
	}
	c := m.laying[chat]
	if c == nil {
		c = make(chan struct{}, 1)
		m.laying[chat] = c
	}
	m.mu.Unlock()
	select {
	case c <- struct{}{}:
		return func() { <-c }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (m *Manager) placeOf(at At) (p ledger.FilePlace, there bool, err error) {
	all, err := m.DB.FilePlaces()
	for _, p := range all {
		if p.Chat == at.Chat && p.Of == at.Of {
			return p, true, err
		}
	}
	return ledger.FilePlace{Chat: at.Chat, Of: at.Of, Kind: at.Kind, User: at.User, Task: at.Task}, false, err
}

// Lay puts files where the session at reads them, and answers the message's
// text with what the session is told of them. An error is a message that must
// not be sent: nothing of it has reached the session.
func (m *Manager) Lay(ctx context.Context, at At, text string, files []ledger.File) (string, error) {
	if len(files) == 0 {
		return Note(text, nil, ""), nil
	}
	leave, err := m.enter(ctx, at.Chat)
	if err != nil {
		return "", err
	}
	defer leave()
	p, _, err := m.placeOf(at)
	if err != nil {
		return "", err
	}
	run := m.shell(at.Kind, at.User, at.Chat)
	if run == nil {
		return "", ErrNotLaid
	}
	var laid []Laid
	for _, f := range files {
		if err := m.lay(ctx, run, &p, f); err != nil {
			return "", err
		}
		laid = append(laid, Laid{Facts(f, false), path.Join(p.Dir, f.ID, FileName(f.Name))})
	}
	if at.Kind == KindDesk {
		if err := m.giveKey(ctx, run, &p); err != nil { // the files are there: only fetching them again is not
			m.Log("files: %s has no key to fetch files with: %v", at.Chat, err)
		}
	}
	return Note(text, laid, AgainSession), nil
}

// lay puts one file into the folder of p, a new one when p has none that is good.
func (m *Manager) lay(ctx context.Context, run Shell, p *ledger.FilePlace, f ledger.File) error {
	ctx, cancel := context.WithTimeout(ctx, 2*TimeFor(f.Size)) // to here, and from here
	defer cancel()
	s, err := m.Fetch(ctx, f)
	if err != nil {
		return err
	}
	defer s.Close()
	for range 3 {
		if p.Dir == "" {
			p.Dir = "/tmp/fleet-files-" + random(6)
			if err := m.DB.PutFilePlace(*p); err != nil {
				return err
			}
		}
		if _, err := s.Seek(0, io.SeekStart); err != nil {
			return err
		}
		in := Tar(f, s, "")
		out, err := run(ctx, in, layScript, p.Dir, f.ID, KB(f.Size), KB(m.Conf.MaxSession))
		in.Close()
		switch said := strings.TrimSpace(string(out)); {
		case err == nil && said == "laid":
			return nil
		case err == nil && said == "other":
			p.Dir = ""
			continue
		case err == nil && RoomErr(out) != nil:
			m.Log("files: %s for %s: %v", f.ID, p.Chat, RoomErr(out))
			return RoomErr(out)
		case err == nil:
			err = fmt.Errorf("it said %.80q", said)
		}
		m.Log("files: laying %s down for %s: %v", f.ID, p.Chat, err)
		return ErrNotLaid
	}
	return ErrNotLaid
}

// giveKey gives a session of the desk a new key, for `fleetctl files`.
func (m *Manager) giveKey(ctx context.Context, run Shell, p *ledger.FilePlace) error {
	if !plainName.MatchString(p.Chat) {
		return errors.New("its name is no file's name")
	}
	key := random(32)
	sum := sha256.Sum256([]byte(key))
	p.Key = hex.EncodeToString(sum[:])
	if err := m.DB.PutFilePlace(*p); err != nil {
		return err
	}
	b, err := json.Marshal(fleetapi.FileSession{URL: m.URL, Key: key})
	if err != nil {
		return err
	}
	_, err = run(ctx, bytes.NewReader(b), keyScript, p.Chat)
	return err
}

// Name lets the session at have files of other chats that its writer named,
// and may open.
func (m *Manager) Name(ctx context.Context, at At, files []ledger.File) {
	if len(files) == 0 {
		return
	}
	for _, f := range files {
		if err := m.DB.GrantFile(at.Chat, at.Of, f.ID); err != nil {
			m.Log("files: %v", err)
			return
		}
	}
	if at.Kind != KindDesk {
		return
	}
	leave, err := m.enter(ctx, at.Chat)
	if err != nil {
		return
	}
	defer leave()
	p, _, err := m.placeOf(at)
	if err == nil && p.Key == "" {
		err = m.giveKey(ctx, m.shell(at.Kind, at.User, at.Chat), &p)
	}
	if err != nil {
		m.Log("files: %s has no key to fetch files with: %v", at.Chat, err)
	}
}

// BySession is the session of the desk that a FileSessionHeader proves.
func (m *Manager) BySession(header string) (At, bool) {
	name, key, ok := strings.Cut(strings.TrimSpace(header), " ")
	if !ok || name == "" || key == "" {
		return At{}, false
	}
	sum := sha256.Sum256([]byte(key))
	want := hex.EncodeToString(sum[:])
	all, err := m.DB.FilePlaces()
	if err != nil {
		return At{}, false
	}
	for _, p := range all {
		if p.Chat == name && p.Kind == KindDesk && p.Key != "" && subtle.ConstantTimeCompare([]byte(p.Key), []byte(want)) == 1 {
			return At{Chat: p.Chat, Of: p.Of, Kind: p.Kind, User: p.User}, true
		}
	}
	return At{}, false
}

// Has says that the session at may have a file: its own, or one named to it.
func (m *Manager) Has(at At, f ledger.File) bool {
	if f.Chat == at.Chat && f.Of == at.Of {
		return true
	}
	ok, err := m.DB.FileGranted(at.Chat, at.Of, f.ID)
	return err == nil && ok
}

// Run gives up what was never sent, and removes the folders of sessions that
// are over: those that ended while fleetd was away too.
func (m *Manager) Run(ctx context.Context) {
	t := time.NewTicker(sweepAt)
	defer t.Stop()
	for {
		m.Sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sweep is one look of Run's.
func (m *Manager) Sweep(ctx context.Context) {
	if n, err := m.DB.DropUnsentFiles(m.now().Add(-unsent)); err != nil {
		m.Log("files: %v", err)
	} else if n > 0 {
		m.Log("files: %d were uploaded or begun a day ago and sent with no message: they are given up (the store keeps what it has)", n)
	}
	all, err := m.DB.FilePlaces()
	if err != nil {
		m.Log("files: %v", err)
		return
	}
	by := map[string][]ledger.FilePlace{} // one container or user that hangs holds up its own alone
	for _, p := range all {
		where := p.Kind + " " + p.User
		if p.Kind == KindAgent {
			box, _, _ := strings.Cut(p.Chat, ":")
			where = p.Kind + " " + box
		}
		by[where] = append(by[where], p)
	}
	var wg sync.WaitGroup
	for _, places := range by {
		wg.Go(func() {
			for _, p := range places {
				if ctx.Err() != nil || !m.sweep(ctx, p) {
					return
				}
			}
		})
	}
	wg.Wait()
}

// sweep looks at one place; false when what has it does not answer.
func (m *Manager) sweep(ctx context.Context, p ledger.FilePlace) bool {
	ctx, cancel := context.WithTimeout(ctx, sweepMost)
	defer cancel()
	closed := func() (over, any bool) {
		over, stopped, err := m.Over(ctx, p)
		return over, err == nil && (over || stopped && p.Dir != "") // not known now is not over
	}
	if _, any := closed(); !any {
		return true
	}
	leave, err := m.enter(ctx, p.Chat)
	if err != nil { // a file is on its way there
		return true
	}
	defer leave()
	over, any := closed() // it may have gone on while this waited
	if !any {
		return true
	}
	if err = m.clear(ctx, p, over); err == nil {
		return true
	}
	m.mu.Lock()
	first := !m.told[p.Chat+"\n"+p.Of]
	if m.told == nil {
		m.told = map[string]bool{}
	}
	m.told[p.Chat+"\n"+p.Of] = true
	m.mu.Unlock()
	if first {
		m.Log("files: %s is over and its folder %s is still there, it is tried again: %v", p.Chat, cmp.Or(p.Dir, "(none)"), err)
	}
	return ctx.Err() == nil
}

// clear removes a session's folder; when the session is over, its key too. Nothing is being laid there.
func (m *Manager) clear(ctx context.Context, p ledger.FilePlace, over bool) error {
	run := m.shell(p.Kind, p.User, p.Chat)
	if run == nil { // its agent is not in the fleet any more, nor its container
		return m.DB.DropFilePlace(p.Chat, p.Of)
	}
	if now, there, err := m.placeOf(At{Chat: p.Chat, Of: p.Of}); err != nil || !there {
		return err
	} else {
		p = now // a file may have come since
	}
	key := ""
	if over && p.Kind == KindDesk && p.Key != "" && !m.renewed(p) {
		key = p.Chat
	}
	if _, err := run(ctx, nil, clearScript, p.Dir, key); err != nil {
		return err
	}
	if over {
		return m.DB.DropFilePlace(p.Chat, p.Of)
	}
	p.Dir = ""
	return m.DB.PutFilePlace(p)
}

// renewed says that a later session of the same name has the key file now.
func (m *Manager) renewed(p ledger.FilePlace) bool {
	all, err := m.DB.FilePlaces()
	if err != nil {
		return true
	}
	for _, x := range all {
		if x.Chat == p.Chat && x.Of != p.Of && x.Kind == KindDesk && x.Key != "" {
			return true
		}
	}
	return false
}

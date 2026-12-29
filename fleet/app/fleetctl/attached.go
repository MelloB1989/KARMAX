package fleetctl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	files "github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// The files that people attached to what they wrote to this session
// (docs/FLEET-FILES.md), asked for from inside it.

const filesUsage = "files ls [--json]   |   files get <id> [--to <path>]"

func filesCmd(args []string) error {
	var to string
	var asJSON bool
	_, pos, err := flags("files", args, func(fs *flag.FlagSet) {
		fs.StringVar(&to, "to", "", "where to put it: a file, or a folder that is there (default: a new folder in /tmp)")
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	})
	if err != nil {
		return err
	}
	switch {
	case len(pos) == 1 && pos[0] == "ls" && to == "":
		return filesLs(asJSON)
	case len(pos) == 2 && pos[0] == "get" && !asJSON:
		return filesGet(pos[1], to)
	}
	return fmt.Errorf("usage: fleetctl %s", filesUsage)
}

// filesClient asks fleetd as the session this runs in: an agent's by its
// container's key, a session of the desk by the key fleetd laid in its user's home.
func filesClient() (*hosts.Conn, map[string]string, error) {
	name := os.Getenv("FLEET_DESK_SESSION")
	if name == "" || os.Getenv("FLEET_AGENT_KEY") != "" {
		c, err := newClient()
		if err == nil && c.Agent == "" {
			err = errors.New("this is no session of the fleet: files ls and files get run inside the one that was sent the files")
		}
		return c, nil, err
	}
	if name != filepath.Base(name) {
		return nil, nil, fmt.Errorf("FLEET_DESK_SESSION %q is no session's name", name)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, err
	}
	b, err := os.ReadFile(filepath.Join(home, ".fleet-files", name+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, fmt.Errorf("session %s has been sent no files", name)
	} else if err != nil {
		return nil, nil, err
	}
	var k fleetapi.FileSession
	if err := json.Unmarshal(b, &k); err != nil || k.URL == "" || k.Key == "" {
		return nil, nil, errors.New("this session's key file is not whole: fleetd writes a new one with the next file")
	}
	return &hosts.Conn{Base: strings.TrimRight(k.URL, "/")}, map[string]string{fleetapi.FileSessionHeader: name + " " + k.Key}, nil
}

func filesAsk(path string, out any) error {
	c, hdr, err := filesClient()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	resp, err := c.Open(ctx, http.MethodGet, path, nil, hdr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out)
}

func filesLs(asJSON bool) error {
	var l fleetapi.AttachList
	if err := filesAsk(fleetapi.PathChatFiles, &l); err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(l)
	}
	if len(l.Files) == 0 {
		fmt.Println("no files")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tNAME\tTYPE\tBYTES\tFROM\tWHEN")
	for _, f := range l.Files {
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n", f.ID, f.Name, f.Type, f.Size, f.Owner, f.Time.Local().Format("2006-01-02 15:04"))
	}
	return w.Flush()
}

func filesGet(id, to string) (err error) {
	var f fleetapi.AttachGet
	if err := filesAsk(fleetapi.PathFiles+"/"+url.PathEscape(id), &f); err != nil {
		return err
	}
	name := files.FileName(files.CleanName(f.Name)) // it is a path here, whatever fleetd says
	if to == "" {
		dir, err := os.MkdirTemp("", "fleet-got-")
		if err != nil {
			return err
		}
		to = filepath.Join(dir, name)
	} else if fi, err := os.Stat(to); err == nil && fi.IsDir() {
		to = filepath.Join(to, name)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.Get.URL, nil)
	if err != nil {
		return errors.New("fleetd gave no address to fetch it from")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if e := (*url.Error)(nil); errors.As(err, &e) {
			err = e.Err // without the address, which is signed
		}
		return fmt.Errorf("fetching %s: %w", f.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the store answered %d for %s: ask again, its address is good for minutes only", resp.StatusCode, f.Name)
	}
	t, err := os.CreateTemp(filepath.Dir(to), ".fleet-file-*")
	if err != nil {
		return err
	}
	defer os.Remove(t.Name())
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(t, sum), io.LimitReader(resp.Body, f.Size+1))
	if err = errors.Join(err, t.Close()); err != nil {
		return err
	}
	if n != f.Size || hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
		return fmt.Errorf("what arrived is not %s as it was attached: nothing is written", f.Name)
	}
	if err := os.Link(t.Name(), to); err != nil { // never over a file that is there
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s is there already: name another path with --to", to)
		}
		return err
	}
	fmt.Println(to)
	return nil
}

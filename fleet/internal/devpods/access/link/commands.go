package link

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
)

const usage = `devpod-link: a person's own access in their devpod
  serve                       the devpod's main process: holds the values
  attach                      joins stdin and stdout to it, for fleetd
  login set | get             the login that Claude runs on
  mask [--stream-json]        stdin to stdout without any value; exit 3: there were some
  git get | store | erase     git's credential helper, also as git-credential-devpod
  aws <profile>               for credential_process
  get <kind> [name]           the values as JSON
  drop <kind> [name]          forgets them: the next command asks anew
  access [--json]             what the person offers this chat, names only
  mcp                         the tool with which the model asks the person
As gh, it runs the next gh in PATH with the person's token; as gws, the next gws.`

// maskedSome is mask's exit code when it masked something. Any but this and 0 is
// a failure, and what came out must not be used.
const maskedSome = 3

// Run is the program: args as in os.Args. It gives the exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// No core file has a value in it, also where the machine pipes them to a
	// program, which a limit of 0 does not stop. Another process of the same user
	// cannot read the memory either.
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_DUMPABLE, 0, 0); errno != 0 {
		fmt.Fprintln(stderr, "devpod-link: core files cannot be turned off:", errno)
		return 1
	}
	dir := os.Getenv("DEVPOD_DIR")
	if dir == "" {
		dir = "/run/devpod"
	}
	c := command{dir: dir, in: stdin, out: stdout}
	code, err := c.run(filepath.Base(args[0]), args[1:])
	if err != nil {
		fmt.Fprintln(stderr, "devpod-link:", err)
		return 1
	}
	return code
}

type command struct {
	dir string
	in  io.Reader
	out io.Writer
}

func (c command) run(as string, args []string) (int, error) {
	switch as {
	case "gh":
		return 1, c.gh(args)
	case "gws":
		return 1, c.gws(args)
	case "git-credential-devpod":
		args = append([]string{"git"}, args...)
	}
	switch what := strings.Join(args, " "); {
	case what == "serve":
		return 0, c.serve()
	case what == "attach":
		return 0, c.attach()
	case what == "login set":
		return 0, c.loginSet()
	case what == "login get":
		return 0, c.loginGet()
	case what == "mcp":
		return 0, c.mcp()
	case what == "mask":
		return c.mask("mask")
	case what == "mask --stream-json":
		return c.mask("mask-json")
	case len(args) == 2 && args[0] == "git":
		return 0, c.git(args[1])
	case len(args) == 2 && args[0] == "aws":
		return 0, c.aws(args[1])
	case what == "access":
		return 0, c.access(false)
	case what == "access --json":
		return 0, c.access(true)
	case (len(args) == 2 || len(args) == 3) && args[0] == "drop":
		return 0, c.drop(args[1], strings.Join(args[2:], ""))
	case (len(args) == 2 || len(args) == 3) && args[0] == "get":
		reply, err := c.get(args[1], strings.Join(args[2:], ""))
		if err != nil {
			return 1, err
		}
		_, err = c.out.Write(access.ReplyLine(0, reply))
		return 0, err
	}
	return 2, errors.New(usage)
}

func (c command) serve() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return newServer(c.dir, self).serve(ctx)
}

// dial opens a socket and says what is wanted.
func (c command) dial(socket string, q request) (*net.UnixConn, error) {
	conn, err := net.DialTimeout("unix", filepath.Join(c.dir, socket), 5*time.Second)
	if err != nil {
		return nil, errors.New("the devpod's own program does not answer")
	}
	line, _ := json.Marshal(q)
	if _, err := conn.Write(append(line, '\n')); err != nil {
		conn.Close()
		return nil, err
	}
	return conn.(*net.UnixConn), nil
}

func (c command) attach() error {
	conn, err := c.dial(controlSocket, request{Op: "attach"})
	if err != nil {
		return err
	}
	defer conn.Close()
	over := make(chan error, 2)
	go func() { _, err := io.Copy(conn, c.in); over <- err }()
	go func() { _, err := io.Copy(c.out, conn); over <- err }()
	return <-over
}

func (c command) loginSet() error {
	conn, err := c.dial(controlSocket, request{Op: "login-set"})
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := io.Copy(conn, c.in); err != nil {
		return err
	}
	if err := conn.CloseWrite(); err != nil {
		return err
	}
	said, err := io.ReadAll(conn)
	if err != nil {
		return err
	}
	if s := strings.TrimSpace(string(said)); s != "ok" {
		return errors.New("the login was not taken: " + s)
	}
	return nil
}

func (c command) loginGet() error {
	conn, err := c.dial(askSocket, request{Op: "login"})
	if err != nil {
		return err
	}
	defer conn.Close()
	n, err := io.Copy(c.out, conn)
	if err == nil && n == 0 {
		return errors.New("there is no login yet")
	}
	return err
}

func (c command) mask(op string) (int, error) {
	conn, err := c.dial(askSocket, request{Op: op})
	if err != nil {
		return 1, err
	}
	defer conn.Close()
	sent := make(chan error, 1)
	go func() {
		_, err := io.Copy(conn, c.in)
		if err != nil {
			conn.Close() // the text is not whole, so there must be no last frame
		} else {
			err = conn.CloseWrite()
		}
		sent <- err
	}()
	r := bufio.NewReader(conn)
	var size [4]byte
	for {
		if _, err := io.ReadFull(r, size[:]); err != nil {
			return 1, errors.New("masking failed: the text is not whole")
		}
		n := binary.BigEndian.Uint32(size[:])
		if n == 0 {
			break
		}
		if _, err := io.CopyN(c.out, r, int64(n)); err != nil {
			return 1, fmt.Errorf("masking failed: %w", err)
		}
	}
	some, err := r.ReadByte()
	if err != nil {
		return 1, errors.New("masking failed: the text is not whole")
	}
	if err := <-sent; err != nil {
		return 1, fmt.Errorf("masking failed: %w", err)
	}
	if some != 0 {
		return maskedSome, nil
	}
	return 0, nil
}

func (c command) get(kind, name string) (access.Reply, error) {
	var reply access.Reply
	conn, err := c.dial(askSocket, request{Op: "get", Kind: kind, Name: name})
	if err != nil {
		return reply, err
	}
	defer conn.Close()
	if err := json.NewDecoder(conn).Decode(&reply); err != nil {
		return reply, errors.New("the devpod's own program did not answer")
	}
	if reply.Refuse != "" {
		return reply, errors.New(reply.Refuse)
	}
	return reply, nil
}

// git is a credential helper for GitHub over https, and says nothing about any
// other host.
func (c command) git(op string) error {
	asked := map[string]string{}
	lines := bufio.NewScanner(c.in)
	for lines.Scan() && lines.Text() != "" {
		k, v, _ := strings.Cut(lines.Text(), "=")
		asked[k] = v
	}
	if err := lines.Err(); err != nil { // a request read in part is none
		return err
	}
	if asked["protocol"] != "https" || !slices.Contains([]string{"github.com", "gist.github.com"}, asked["host"]) {
		return nil
	}
	switch op {
	case "get":
		reply, err := c.get(devpods.GitHub, "")
		if err != nil {
			fmt.Fprintln(c.out, "quit=1") // or git would ask at a keyboard that nobody has
			return err
		}
		_, err = fmt.Fprintf(c.out, "username=x-access-token\npassword=%s\n", []byte(reply.Values["token"]))
		return err
	case "erase": // GitHub refused it: ask for another the next time
		conn, err := c.dial(askSocket, request{Op: "drop", Kind: devpods.GitHub})
		if err != nil {
			return err
		}
		defer conn.Close()
		if said, err := io.ReadAll(conn); err != nil || string(said) != "ok\n" {
			return errors.New("the devpod's own program did not drop the token")
		}
	}
	return nil
}

func (c command) aws(profile string) error {
	reply, err := c.get(devpods.AWS, profile)
	if err != nil {
		return err
	}
	return json.NewEncoder(c.out).Encode(map[string]any{
		"Version":         1,
		"AccessKeyId":     string([]byte(reply.Values["access_key_id"])),
		"SecretAccessKey": string([]byte(reply.Values["secret_access_key"])),
		"SessionToken":    string([]byte(reply.Values["session_token"])),
		"Expiration":      reply.Until.UTC().Format(time.RFC3339),
	})
}

// gh becomes the next gh in PATH, with the token in its environment: gh has no
// helper that it would ask.
func (c command) gh(args []string) error {
	real, err := nextInPath("gh")
	if err != nil {
		return err
	}
	if needsToken(args) && os.Getenv("GH_TOKEN") == "" {
		reply, err := c.get(devpods.GitHub, "")
		if err != nil {
			return err
		}
		if err := os.Setenv("GH_TOKEN", string([]byte(reply.Values["token"]))); err != nil {
			return err
		}
	}
	return syscall.Exec(real, append([]string{"gh"}, args...), os.Environ())
}

// gwsLeft is the least that a token must have left for a gws command: a token
// that runs out on its way is gws's exit code 1, which nothing sees, as the
// command becomes gws. One that Google revoked before is `drop google`.
const gwsLeft = 2 * time.Minute

// gws becomes the next gws in PATH with the token in its environment, as gh
// does. None of gws's own ways to a sign-in is left to it.
func (c command) gws(args []string) error {
	if len(args) > 0 && args[0] == "auth" {
		return errors.New("gws auth is not for a devpod: the person signs in to Google on their own computer, and a command here asks it for a token")
	}
	real, err := nextInPath("gws")
	if err != nil {
		return err
	}
	for _, name := range []string{"CREDENTIALS_FILE", "CLIENT_ID", "CLIENT_SECRET", "LOG", "LOG_FILE"} {
		if err := os.Unsetenv("GOOGLE_WORKSPACE_CLI_" + name); err != nil {
			return err
		}
	}
	if needsToken(args) && args[0] != "schema" && os.Getenv("GOOGLE_WORKSPACE_CLI_TOKEN") == "" {
		reply, err := c.get(devpods.Google, "")
		if err == nil && time.Until(reply.Until) < gwsLeft {
			reply.Values.Wipe()
			if err = c.drop(devpods.Google, ""); err == nil {
				reply, err = c.get(devpods.Google, "")
			}
		}
		if err != nil {
			return err
		}
		if err := os.Setenv("GOOGLE_WORKSPACE_CLI_TOKEN", string([]byte(reply.Values["token"]))); err != nil {
			return err
		}
	}
	return syscall.Exec(real, append([]string{"gws"}, args...), os.Environ())
}

// drop forgets what this chat holds of a kind, so that the next command asks.
func (c command) drop(kind, name string) error {
	if !access.CanBe(kind, name) {
		return errors.New("there is no such access")
	}
	conn, err := c.dial(askSocket, request{Op: "drop", Kind: kind, Name: name})
	if err != nil {
		return err
	}
	defer conn.Close()
	if said, err := io.ReadAll(conn); err != nil || string(said) != "ok\n" {
		return errors.New("this user has no chat in the devpod")
	}
	return nil
}

// access prints what the person offers this chat, a line each: the kind, its
// name, what it opens, and "(asks)" when each use needs the person's yes. It
// asks the person for nothing.
func (c command) access(asJSON bool) error {
	conn, err := c.dial(askSocket, request{Op: "offer"})
	if err != nil {
		return err
	}
	defer conn.Close()
	var offer []devpods.Offered
	if err := json.NewDecoder(conn).Decode(&offer); err != nil {
		return fmt.Errorf("the offer cannot be read: %w", err)
	}
	lines := []string{}
	for _, o := range offer {
		words := []string{o.Kind}
		if o.Name != "" {
			words = append(words, o.Name)
		}
		if access.Kinds[o.Kind].Shown {
			for _, k := range slices.Sorted(maps.Keys(o.Set)) {
				words = append(words, k+":"+o.Set[k])
			}
		}
		if o.Ask {
			words = append(words, "(asks)")
		}
		lines = append(lines, strings.Join(words, " "))
	}
	if asJSON {
		return json.NewEncoder(c.out).Encode(lines)
	}
	if len(lines) == 0 {
		lines = []string{"none"}
	}
	_, err = fmt.Fprintln(c.out, strings.Join(lines, "\n"))
	return err
}

func needsToken(args []string) bool {
	if len(args) == 0 || slices.Contains(args, "--help") {
		return false
	}
	return !slices.Contains([]string{"help", "version", "--version", "completion", "-h"}, args[0])
}

func nextInPath(name string) (string, error) {
	self, err := os.Stat("/proc/self/exe")
	if err != nil {
		return "", err
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		path, err := exec.LookPath(filepath.Join(dir, name))
		if err != nil || !filepath.IsAbs(path) {
			continue
		}
		if at, err := os.Stat(path); err == nil && !os.SameFile(at, self) {
			return path, nil
		}
	}
	return "", fmt.Errorf("%s is not installed in this devpod", name)
}

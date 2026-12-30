package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// WhoIs says who is behind a tailnet address: tailnet.Local.
type WhoIs interface {
	WhoIs(ctx context.Context, addr string) (tailnet.Who, error)
}

// TailnetOption is a part of customize.yaml that Tailnet serves.
type TailnetOption func(*tailnetCustom)

type tailnetCustom struct {
	client   []func() (custom.Client, error)
	groups   []*Groups
	self     func(context.Context) (tailnet.Peer, error)
	record   func(Use)
	queue    *ChatQueue
	askEvery time.Duration // 0: never
	via      string        // "" over Tailscale; wayLAN for the local network's listener (lan.go)
	seen     func(ledger.PersonSeen)
}

// WithLog has every request made with a group's rights recorded, allowed or refused.
func WithLog(record func(Use)) TailnetOption {
	return func(c *tailnetCustom) { c.record = record }
}

// WithAskAgain asks who is behind an open request's address again, every so
// often: what is open ends when the device there is another person's or has
// got a tag. Without it an open request keeps the identity it began with.
func WithAskAgain(every time.Duration) TailnetOption {
	return func(c *tailnetCustom) { c.askEvery = every }
}

// whoIsNow is a WhoIs that remembers answers, and can be asked past them.
type whoIsNow interface {
	WhoIsNow(ctx context.Context, addr string) (tailnet.Who, error)
}

// stillThere is who has addr now, when that is still the device and the
// person of was. While tailscaled does not answer, was counts.
func stillThere(ctx context.Context, who WhoIs, addr string, was tailnet.Who) (tailnet.Who, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ask := who.WhoIs
	if n, ok := who.(whoIsNow); ok {
		ask = n.WhoIsNow
	}
	is, err := ask(ctx, addr)
	switch {
	case errors.Is(err, tailnet.ErrNotPeer):
		return was, errors.New("this device is not on the tailnet any more")
	case err != nil:
		return was, nil
	case is.StableID != was.StableID || is.Login != was.Login:
		return was, errors.New("this device is another person's now, or has a tag: connect again")
	}
	return is, nil
}

// WithClient answers GET /install.yaml with what f returns, asked per
// request: fleetctl's part of the customization, never the rest of the file.
func WithClient(f func() (custom.Client, error)) TailnetOption {
	return func(c *tailnetCustom) { c.client = append(c.client, f) }
}

// WithGroups lets who is in one of g's groups reach what the group is given
// (internal/allow's table) and whoami, from a tagged device or not.
func WithGroups(g *Groups) TailnetOption {
	return func(c *tailnetCustom) { c.groups = append(c.groups, g) }
}

// Tailnet is the API for people on the Tailscale network. Each request is
// from the device tailscaled says its address is, with that device's tag
// (devices): an admin device has the full scope, a guest device its lent
// agents; a token in it counts for nothing. A device with no tag is refused,
// told how to ask, and its knock recorded. Any tailnet person may get
// fleetctl itself: GET /install.sh (macOS, Linux), /install.ps1 (Windows)
// and the builds in cfg.Dist at /dl/. The scripts also register fleetctl's
// MCP server with Claude Code, when it is installed. with is what the fleet's
// customize.yaml adds: WithClient, WithGroups.
func Tailnet(api http.Handler, who WhoIs, devices Devices, cfg *config.Tailnet, with ...TailnetOption) http.Handler {
	var opts tailnetCustom
	for _, o := range with {
		o(&opts)
	}
	client, groups, self := opts.client, opts.groups, newHost(cfg.Listen, opts.self)
	if opts.queue != nil {
		opts.queue.ask, opts.queue.here = opts.again(devices, cfg.GuestOpen), who
	}
	used := &uses{record: opts.record}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /install.sh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
		_, _ = fmt.Fprint(w, strings.ReplaceAll(installSh, "{{URL}}", baseURL(r, cfg)))
	})
	mux.HandleFunc("GET /install.ps1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprint(w, strings.ReplaceAll(installPs1, "{{URL}}", baseURL(r, cfg)))
	})
	mux.HandleFunc("GET /install.yaml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		for _, f := range client {
			c, err := f()
			if err != nil {
				log.Printf("install.yaml: served empty: %v", err)
				return
			}
			if c == (custom.Client{}) {
				return
			}
			b, err := yaml.Marshal(struct {
				Client custom.Client `yaml:"client"`
			}{c})
			if err != nil {
				log.Printf("install.yaml: served empty: %v", err)
				return
			}
			_, _ = w.Write(b)
		}
	})
	mux.HandleFunc("GET /dl/{file}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("file")
		p := filepath.Join(cfg.Dist, name)
		if !buildName.MatchString(name) {
			writeErr(w, http.StatusNotFound, fmt.Errorf("no such build %q", name))
			return
		}
		if _, err := os.Stat(p); err != nil {
			writeErr(w, http.StatusNotFound, fmt.Errorf("no %s here yet: the fleet's operator builds them with fleet/scripts/dist.sh", name))
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, p)
	})
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wh := r.Context().Value(whoKey{}).(tailnet.Who)
		if chatPath(r) {
			if err := self.refuse(r, wh); err != nil {
				writeErr(w, http.StatusForbidden, err)
				return
			}
		}
		groups := groups
		own := self.made(r, wh)
		if notAPerson(w, r, wh, own) {
			return
		}
		if own { // no group's rights on fleetd's own machine
			groups = nil
		}
		changed := devices.RightsChanged() // before the tag is read
		d, err := devices.ResolveDevice(wh, time.Now())
		if err != nil { // the store unreadable: nobody on the tailnet, loopback still works
			writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("fleetd cannot read its access list: %v", err))
			return
		}
		if opts.via == wayLAN && d.Role != fleetapi.RoleAdmin { // no guests, no groups: the local way is admin devices' alone
			writeErr(w, http.StatusForbidden, errors.New("refused"))
			return
		}
		if own && d.Role != "" && !allow.Always(allow.Pattern(r)) { // anybody with an account here would have the tag's rights
			writeErr(w, http.StatusForbidden, errors.New("fleetd's own machine has no rights over the tailnet: use http://127.0.0.1 with the operator's token there"))
			return
		}
		pattern := allow.Pattern(r)
		named := chatPath(r) || self.named(r) // a page of another name has no group's rights
		var folder, served, file string       // of customize.yaml's files:, that the path is in
		if groups != nil {
			var f custom.Folder
			folder, f, file, _ = opts.groups[0].folderAt(r.URL.Path)
			served = "GET " + f.Path
		}
		// lets is the groups that count for this request, and the role they give a device with no tag.
		lets := func() ([]Grant, bool) {
			grants := grantsOf(groups, wh)
			if !named && !allow.Always(pattern) {
				grants = nil
			}
			if folder != "" {
				return grants, (&Caller{Groups: grants, Named: named}).getsFiles(folder)
			}
			return grants, len(grants) > 0 && (chatPath(r) || allow.Always(pattern) || allow.Own(pattern) || (&Caller{Groups: grants}).given(pattern))
		}
		inAny := len(grantsOf(groups, wh)) > 0
		gone := false // the caller hung up, and that is why it failed (markLeft)
		grants, member := lets()
		if inAny && d.Role != fleetapi.RoleAdmin && !allow.Always(pattern) {
			use := Use{Login: wh.Login, Device: wh.Node, API: cmp.Or(strings.Join(allow.For(pattern), " or "), "one's own"), Route: cmp.Or(pattern, "(closed)"), Path: clip(r.URL.Path)}
			if folder != "" {
				use.API, use.Route = allow.FilesGet, served
			}
			for _, api := range allow.For(pattern) {
				if g := (&Caller{Groups: grants}); len(g.rules(api)) > 0 && !chatPath(r) {
					use.API = api
				}
			}
			r = r.WithContext(context.WithValue(context.WithValue(r.Context(), usedKey{}, &use.API), goneKey{}, &gone))
			cw := &coded{ResponseWriter: w}
			w = cw
			defer func() {
				use.Code = cw.code
				if gone && cw.code == http.StatusInternalServerError { // the 500 of a cancellation that nobody received
					use.Code = fleetapi.StatusClientClosed
				}
				use.Allowed = cw.code != http.StatusForbidden && cw.code != http.StatusNotFound && cw.code != http.StatusTooManyRequests
				used.note(use, time.Now())
			}()
			per := custom.DefaultRate
			for _, g := range groups {
				per = g.Config().PerMinute()
			}
			if !used.take(wh.Login, per, time.Now()) {
				w.Header().Set("Retry-After", "5")
				writeErr(w, http.StatusTooManyRequests, fmt.Errorf("%s made more than %d requests a minute: wait a moment", wh.Login, per))
				return
			}
		}
		if d.Role == "" && member {
			d.Role = fleetapi.RoleGroup
		}
		if d.Role == "" {
			if inAny { // it is known, and lacks this right alone
				refuseMember(w, devices, wh, strings.Join(allow.For(pattern), " or "))
				return
			}
			refuseDevice(w, devices, wh)
			return
		}
		caller := func(d fleetapi.Device, grants []Grant) *Caller {
			c := &Caller{Login: wh.Login, Name: wh.Name, Role: string(d.Role), MaxOpen: cfg.GuestOpen,
				Device: wh.Node, StableID: wh.StableID, Shared: wh.Shared, Groups: grants, Own: own, Named: named, Person: whoOf(r, groups, wh, d, grants), Via: opts.via}
			if d.Role == fleetapi.RoleGuest {
				c.Lent = d.Agents
			}
			return c
		}
		st := newStanding(caller(d, grants), changed, devices.RightsChanged, func() (*Caller, error) {
			if opts.askEvery > 0 { // not r's context: a queued message is asked for after its request
				is, err := stillThere(context.Background(), who, r.RemoteAddr, wh)
				if err != nil {
					return nil, err
				}
				wh = is
			}
			d, err := devices.ResolveDevice(wh, time.Now())
			grants, member := lets()
			if err == nil && d.Role == "" && member {
				d.Role = fleetapi.RoleGroup
			}
			switch {
			case err != nil:
				return nil, unreadable{fmt.Errorf("fleetd cannot read its access list: %v", err)}
			case d.Role == "":
				return nil, errors.New("this device's access to the fleet was taken away")
			}
			return caller(d, grants), nil
		})
		st.every = opts.askEvery
		first := wh // again may replace wh, with the same device and person
		st.still = func() error {
			_, err := stillThere(context.Background(), who, r.RemoteAddr, first)
			return err
		}
		st.notice = func() {
			for _, g := range groups {
				g.now()
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), standingKey{}, st))
		came := func(file string) {
			if opts.seen == nil || own || crossSite(r) { // fleetd's own machine is nobody's in particular
				return
			}
			p := ledger.PersonSeen{Login: wh.Login, Seen: time.Now(), Client: clientOf(r.Header.Get(fleetapi.ClientHeader)), Shared: wh.Shared}
			if file != "" {
				p.File, p.Fetched = file, p.Seen
			}
			opts.seen(p)
		}
		if folder != "" && caller(d, grants).getsFiles(folder) {
			if crossSite(r) {
				writeErr(w, http.StatusForbidden, errors.New("a request from a web page: fleetd takes none"))
				return
			}
			cw := &coded{ResponseWriter: w}
			v, err := live(opts.groups[0].serveFolder(baseURL(r, cfg)))(cw, r)
			markLeft(r, err, nil)
			answer(cw, v, err)
			if file = cmp.Or(file, "install.sh"); r.Method != http.MethodGet || cw.code >= 400 {
				file = ""
			} else {
				file = clip(folder + "/" + file)
			}
			came(file)
			return
		}
		came("")
		api.ServeHTTP(w, r)
	}))
	return recovered(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			api.ServeHTTP(w, r)
			return
		}
		wh, err := who.WhoIs(r.Context(), r.RemoteAddr)
		switch {
		case errors.Is(err, tailnet.ErrNotPeer):
			writeErr(w, http.StatusForbidden, fmt.Errorf("%s is not on the tailnet", r.RemoteAddr))
			return
		case err != nil:
			writeErr(w, http.StatusServiceUnavailable, fmt.Errorf("fleetd cannot tell who you are: %v", err))
			return
		case wh.Login == "" && claudeTokenPath(r) && !crossSite(r):
			writeCoded(w, errNotYou)
			return
		case wh.Login == "":
			writeErr(w, http.StatusForbidden, fmt.Errorf("%s is a tagged device: the fleet takes requests from people, not machines", wh.Node))
			return
		}
		ctx := context.WithValue(r.Context(), whoKey{}, wh)
		mux.ServeHTTP(w, r.WithContext(context.WithValue(ctx, selfKey{}, self)))
	}))
}

// selfKey is the request's host: fleetd's machine on the tailnet.
type selfKey struct{}

// selfID is fleetd's machine's Tailscale device id, "" when unknown.
func selfID(r *http.Request) string {
	h, _ := r.Context().Value(selfKey{}).(*host)
	if h == nil {
		return ""
	}
	return h.peer(r.Context()).ID
}

type whoKey struct{}

// clip is a path short and plain enough for a log.
func clip(p string) string {
	if len(p) > 200 {
		p = p[:200]
	}
	q := strconv.QuoteToASCII(p) // the caller made it, and a terminal shows it
	return q[1 : len(q)-1]
}

// buildName is a fleetctl build dist.sh makes.
var buildName = regexp.MustCompile(`^fleetctl-(linux|darwin|windows)-(amd64|arm64)(\.exe)?$`)

// hostHeader is a Host header safe to put in a script.
var hostHeader = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$|^\[[0-9A-Fa-f:]+\](:[0-9]+)?$`)

// baseURL is the address the caller reached fleetd at, which is the one to
// install against: their own name for it (karmax, or the MagicDNS name).
func baseURL(r *http.Request, cfg *config.Tailnet) string {
	if hostHeader.MatchString(r.Host) {
		return "http://" + r.Host
	}
	return "http://" + cfg.Listen
}

const installSh = `#!/bin/sh
# Installs fleetctl for the fleet at {{URL}}, connects it, installs its
# Claude Code skills and registers its MCP server with Claude Code.
# Run: curl -fsSL {{URL}}/install.sh | sh
set -eu
url='{{URL}}'
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case $os in
linux | darwin) ;;
mingw* | msys* | cygwin*)
	# Git Bash and the like on Windows: the Windows build, installed where
	# PowerShell installs it, so there is one either way.
	exec powershell.exe -NoProfile -ExecutionPolicy Bypass -Command "irm '$url/install.ps1' | iex" ;;
*) echo "fleetctl: no build for $os; on Windows: powershell -NoProfile -ExecutionPolicy Bypass -Command \"irm $url/install.ps1 | iex\"" >&2; exit 1 ;;
esac
case $(uname -m) in
x86_64 | amd64) arch=amd64 ;;
arm64 | aarch64) arch=arm64 ;;
*) echo "fleetctl: no build for $(uname -m)" >&2; exit 1 ;;
esac
# One fleetctl per machine, however often this runs. An upgrade replaces the
# fleetctl on PATH where it is; a first install goes to ~/.local/bin when it
# is on PATH, else /usr/local/bin when writable. A copy an earlier run left in
# the other of the two is removed: Claude Code's installer puts ~/.local/bin
# on PATH, which moved a later run's choice. FLEETCTL_SYSTEM_DIR stands in for
# /usr/local/bin in tests.
system=${FLEETCTL_SYSTEM_DIR:-/usr/local/bin}
dir=${FLEETCTL_DIR:-}
if [ -z "$dir" ]; then
	on=$(command -v fleetctl 2>/dev/null || true)
	case $on in
	/*/fleetctl) if [ -w "${on%/*}" ]; then dir=${on%/*}; fi ;;
	esac
fi
if [ -z "$dir" ]; then
	case ":$PATH:" in
	*":$HOME/.local/bin:"*) dir=$HOME/.local/bin ;;
	*) if [ -w "$system" ]; then dir=$system; else dir=$HOME/.local/bin; fi ;;
	esac
fi
mkdir -p "$dir"
tmp=$(mktemp "$dir/.fleetctl.XXXXXX")
trap 'rm -f "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
curl -fsSL "$url/dl/fleetctl-$os-$arch" -o "$tmp"
chmod 755 "$tmp"
mv -f "$tmp" "$dir/fleetctl"
trap - EXIT HUP INT TERM
echo "fleetctl installed in $dir"
for d in "$HOME/.local/bin" "$system"; do
	if [ "$d" = "$dir" ] || [ ! -f "$d/fleetctl" ]; then continue; fi
	if [ -w "$d" ] && rm -f "$d/fleetctl"; then
		echo "removed an older fleetctl: $d/fleetctl"
	else
		echo "an older fleetctl is left at $d/fleetctl, and this one may not remove it: sudo rm $d/fleetctl" >&2
	fi
done
"$dir/fleetctl" connect "$url"
"$dir/fleetctl" skill install --force
# The fleet MCP server, in Claude Code's user config: left alone when it is
# this fleetctl already, replaced when it is another path. Every claude
# reads /dev/null, not this script.
add="claude mcp add --scope user fleet -- $dir/fleetctl mcp"
if command -v claude >/dev/null 2>&1; then
	if claude mcp get fleet </dev/null 2>/dev/null | (
		while IFS= read -r line; do
			case $line in *"Command: $dir/fleetctl") exit 0 ;; esac
		done
		exit 1
	); then
		echo "Claude Code already has the fleet MCP server: $dir/fleetctl mcp"
	else
		claude mcp remove --scope user fleet </dev/null >/dev/null 2>&1 || true
		if claude mcp add --scope user fleet -- "$dir/fleetctl" mcp </dev/null >/dev/null; then
			echo "registered the fleet MCP server with Claude Code: $dir/fleetctl mcp"
		else
			echo "claude could not register the fleet MCP server; run later:  $add" >&2
		fi
	fi
else
	echo "claude was not found: once Claude Code is installed, run  $add"
fi
case ":$PATH:" in
*":$dir:"*)
	on=$(command -v fleetctl 2>/dev/null || true)
	if [ "$on" != "$dir/fleetctl" ]; then
		echo "$on comes first on your PATH, not this fleetctl: remove it (sudo rm $on)" >&2
	fi
	;;
*) echo "$dir is not on your PATH: add  export PATH=\"$dir:\$PATH\"  to your shell's profile" ;;
esac
`

const installPs1 = `# Installs fleetctl for the fleet at {{URL}}, connects it, installs its
# Claude Code skills and registers its MCP server with Claude Code. Run it
# again to upgrade: there is one fleetctl, %LOCALAPPDATA%\fleetctl\fleetctl.exe.
# In PowerShell:  irm {{URL}}/install.ps1 | iex
# In cmd:         powershell -NoProfile -ExecutionPolicy Bypass -Command "irm {{URL}}/install.ps1 | iex"
# iex runs this in the caller's session: the block keeps its settings to it.
& {
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue' # Windows PowerShell's progress bar slows a download to a crawl
  $url = '{{URL}}'
  $arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
  $dir = Join-Path $env:LOCALAPPDATA 'fleetctl'
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  $exe = Join-Path $dir 'fleetctl.exe'
  # Windows does not overwrite a running exe, and Claude Code keeps fleetctl
  # mcp running, but it lets one be renamed: the old one steps aside and is
  # removed, now or, while it still runs, by the next run. So is a download a
  # run did not finish. (-like, not -Filter: Windows' own wildcard matches
  # fleetctl.exe itself for fleetctl.exe.*.)
  Get-ChildItem -Path $dir | Where-Object { $_.Name -like 'fleetctl.exe.*' } | Remove-Item -Force -ErrorAction SilentlyContinue
  $new = "$exe.new"
  Invoke-WebRequest -UseBasicParsing -Uri "$url/dl/fleetctl-windows-$arch.exe" -OutFile $new
  if (Test-Path $exe) {
    $old = "$exe.old-" + [DateTime]::UtcNow.Ticks
    Move-Item -Force $exe $old
    Remove-Item -Force -ErrorAction SilentlyContinue $old
  }
  Move-Item -Force $new $exe
  $path = [Environment]::GetEnvironmentVariable('Path', 'User')
  $parts = @(($path -split ';') | Where-Object { $_ })
  if ($parts -notcontains $dir) {
    [Environment]::SetEnvironmentVariable('Path', ((@($parts) + $dir) -join ';'), 'User')
    $env:Path += ";$dir"
  }
  & $exe connect $url
  & $exe skill install --force
  # The fleet MCP server, in Claude Code's user config: left alone when it is
  # this fleetctl already, replaced when it is another path. '--' is quoted so
  # PowerShell passes it on to claude (an npm shim is a script).
  $add = "claude mcp add --scope user fleet -- $exe mcp"
  if (Get-Command claude -ErrorAction SilentlyContinue) {
    $ErrorActionPreference = 'Continue'
    $got = (& claude mcp get fleet 2>$null | Out-String)
    if ($got -match ('(?m)Command: ' + [regex]::Escape($exe) + '\s*$')) {
      Write-Host "Claude Code already has the fleet MCP server: $exe mcp"
    } else {
      & claude mcp remove --scope user fleet 2>$null | Out-Null
      & claude mcp add --scope user fleet '--' $exe mcp | Out-Null
      if ($LASTEXITCODE -eq 0) {
        Write-Host "registered the fleet MCP server with Claude Code: $exe mcp"
      } else {
        Write-Host "claude could not register the fleet MCP server; run later:  $add"
      }
    }
    $ErrorActionPreference = 'Stop'
  } else {
    Write-Host "claude was not found: once Claude Code is installed, run  $add"
  }
  Write-Host "fleetctl installed in $dir; open a new terminal to have it on your PATH"
}
`

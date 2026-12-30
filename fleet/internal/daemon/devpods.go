package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// SetDevpods gives the chats their devpods (fleet.yaml devpods). login is an
// account's Claude login by its agent's token_env, read when a devpod needs it.
func (f *Fleet) SetDevpods(chats *agentchat.Manager, login func(tokenEnv string) string) error {
	d := f.cfg.Devpods
	if !d.On() {
		return nil
	}
	spool := f.devpodSpool()
	if err := os.RemoveAll(spool); err != nil { // backups that a restart left on their way: their clients have them
		return err
	}
	if err := os.MkdirAll(spool, 0o700); err != nil {
		return err
	}
	b := access.New(time.Now, func(chat string, r api.Record) {
		if err := f.db.AddDevpodAccess(chat, r); err != nil {
			f.Log("devpod of chat %s: the record of its access: %v", chat, err)
		}
	})
	m := &devpods.Manager{
		Config: devpods.Config{Exec: f.cfg.BuildHosts[d.Host].Exec, Image: d.Image, Max: d.Max, PerAccount: d.PerAccount, Accounts: d.Accounts,
			CPU: d.CPU, CPUShare: d.CPUShare, Processes: d.Processes, MemGB: d.MemGB, DiskGB: d.DiskGB, DNS: d.DNS},
		Docker: target.Exec{},
		Awake:  func(ctx context.Context) bool { return f.EnsureHost(ctx, d.Host) },
		Rooms:  func() []accounts.Account { return f.devpodRooms(login) },
		Login: func(account string) string {
			if who := devpods.OwnerOf(account); who != "" {
				return f.devpodToken(who)
			}
			for n, a := range f.cfg.Agents {
				if a.Account == account && a.TokenEnv != "" && !f.PersonsLogin(n) {
					if l := login(a.TokenEnv); l != "" {
						return l
					}
				}
			}
			return ""
		},
		Use:     f.devpodUse,
		Live:    chats.PodLive,
		Changed: chats.PodChanged,
		Broker:  b,
		Log:     func(format string, args ...any) { f.Log(format, args...) },
	}
	m.Own, m.Doubt = f.ownToken, f.doubtClaudeToken // without claude_tokens too: one that ran on a token goes on without it
	b.Notify = m.Notify
	b.Owner = func(chat string) string {
		if c, ok := chats.Get(chat); ok && c.Ended.IsZero() {
			return strings.ToLower(c.Owner)
		}
		return ""
	}
	agents := chats.Host
	chats.Host = func(agent string) agentchat.Host {
		if agent == agentchat.PodAgent {
			return m
		}
		return agents(agent)
	}
	chats.Pods, f.devpods = m, m
	return nil
}

func (f *Fleet) devpodSpool() string { return filepath.Join(f.cfg.StateDir, "devpods") }

// DevpodSpool is a new file, 0600, for a backup on its way to a devpod.
func (f *Fleet) DevpodSpool() (*os.File, error) { return os.CreateTemp(f.devpodSpool(), "backup-*") }

// Devpods is nil when the fleet has none.
func (f *Fleet) Devpods() *devpods.Manager { return f.devpods }

func (f *Fleet) DevpodRecord(chat string) ([]api.Record, error) { return f.db.DevpodAccess(chat, 200) }

// devpodRooms are the accounts of the agents, each once, that have a login to give.
func (f *Fleet) devpodRooms(login func(string) string) (out []accounts.Account) {
	seen := map[string]bool{}
	for _, r := range f.Status(time.Now()) {
		a := f.cfg.Agents[r.SlotOf]
		if seen[r.Account] || a.TokenEnv == "" || f.PersonsLogin(r.SlotOf) || login(a.TokenEnv) == "" {
			continue
		}
		seen[r.Account] = true
		out = append(out, accounts.Account{Name: r.Account, WeekRoom: r.WeekRoom, Reserved: r.Reserved, Limited: r.Low, SignedOut: !r.SignedOut.IsZero(), SetAside: !r.SetAside.IsZero()})
	}
	return out
}

func (f *Fleet) devpodUse() map[string]*float64 {
	out := map[string]*float64{}
	for _, r := range f.Status(time.Now()) {
		if !r.QuotaAt.IsZero() {
			use := max(r.FiveHour, r.SevenDay)
			out[r.Account] = &use
		}
	}
	return out
}

// DevpodList is GET /v1/devpods.
func (f *Fleet) DevpodList() (api.List, error) {
	if f.devpods == nil {
		return api.List{}, fmt.Errorf("this fleet has no devpods (fleet.yaml devpods)")
	}
	return f.devpods.List(), nil
}

// EndDevpod destroys a person's devpod, for an admin; their chats stay.
func (f *Fleet) EndDevpod(ctx context.Context, owner, by string) error {
	if f.devpods == nil {
		return ErrNoDevpod
	}
	chats, err := f.devpods.Destroy(ctx, owner)
	if err != nil {
		return err
	}
	if len(chats) == 0 {
		return ErrNoDevpod
	}
	f.Log("devpod of %s: ended by %s", owner, by)
	for _, chat := range chats {
		err = errors.Join(err, f.db.AddDevpodAccess(chat, api.Record{Time: time.Now(), Login: by, How: api.Ended}))
	}
	return err
}

// ErrNoDevpod is a person without a devpod now.
var ErrNoDevpod = errors.New("this person has no devpod now")

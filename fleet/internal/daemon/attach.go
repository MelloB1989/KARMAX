package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hostfiles"
	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// sessionShell is the desk, as far as files of its sessions need it.
type sessionShell interface {
	RunShell(ctx context.Context, user string, stdin io.Reader, script string, args ...string) ([]byte, error)
}

// Attach is the files people attach (fleet.yaml files.store), nil when they
// are off. d is the desk, nil without one. Its Over is the caller's to set.
func (f *Fleet) Attach(d sessionShell) *attach.Manager {
	c := f.cfg.Files.Store
	if c == nil {
		return nil
	}
	return &attach.Manager{
		DB:    f.db,
		Store: attach.NewS3(c.Bucket, c.Region, c.Endpoint, attach.CredentialsOf(c.Credentials.Command, c.Credentials.Profile)),
		Conf:  attach.Conf{Prefix: c.Prefix, Limits: fleetapi.FileLimits{MaxBytes: c.MaxBytes, MaxPerMessage: c.MaxPerMessage, Types: c.Types}, MaxSession: c.MaxSessionBytes},
		Log:   func(format string, args ...any) { f.Log(format, args...) },
		URL:   "http://" + f.cfg.Listen,
		Free:  func() int64 { return hostfiles.FreeSpace(os.TempDir()) },
		Desk: func(user string) attach.Shell {
			if d == nil {
				return nil
			}
			return func(ctx context.Context, in io.Reader, script string, args ...string) ([]byte, error) {
				return d.RunShell(ctx, user, in, script, args...)
			}
		},
		Agent: func(slot string) attach.Shell {
			if f.known(slot) != nil {
				return nil
			}
			return func(ctx context.Context, in io.Reader, script string, args ...string) ([]byte, error) {
				return f.slotShell(ctx, slot, in, script, args...)
			}
		},
		Alert: func(text string) {
			go func() {
				_ = panics.Caught("the alert of the file store", f.Log, func() error {
					ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
					defer cancel()
					f.alert(ctx, "files", "fleetd: "+text)
					return nil
				})
			}()
		},
	}
}

// slotShell runs a script in an agent's container as the agent, the way
// fleetctl cp goes.
func (f *Fleet) slotShell(ctx context.Context, slot string, in io.Reader, script string, args ...string) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
	}
	if in == nil {
		in = bytes.NewReader(nil)
	}
	var out bytes.Buffer
	res, err := f.box(slot).Rsh(ctx, append([]string{"sh", "-c", script, "sh"}, args...), in, &atMost{w: &out, left: 64 << 10})
	if err == nil && res.Exit != 0 {
		err = fmt.Errorf("it ended with %d: %.300s", res.Exit, res.Stderr)
	}
	return out.Bytes(), err
}

// AttachToChats has the chats with agents fetch their messages' files from m.
func (f *Fleet) AttachToChats(c *agentchat.Manager, m *attach.Manager) {
	c.FilesMost = m.Conf.MaxSession
	c.File = func(ctx context.Context, id string) (io.ReadCloser, error) {
		x, err := m.DB.File(id)
		if err != nil {
			return nil, err
		}
		s, err := m.Fetch(ctx, x)
		if err != nil {
			return nil, err
		}
		return both{attach.Tar(x, s, "files"), s}, nil
	}
}

// both is a tar and the file it is made of.
type both struct {
	io.ReadCloser
	of io.Closer
}

func (b both) Close() error {
	err := b.ReadCloser.Close()
	if e := b.of.Close(); err == nil {
		err = e
	}
	return err
}

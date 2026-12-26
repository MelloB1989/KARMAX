package fleetctl

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/JuliusBrussee/caveman/proxy/fleetengine"
)

// The engine's defaults in an agent container: its home is on the agent's
// volume, and the recovery store is capped so a long-lived agent cannot fill it.
const (
	engineHome     = "/work/.caveman"
	engineStoreCap = "268435456" // 256 MiB
	engineLogMax   = 4 << 20
)

// engineCmd is `fleetctl engine`: the caveman "Read less" engine, a loopback
// proxy in front of the Anthropic API that trims tool output before the model
// reads it.
func engineCmd(args []string) error {
	const use = "usage: fleetctl engine serve [--listen 127.0.0.1:8787] [--home DIR] [--trim LEVEL] | status | retrieve <ccr_handle> | mcp"
	if len(args) == 0 {
		return errors.New(use)
	}
	engineEnv()
	var listen, home, trim, logPath string
	_, pos, err := flags("engine "+args[0], args[1:], func(fs *flag.FlagSet) {
		fs.StringVar(&listen, "listen", envOr("FLEET_ENGINE_LISTEN", fleetengine.DefaultListen), "loopback host:port")
		fs.StringVar(&home, "home", envOr("CAVEMAN_HOME", engineHome), "engine state directory")
		fs.StringVar(&logPath, "log", "", "append the log to this file (bounded; one .1 kept) instead of stderr")
		fs.StringVar(&trim, "trim", os.Getenv("FLEET_ENGINE_TRIM"), "trim level (off, conservative, balanced, smart_max, aggressive, max)")
	})
	if err != nil {
		return err
	}
	switch args[0] {
	case "serve":
		if !fleetengine.LoopbackListen(listen) {
			return fmt.Errorf("engine serve: --listen %s is not a loopback address", listen)
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var out io.Writer = os.Stderr
		if logPath != "" {
			out = &boundedLog{path: logPath, max: engineLogMax}
		}
		logger := slog.New(slog.NewTextHandler(out, nil))
		return fleetengine.Serve(ctx, fleetengine.Options{Listen: listen, Home: home, TrimLevel: trim, Logger: logger})
	case "status":
		return engineStatus(listen, home)
	case "retrieve":
		if len(pos) != 1 {
			return errors.New("usage: fleetctl engine retrieve <ccr_handle>")
		}
		text, err := fleetengine.Retrieve(home, pos[0])
		if err != nil {
			return fmt.Errorf("engine retrieve: %w", err)
		}
		_, err = os.Stdout.Write(text)
		return err
	case "mcp":
		logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
		return fleetengine.ServeMCP(home, mcpIn, mcpOut, logger)
	}
	return errors.New(use)
}

// engineEnv sets the engine's defaults where the environment leaves them unset.
func engineEnv() {
	for k, v := range map[string]string{"DO_NOT_TRACK": "1", "CAVEMAN_TELEMETRY": "0", "CAVEMAN_CCR_MAX_BYTES": engineStoreCap} {
		if os.Getenv(k) == "" {
			os.Setenv(k, v)
		}
	}
}

func engineStatus(listen, home string) error {
	health := "up"
	if err := fleetengine.Check(context.Background(), listen); err != nil {
		health = "down: " + err.Error()
	}
	fmt.Printf("engine   %s (%s)\n", health, listen)
	fmt.Printf("version  caveman %s\n", fleetengine.Version)
	fmt.Printf("home     %s\n", home)
	report, err := fleetengine.StoreReport(home)
	switch {
	case err != nil:
		fmt.Printf("store    unreadable: %v\n", err)
	case !report.Exists:
		fmt.Printf("store    %s (none yet)\n", report.Path)
	default:
		fmt.Printf("store    %s: %d of %d bytes\n", report.Path, report.FileBytes, report.MaxPayloadBytes)
	}
	if health != "up" {
		return errors.New("engine is down")
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// boundedLog appends to path and, past max bytes, moves it to path.1 and
// starts again, so the log never holds more than about 2*max.
type boundedLog struct {
	mu   sync.Mutex
	path string
	max  int64
	f    *os.File
	size int64
}

func (l *boundedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f != nil && l.size+int64(len(p)) > l.max {
		l.f.Close()
		l.f = nil
		_ = os.Rename(l.path, l.path+".1")
	}
	if l.f == nil {
		f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return 0, err
		}
		st, _ := f.Stat()
		l.f, l.size = f, 0
		if st != nil {
			l.size = st.Size()
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

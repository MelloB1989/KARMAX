package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/resources"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

// probeCmd is what shipping asks a new binary before it trusts it. It never
// builds the runtime: that is what would resume tasks, open channels and send
// what is waiting in the copied database.
func probeCmd() *cobra.Command {
	var db string
	var limit time.Duration
	cmd := &cobra.Command{
		Use:   "probe",
		Short: "Check that this binary could run here, on a copy of the database",
		Long: "Copies the database, migrates the copy, checks the config, serves the API on a free local port,\n" +
			"asks it for its health and exits. It uses a data directory of its own, no credentials and no\n" +
			"network, and leaves the running daemon and its database alone.",
		Args: cobra.NoArgs,
		// Not the root's: that one loads the daemon's .env, and its secrets.
		PersistentPreRun: func(*cobra.Command, []string) {},
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), limit)
			defer cancel()
			tidyProbes(time.Now())
			dir, err := os.MkdirTemp("", probeDir)
			if err != nil {
				return err
			}
			done := make(chan error, 1)
			go func() { done <- runProbe(ctx, findConfig(), db, dir, cmd.OutOrStdout()) }()
			select {
			case err = <-done:
			case <-ctx.Done():
				err = fmt.Errorf("the probe did not finish within %s", limit)
			}
			// Here, so that a probe that hangs leaves no copy either.
			return errors.Join(err, os.RemoveAll(dir))
		},
	}
	cmd.Flags().StringVar(&db, "database", "", "the SQLite database to copy (default: the one in the config)")
	cmd.Flags().DurationVar(&limit, "timeout", 5*time.Minute, "give up after this long")
	return cmd
}

const probeDir = "karmax-probe-"

// tidyProbes removes the copies of probes that were killed.
func tidyProbes(now time.Time) {
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), probeDir+"*"))
	for _, dir := range left {
		if info, err := os.Lstat(dir); err == nil && info.IsDir() && now.Sub(info.ModTime()) > 24*time.Hour {
			_ = os.RemoveAll(dir)
		}
	}
}

// roomFor refuses to copy a database where the copy, and what migrating it
// writes, would fill the disk.
func roomFor(db, dir string) error {
	path, err := store.SQLiteFile(db)
	if err != nil {
		return err
	}
	var size int64
	for _, f := range []string{path, path + "-wal"} {
		if info, err := os.Stat(f); err == nil {
			size += info.Size()
		}
	}
	_, free, err := resources.DiskSpace(dir)
	if err != nil {
		return nil // cannot say; the copy fails by itself
	}
	if need := (size+size/2)>>20 + 64; free < need {
		return fmt.Errorf("a copy needs %d MB in %s and %d MB are free", need, dir, free)
	}
	return nil
}

func runProbe(ctx context.Context, cfgFile, db, dir string, out io.Writer) (err error) {
	cfgFile, err = filepath.Abs(cfgFile)
	if err != nil {
		return err
	}
	if db == "" {
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("config: %w", err)
		}
		db = cfg.DatabaseDSN()
	}
	if err := probeEnv(cfgFile, dir); err != nil {
		return fmt.Errorf("config: %w", err)
	}

	cfg, err := config.Load(cfgFile)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	copied := filepath.Join(dir, "karmax.db")
	if err := roomFor(db, dir); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if err := store.CopySQLite(db, copied); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	before, err := store.SQLiteSchema(copied)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	cfg.Karmax.DataDir, cfg.Database.URL = dir, copied
	// An install id of its own, where the daemon keeps one, so nothing here
	// can pass for the install it was copied from.
	b := make([]byte, 28)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	token, install := hex.EncodeToString(b[:16]), hex.EncodeToString(b[16:])
	if err := os.WriteFile(filepath.Join(dir, ".install-id"), []byte(install+"\n"), 0o600); err != nil {
		return err
	}

	// Twice: every start after the first meets a schema already migrated.
	log := zap.NewNop()
	st, err := store.New(copied, log)
	if err != nil {
		return fmt.Errorf("database: migrate the copy: %w", err)
	}
	if err := st.Close(); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	if st, err = store.New(copied, log); err != nil {
		return fmt.Errorf("database: open the migrated copy: %w", err)
	}
	defer st.Close()
	after, err := st.SchemaOf()
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}

	var asked atomic.Int64
	gitloom, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	fake := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		http.Error(w, "this is a probe", http.StatusServiceUnavailable)
	})}
	go func() { _ = fake.Serve(gitloom) }()
	defer fake.Close()
	mem := memory.NewFactory(filepath.Join(dir, "memory"), st, log)
	mem.UseGitLoom(memory.GitLoomConfig{APIKey: "probe", BaseURL: "http://" + gitloom.Addr().String(), Namespace: "probe"})
	defer mem.StopAll()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	events := bus.NewLog(st, store.DefaultWorkspace, log)
	srv := api.New(ln.Addr().String(), ln.Addr().(*net.TCPAddr).Port, token, "", agent.NewRegistry(events, st, log),
		st, scheduler.New(st, events, log), mem, cfg, log)
	web := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = web.Serve(ln) }()
	defer web.Close()

	if err := probeAPI(ctx, "http://"+ln.Addr().String(), token); err != nil {
		return fmt.Errorf("api: %w", err)
	}
	if n := asked.Load(); n != 0 {
		return fmt.Errorf("memory was asked %d times by a daemon doing nothing", n)
	}
	if before != after {
		// Read by karmax-ship, which then keeps the database first.
		fmt.Fprintln(out, "schema changed")
	}
	fmt.Fprintln(out, marksNotApplied)
	fmt.Fprintf(out, "probe ok: config checked, database copied and migrated, API answered (version %s, install %s)\n", Version, install)
	return nil
}

// probeEnv leaves the process nothing of the environment it was started with
// but the search path. Variables the config names are given a 0, which is a
// number and a name alike, so the config's shape is still checked.
func probeEnv(cfgFile, dir string) error {
	path := os.Getenv("PATH")
	raw, err := os.ReadFile(cfgFile)
	if err != nil {
		return err
	}
	os.Clearenv()
	os.Expand(string(raw), func(name string) string {
		_ = os.Setenv(name, "0")
		return ""
	})
	var errs []error
	for k, v := range map[string]string{"PATH": path, "HOME": dir, "TMPDIR": dir, "KARMAX_DATA_DIR": dir, "KARMAX_RECIPES_DIR": filepath.Join(dir, "recipes")} {
		errs = append(errs, os.Setenv(k, v))
	}
	return errors.Join(errs...)
}

// probeAPI asks for the daemon's health, and for something behind the token
// that is read from the database, with it and without.
func probeAPI(ctx context.Context, base, token string) error {
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: nil}}
	get := func(path, token string, want int) (map[string]any, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			return nil, fmt.Errorf("%s answered %s, not %d", path, res.Status, want)
		}
		var body map[string]any
		if want == http.StatusOK {
			err = json.NewDecoder(res.Body).Decode(&body)
		}
		return body, err
	}
	health, err := get("/api/ping", "", http.StatusOK)
	if err != nil {
		return err
	}
	if health["service"] != "karmax" {
		return fmt.Errorf("/api/ping answered as %v", health["service"])
	}
	if _, err := get("/api/notifications", token, http.StatusOK); err != nil {
		return err
	}
	_, err = get("/api/notifications", "", http.StatusUnauthorized)
	return err
}

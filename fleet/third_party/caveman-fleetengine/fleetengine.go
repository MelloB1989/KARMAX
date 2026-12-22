// Package fleetengine runs the Caveman compress proxy inside a fleet agent
// container. It is NOT part of upstream Caveman: it was added for the fleet
// (see third_party/caveman/FLEET-CHANGES.md in the fleet repository).
//
// It is the standalone serve path of cmd/caveman-proxy with everything that
// dials anywhere but the Anthropic API left out: no Cloud link, routing,
// telemetry or usage upload, learn, cache warming, provider logins, framework
// middleware or native runtime socket. Requests reach only the Anthropic
// routes, and the upstream client refuses any host but the configured
// Anthropic one.
package fleetengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/JuliusBrussee/caveman/engine"
	"github.com/JuliusBrussee/caveman/engine/ccr"
	"github.com/JuliusBrussee/caveman/mcp"
	"github.com/JuliusBrussee/caveman/proxy/internal/config"
	"github.com/JuliusBrussee/caveman/proxy/internal/nativeruntime"
	"github.com/JuliusBrussee/caveman/proxy/internal/securehome"
	"github.com/JuliusBrussee/caveman/proxy/internal/standalone"
	"github.com/JuliusBrussee/caveman/proxy/internal/store"
	"gopkg.in/yaml.v3"
)

// Version is the vendored Caveman release.
const Version = "v5.1.0"

// DefaultListen is where Serve binds when Options.Listen is empty.
const DefaultListen = "127.0.0.1:8787"

// DefaultUpstream is the only provider the engine forwards to.
const DefaultUpstream = "https://api.anthropic.com"

// MCPServerName is the name the recovery MCP server is registered under; the
// gateway exempts mcp__caveman__caveman_retrieve results from compression.
const MCPServerName = "caveman"

// Options configures Serve.
type Options struct {
	Listen    string // loopback host:port; DefaultListen when empty
	Home      string // state directory (recovery store, spend store)
	TrimLevel string // trim-2 level; Caveman's default when empty
	Upstream  string // Anthropic base URL; DefaultUpstream when empty
	// HTTPClient carries upstream requests. Nil builds Caveman's SSRF-guarded
	// client, limited to the Upstream host.
	HTTPClient *http.Client
	Logger     *slog.Logger
	// Ready, when set, is called with the bound address once the listener is up.
	Ready func(addr string)
}

// LoopbackListen reports whether addr binds only the local machine.
func LoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Serve runs the engine until ctx ends, then drains in-flight requests.
func Serve(ctx context.Context, opts Options) error {
	if opts.Listen == "" {
		opts.Listen = DefaultListen
	}
	if !LoopbackListen(opts.Listen) {
		return fmt.Errorf("listen %s: the engine binds loopback only", opts.Listen)
	}
	if opts.Upstream == "" {
		opts.Upstream = DefaultUpstream
	}
	upstream, err := url.Parse(opts.Upstream)
	if err != nil || upstream.Host == "" {
		return fmt.Errorf("upstream %q is not a URL", opts.Upstream)
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if err := prepareHome(opts.Home); err != nil {
		return err
	}
	cfgPath, err := writeConfig(opts)
	if err != nil {
		return err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("engine config: %w", err)
	}

	spend, err := store.Open(filepath.Join(opts.Home, "caveman.db"), logger)
	if err != nil {
		return fmt.Errorf("spend store: %w", err)
	}
	defer spend.Close()

	sOpts := standalone.Options{Logger: logger, RecoveryViaMCP: true, AsyncRecord: true}
	recovery, err := ccr.Open(StorePath(opts.Home))
	if err == nil {
		recovery.SetLogger(logger)
		defer recovery.Close()
		key, kerr := nativeruntime.LoadOrCreateSessionKey(opts.Home)
		if kerr != nil {
			logger.Warn("session key unavailable; passing requests through", "error", kerr)
			recovery = nil
		} else {
			sOpts.SessionMarkerKey = key
		}
	} else {
		logger.Warn("recovery store unavailable; passing requests through", "error", err)
		recovery = nil
	}
	if recovery != nil && cfg.Mode == "compress" {
		sOpts.Compressor = standalone.NewEngineCompressorWithTrimLevel(recovery, logger, cfg.TrimLevel)
		sOpts.PrefixCache = spend
	}
	sOpts.HTTPClient = opts.HTTPClient
	if sOpts.HTTPClient == nil {
		sOpts.HTTPClient = standalone.StandaloneHTTPClient(cfg, 0)
	}
	sOpts.HTTPClient = OnlyHost(sOpts.HTTPClient, upstream.Host)

	server := standalone.New(cfg, spend, sOpts)
	srv := &http.Server{
		Handler:           AnthropicOnly(server.Handler()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 20,
	}
	listener, err := net.Listen("tcp", opts.Listen)
	if err != nil {
		_ = server.Close()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	maintenance := make(chan struct{})
	go func() {
		defer close(maintenance)
		spend.RunCacheComponentMaintenance(ctx)
	}()
	if recovery != nil {
		go func() {
			if report, err := recovery.CheckIntegrityOnce(Version); err != nil {
				logger.Warn("recovery store integrity check failed to run", "error", err)
			} else if report.Result == ccr.IntegrityDamaged {
				logger.Warn("recovery store damaged; writes refused", "findings", report.Findings)
			}
		}()
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(listener) }()
	logger.Info("engine listening", "addr", listener.Addr().String(), "mode", cfg.Mode, "trim_level", cfg.TrimLevel, "upstream", upstream.Host, "version", Version)
	if opts.Ready != nil {
		opts.Ready(listener.Addr().String())
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-served:
	}
	cancel()
	_ = srv.Shutdown(context.Background())
	_ = server.Close()
	<-maintenance
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	return nil
}

// StorePath is the recovery store under home.
func StorePath(home string) string { return filepath.Join(home, "ccr.db") }

func prepareHome(home string) error {
	if home == "" {
		return errors.New("engine home is not set")
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	_ = securehome.Restrict(home)
	return nil
}

// writeConfig pins the settings Serve runs with in a caveman.yaml of its own;
// Caveman's CAVEMAN_* environment overrides still apply on top.
func writeConfig(opts Options) (string, error) {
	cfg := map[string]any{
		"mode":           "compress",
		"listen":         opts.Listen,
		"upstream_proxy": "env",
		"providers":      map[string]any{"anthropic": map[string]any{"base_url": strings.TrimRight(opts.Upstream, "/")}},
	}
	if opts.TrimLevel != "" {
		cfg["trim_level"] = opts.TrimLevel
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		return "", err
	}
	path := filepath.Join(opts.Home, "fleet-engine.yaml")
	return path, os.WriteFile(path, raw, 0o600)
}

// anthropicPaths are the routes the engine serves besides health; every other
// path is a local 404 and never reaches an upstream.
var anthropicPaths = []string{"/v1/messages", "/v1/models", "/v1/oauth/token"}

// AnthropicOnly lets through health checks and the Anthropic API routes.
func AnthropicOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/health/live" || p == "/health/ready" {
			next.ServeHTTP(w, r)
			return
		}
		for _, prefix := range anthropicPaths {
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				next.ServeHTTP(w, r)
				return
			}
		}
		http.NotFound(w, r)
	})
}

// OnlyHost returns a copy of client whose requests to any host but host fail
// before dialing.
func OnlyHost(client *http.Client, host string) *http.Client {
	c := *client
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	c.Transport = hostGuard{host: strings.ToLower(host), next: base}
	return &c
}

type hostGuard struct {
	host string
	next http.RoundTripper
}

func (g hostGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.ToLower(r.URL.Host) != g.host {
		return nil, fmt.Errorf("engine: upstream host %q is not allowed", r.URL.Host)
	}
	return g.next.RoundTrip(r)
}

// Retrieve returns the original text behind a recovery handle.
func Retrieve(home, handle string) ([]byte, error) {
	recovery, err := ccr.Open(StorePath(home))
	if err != nil {
		return nil, err
	}
	defer recovery.Close()
	return engine.New(recovery, nil).Retrieve(strings.TrimSpace(handle))
}

// Health is what Check reports about a running engine.
type Health struct {
	OK      bool   `json:"ok"`
	Service string `json:"service"`
}

// Check asks the engine at addr whether it is live.
func Check(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/health/live", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var h Health
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&h) != nil || !h.OK {
		return fmt.Errorf("engine at %s is not healthy (HTTP %d)", addr, resp.StatusCode)
	}
	return nil
}

// StoreReport describes the recovery store under home without opening it for
// writes.
func StoreReport(home string) (ccr.StoreReport, error) {
	budget, err := ccr.BudgetFromEnv()
	if err != nil {
		return ccr.StoreReport{}, err
	}
	return ccr.InspectStore(StorePath(home), budget, false)
}

// ServeMCP serves the recovery tool (caveman_retrieve) over stdio MCP.
func ServeMCP(home string, in io.Reader, out io.Writer, logger *slog.Logger) error {
	recovery, err := ccr.Open(StorePath(home))
	if err != nil {
		return err
	}
	defer recovery.Close()
	var tools []mcp.Tool
	for _, t := range mcp.EngineTools(engine.New(recovery, nil), logger) {
		if t.Name == mcp.ToolRetrieve {
			tools = append(tools, t)
		}
	}
	return mcp.NewServerVersion(MCPServerName, Version, tools, logger).Serve(in, out)
}

package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

type WebhookServer struct {
	router *chi.Mux
	bus    *bus.Log
	routes map[string]WebhookRoute
	store  *store.Store
	log    *zap.Logger
	addr   string
	server *http.Server
	mu     sync.RWMutex
	once   map[string]bool // paths given to SameBodyOnce
	now    func() time.Time
}

func New(addr string, b *bus.Log, s *store.Store, log *zap.Logger) *WebhookServer {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)
	r.Use(middleware.RealIP)

	return &WebhookServer{
		router: r,
		bus:    b,
		routes: make(map[string]WebhookRoute),
		store:  s,
		log:    log,
		addr:   addr,
		now:    time.Now,
	}
}

func (s *WebhookServer) AddRoute(route WebhookRoute) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if route.Path == "" {
		return fmt.Errorf("route path is required")
	}
	if route.Method == "" {
		route.Method = "POST"
	}

	s.routes[route.Path] = route

	s.router.HandleFunc(route.Path, s.handleWebhook)
	s.log.Info("webhook route registered", zap.String("path", route.Path), zap.String("method", route.Method))
	return nil
}

// sameBodyWindow is how long the same body again is a resend, on a route that
// opted in.
const sameBodyWindow = time.Minute

// SameBodyOnce opts routes in, by path: there a webhook without a delivery id
// is a resend when the same request (requestHash) came within the last minute.
// Anywhere else it is always a new event. Whoever adds the route, config or
// loop, it counts. A real event that repeats one of the last minute is dropped
// too: of open, shut and open again, the third is lost.
func (s *WebhookServer) SameBodyOnce(paths []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.once = make(map[string]bool, len(paths))
	for _, p := range paths {
		s.once[p] = true
	}
}

// AddHandler mounts a raw HTTP handler at pattern (all methods). Used by comms
// channels (e.g. WhatsApp/wacli) that receive provider webhooks and translate
// them into inbound messages rather than generic bus events.
func (s *WebhookServer) AddHandler(pattern string, h http.HandlerFunc) {
	s.router.HandleFunc(pattern, h)
	s.log.Info("webhook handler registered", zap.String("pattern", pattern))
}

func (s *WebhookServer) Start(ctx context.Context) error {
	s.server = &http.Server{
		Addr:    s.addr,
		Handler: s.router,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.server.Shutdown(shutdownCtx)
	}()

	s.log.Info("webhook server starting", zap.String("addr", s.addr))
	if err := s.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (s *WebhookServer) Stop() {
	if s.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.server.Shutdown(ctx)
	}
}

func (s *WebhookServer) handleWebhook(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path

	s.mu.RLock()
	route, ok := s.routes[path]
	once := s.once[path]
	s.mu.RUnlock()

	if !ok {
		http.NotFound(w, r)
		return
	}

	if route.Method != "*" && !strings.EqualFold(route.Method, r.Method) {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	if err != nil {
		s.log.Error("read webhook body", zap.Error(err))
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	signed := route.Secret != "" && route.SignatureHeader != ""
	if signed {
		sig := r.Header.Get(route.SignatureHeader)
		if !verifyHMAC(body, route.Secret, sig) {
			s.log.Warn("webhook signature verification failed", zap.String("path", path))
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
	}

	headers := make(map[string]string)
	for k, v := range r.Header {
		if len(v) > 0 {
			headers[k] = v[0]
		}
	}

	eventID, named := deliveryID(path, r.Header, body)
	if !named && once {
		eventID, err = s.store.WebhookBodyEvent(requestHash(r, body), eventID, s.now(), sameBodyWindow)
		if err != nil {
			s.log.Error("webhook could not be checked for a resend", zap.String("path", path), zap.Error(err))
			http.Error(w, "could not record the event", http.StatusInternalServerError)
			return
		}
	}

	s.store.SaveWebhookEvent(store.StoredWebhookEvent{
		ID:         eventID,
		Route:      path,
		Method:     r.Method,
		Headers:    fmt.Sprintf("%v", headers),
		Body:       string(body),
		Dispatched: true,
	})

	evt := bus.NewEvent(bus.EventWebhookFired, route.AgentID, map[string]any{
		"webhook_id": eventID,
		"route":      path,
		"method":     r.Method,
		"headers":    headers,
		"body":       string(body),

		bus.PayloadSenderVerified: signed,
	}).By(bus.Signed(signed))
	evt.ID = eventID // a resend is the same event, which the log keeps once

	if route.BusEvent != "" {
		evt.Kind = bus.EventKind(route.BusEvent)
	}

	// A 200 before the event is durable means the caller never retries.
	if err := s.bus.Publish(evt); err != nil {
		s.log.Error("webhook event could not be recorded",
			zap.String("path", path), zap.Error(err))
		http.Error(w, "could not record the event", http.StatusInternalServerError)
		return
	}

	s.log.Info("webhook received", zap.String("path", path), zap.String("method", r.Method))

	if route.Response != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(route.Response)
	} else {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"id":     eventID,
		})
	}
}

// deliveryHeaders carry an id a sender repeats when it sends a webhook again.
var deliveryHeaders = []string{"Idempotency-Key", "Webhook-Id", "Svix-Id", "X-GitHub-Delivery", "X-Shopify-Webhook-Id"}

// deliveryID names a delivery: the same for a resend, and new for one whose
// sender gives it no id (named is false). The body counts too, so that two
// events sent under one id stay two.
func deliveryID(path string, h http.Header, body []byte) (id string, named bool) {
	for _, name := range deliveryHeaders {
		if id := strings.TrimSpace(h.Get(name)); id != "" {
			return uuid.NewSHA1(uuid.NameSpaceURL, []byte(path+"\x00"+name+"\x00"+id+"\x00"+string(body))).String(), true
		}
	}
	return uuid.New().String(), false
}

// redeliveryHeaders are those a mere redelivery changes: the connection and the
// address it came from, the date, tracing, the count of tries, and signatures
// made over the time of sending, with that time. Every other header tells
// events apart, X-Request-Id among them, for it may be the sender's only id: in
// doubt an event runs twice and is never dropped.
var redeliveryHeaders = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Connection": true, "Content-Length": true, "Transfer-Encoding": true,
	"Via": true, "X-Forwarded-For": true, "X-Real-Ip": true, "True-Client-Ip": true, "Cf-Connecting-Ip": true, "Cf-Ray": true,
	"Date": true,

	"Traceparent": true, "Tracestate": true, "B3": true, "X-B3-Traceid": true, "X-B3-Spanid": true, "X-B3-Parentspanid": true,
	"X-B3-Sampled": true, "X-Amzn-Trace-Id": true, "X-Cloud-Trace-Context": true, "Uber-Trace-Id": true, "Sentry-Trace": true,
	"X-Datadog-Trace-Id": true, "X-Datadog-Parent-Id": true, "X-Datadog-Sampling-Priority": true,

	"X-Slack-Retry-Num": true, "X-Slack-Retry-Reason": true,

	"Webhook-Timestamp": true, "Webhook-Signature": true, "Svix-Timestamp": true, "Svix-Signature": true,
	"X-Slack-Request-Timestamp": true, "X-Slack-Signature": true, "Stripe-Signature": true, "Paddle-Signature": true,
	"X-Signature-Timestamp": true, "X-Signature-Ed25519": true, "X-Zm-Request-Timestamp": true, "X-Zm-Signature": true,
}

// requestHash is the same for two requests that differ in nothing but
// redeliveryHeaders.
func requestHash(r *http.Request, body []byte) string {
	h := sha256.New()
	// Each part goes in with its length, so that no two requests read alike.
	add := func(part string) { fmt.Fprintf(h, "%d:%s", len(part), part) }
	for _, part := range []string{r.Method, r.Host, r.URL.Path, r.URL.RawQuery, string(body)} {
		add(part)
	}
	for _, name := range slices.Sorted(maps.Keys(r.Header)) {
		if redeliveryHeaders[name] {
			continue
		}
		add(name)
		fmt.Fprintf(h, "%d:", len(r.Header[name]))
		for _, v := range r.Header[name] {
			add(v)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func verifyHMAC(body []byte, secret, signature string) bool {
	if signature == "" {
		return false
	}

	signature = strings.TrimPrefix(signature, "sha256=")

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))

	return hmac.Equal([]byte(expected), []byte(signature))
}

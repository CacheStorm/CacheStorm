package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/pprof"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cachestorm/cachestorm/internal/acl"
	"github.com/cachestorm/cachestorm/internal/cluster"
	"github.com/cachestorm/cachestorm/internal/command"
	"github.com/cachestorm/cachestorm/internal/logger"
	"github.com/cachestorm/cachestorm/internal/store"
	"github.com/cachestorm/cachestorm/internal/version"
)

// pprof wrapper functions to match http.HandlerFunc signature
func pprofIndex(w http.ResponseWriter, r *http.Request)   { pprof.Index(w, r) }
func pprofCmdline(w http.ResponseWriter, r *http.Request) { pprof.Cmdline(w, r) }
func pprofProfile(w http.ResponseWriter, r *http.Request) { pprof.Profile(w, r) }
func pprofSymbol(w http.ResponseWriter, r *http.Request)  { pprof.Symbol(w, r) }
func pprofTrace(w http.ResponseWriter, r *http.Request)   { pprof.Trace(w, r) }

type HTTPConfig struct {
	Enabled    bool   `yaml:"enabled" default:"true"`
	Bind       string `yaml:"bind"`
	Port       int    `yaml:"port" default:"8080"`
	Password   string `yaml:"password"`
	CORSOrigin string `yaml:"cors_origin"` // empty or "*" = allow all, specific origin for production
	// RateLimit requests per RateWindow are allowed per client IP; zero
	// values fall back to 100 per minute.
	RateLimit  int
	RateWindow time.Duration
	// Protected refuses requests from non-loopback clients while neither
	// the HTTP password nor requirepass is set.
	Protected bool
}

type HTTPServer struct {
	ctx         context.Context
	cancel      context.CancelFunc
	store       *store.Store
	router      *command.Router
	server      *http.Server
	started     time.Time
	config      *HTTPConfig
	connCount   func() int64 // callback to get active connection count
	sessions    *sessionStore
	rateLimiter *rateLimiter
	ready       atomic.Bool
	// dbs, when set, holds every database: the API serves database 0 of it
	// (resolved per request, so it follows a SWAPDB), and commands run
	// through it can reach the others (FLUSHALL, MOVE, SWAPDB).
	dbs *store.Databases
	// srv, when set, is the server the API belongs to: its writes take the
	// write gate, are refused on a read-only replica, and are recorded in the
	// AOF and the replication stream.
	srv *Server
}

// restWrite runs a write of the REST API, which changes the store directly,
// under the write gate, and records cmds, its equivalent in commands, in the
// AOF and the replication stream. It reports false, after answering, when a
// read-only replica refuses it.
func (h *HTTPServer) restWrite(w http.ResponseWriter, keys []string, apply func() []command.ExecutedCommand) bool {
	if h.srv == nil {
		apply()
		return true
	}
	if h.srv.repl.ReadOnly() {
		h.writeError(w, http.StatusForbidden, readOnlyReplicaError)
		return false
	}
	var hold *gateHold
	if len(keys) == 1 {
		hold = h.srv.gate.acquireKey(keys[0])
	} else {
		hold = &gateHold{g: &h.srv.gate, exclusive: true}
		hold.lock()
	}
	defer hold.unlock()
	if err := h.srv.persistenceError(); err != nil {
		h.writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	if err := h.srv.recordWrites(apply()); err != nil {
		h.writeError(w, http.StatusServiceUnavailable, err.Error())
		return false
	}
	return true
}

type sessionStore struct {
	tokens map[string]time.Time // token -> expiry
	users  map[string]string    // token -> ACL username ("" = shared-password session, default user)
	mu     sync.RWMutex
}

func newSessionStore() *sessionStore {
	return &sessionStore{tokens: make(map[string]time.Time), users: make(map[string]string)}
}

// Bind attaches an ACL identity to a session token. Shared-password sessions
// are never bound and keep the default-user behaviour.
func (s *sessionStore) Bind(token, username string) {
	s.mu.Lock()
	if _, ok := s.tokens[token]; ok {
		s.users[token] = username
	}
	s.mu.Unlock()
}

// User returns the ACL username bound to the token, or "" for a user-less
// session or an unknown token.
func (s *sessionStore) User(token string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.users[token]
}

func (s *sessionStore) Create() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	token := hex.EncodeToString(b)
	s.mu.Lock()
	s.tokens[token] = time.Now().Add(24 * time.Hour)
	s.mu.Unlock()
	return token, nil
}

func (s *sessionStore) Valid(token string) bool {
	s.mu.RLock()
	expiry, ok := s.tokens[token]
	s.mu.RUnlock()
	if !ok {
		return false
	}
	if time.Now().After(expiry) {
		s.mu.Lock()
		delete(s.tokens, token)
		delete(s.users, token)
		s.mu.Unlock()
		return false
	}
	return true
}

func (s *sessionStore) Cleanup() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for token, expiry := range s.tokens {
		if now.After(expiry) {
			delete(s.tokens, token)
			delete(s.users, token)
		}
	}
}

type rateLimiter struct {
	mu       sync.Mutex
	requests map[string][]time.Time
	limit    int
	window   time.Duration
}

func rateLimitOrDefault(limit int, window time.Duration) (int, time.Duration) {
	if limit <= 0 {
		limit = 100
	}
	if window <= 0 {
		window = time.Minute
	}
	return limit, window
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{
		requests: make(map[string][]time.Time),
		limit:    limit,
		window:   window,
	}
}

func (rl *rateLimiter) Allow(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-rl.window)

	// Remove expired entries
	reqs := rl.requests[ip]
	valid := reqs[:0]
	for _, t := range reqs {
		if t.After(cutoff) {
			valid = append(valid, t)
		}
	}

	if len(valid) >= rl.limit {
		rl.requests[ip] = valid
		return false
	}

	rl.requests[ip] = append(valid, now)
	return true
}

// Cleanup removes IPs with no recent activity to prevent unbounded map growth.
func (rl *rateLimiter) Cleanup() {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	cutoff := time.Now().Add(-rl.window)
	for ip, reqs := range rl.requests {
		active := false
		for _, t := range reqs {
			if t.After(cutoff) {
				active = true
				break
			}
		}
		if !active {
			delete(rl.requests, ip)
		}
	}
}

// db0 returns the database the HTTP API serves: database 0.
func (h *HTTPServer) db0() *store.Store {
	if h.dbs != nil {
		return h.dbs.DB(0)
	}
	return h.store
}

func NewHTTPServer(s *store.Store, router *command.Router, cfg *HTTPConfig) *HTTPServer {
	ctx, cancel := context.WithCancel(context.Background())
	h := &HTTPServer{
		ctx:         ctx,
		cancel:      cancel,
		store:       s,
		router:      router,
		started:     time.Now(),
		config:      cfg,
		sessions:    newSessionStore(),
		rateLimiter: newRateLimiter(rateLimitOrDefault(cfg.RateLimit, cfg.RateWindow)),
	}

	mux := http.NewServeMux()

	mux.HandleFunc("/api/health", h.handleHealth)
	mux.HandleFunc("/api/ready", h.handleReady)
	mux.HandleFunc("/api/info", h.authMiddleware(h.handleInfo))
	mux.HandleFunc("/api/metrics", h.authMiddleware(h.handleMetrics))
	mux.HandleFunc("/api/keys", h.authMiddleware(h.handleKeys))
	mux.HandleFunc("/api/key/", h.authMiddleware(h.handleKey))
	mux.HandleFunc("/api/tags", h.authMiddleware(h.handleTags))
	mux.HandleFunc("/api/tag/", h.authMiddleware(h.handleTag))
	mux.HandleFunc("/api/invalidate/", h.authMiddleware(h.handleInvalidate))
	mux.HandleFunc("/api/cluster", h.authMiddleware(h.handleCluster))
	mux.HandleFunc("/api/cluster/join", h.authMiddleware(h.handleClusterJoin))
	mux.HandleFunc("/api/execute", h.authMiddleware(h.handleExecute))
	mux.HandleFunc("/api/slowlog", h.authMiddleware(h.handleSlowlog))
	mux.HandleFunc("/api/stats", h.authMiddleware(h.handleStats))
	mux.HandleFunc("/api/login", h.handleLogin)

	// pprof endpoints for production debugging (auth-protected)
	mux.HandleFunc("/debug/pprof/", h.authMiddleware(pprofIndex))
	mux.HandleFunc("/debug/pprof/cmdline", h.authMiddleware(pprofCmdline))
	mux.HandleFunc("/debug/pprof/profile", h.authMiddleware(pprofProfile))
	mux.HandleFunc("/debug/pprof/symbol", h.authMiddleware(pprofSymbol))
	mux.HandleFunc("/debug/pprof/trace", h.authMiddleware(pprofTrace))

	mux.HandleFunc("/", h.handleStatic)

	h.server = &http.Server{
		Addr:              net.JoinHostPort(cfg.Bind, strconv.Itoa(cfg.Port)),
		Handler:           h.corsMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1MB - prevents large header DoS
	}

	return h
}

// browserRequestRefused guards the API against requests a web page makes
// through a visitor's browser, the cross-protocol attack Redis guards its
// port against. A page on another origin can send a "simple" POST, one with
// a text/plain body or none, without a preflight, and the browser delivers
// it: the API would run /api/execute or /api/invalidate for it. Such a
// request carries an Origin header, so a state-changing request from an
// origin other than the API's own or the configured cors_origin is refused.
// A page can also rebind its own host name to 127.0.0.1 and read the API as
// same-origin; while the API needs no credentials, a loopback request must
// therefore name the server by address or as localhost, not by another
// host name. It returns why a request is refused, or "".
func (h *HTTPServer) browserRequestRefused(r *http.Request) string {
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	default:
		if origin := r.Header.Get("Origin"); origin != "" && !h.originAllowed(origin, r.Host) {
			return "cross-origin request refused"
		}
	}
	if h.config.Password == "" && (h.router == nil || h.router.RequirePass() == "") && isLoopbackAddr(r.RemoteAddr) && !loopbackHostName(r.Host) {
		return "unauthenticated API reached through host name " + strconv.Quote(r.Host) + " refused; use the server's address or localhost"
	}
	return ""
}

// originAllowed reports whether a browser request from origin may change
// state: it is the API's own origin (host) or the configured cors_origin.
func (h *HTTPServer) originAllowed(origin, host string) bool {
	if cors := h.config.CORSOrigin; cors == "*" || (cors != "" && origin == cors) {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, host)
}

// loopbackHostName reports whether a Host header names the server in a way a
// DNS rebinding page cannot: an IP address, or localhost.
func loopbackHostName(host string) bool {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.TrimSuffix(strings.Trim(name, "[]"), ".")
	return name == "" || strings.EqualFold(name, "localhost") || net.ParseIP(name) != nil
}

func (h *HTTPServer) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := h.config.CORSOrigin
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusOK)
			return
		}

		if msg := h.browserRequestRefused(r); msg != "" {
			h.writeError(w, http.StatusForbidden, msg)
			return
		}

		// Rate limiting
		ip := r.RemoteAddr
		if idx := strings.LastIndex(ip, ":"); idx != -1 {
			ip = ip[:idx]
		}
		if !h.rateLimiter.Allow(ip) {
			h.writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}

		// Limit request body to 10MB to prevent resource exhaustion
		r.Body = http.MaxBytesReader(w, r.Body, 10<<20)

		next.ServeHTTP(w, r)
	})
}

// aclIdentityContextKey carries the ACL user that authMiddleware resolved
// for the request.
type aclIdentityContextKey struct{}

// httpAuthedContextKey records that authMiddleware actually authenticated
// this request (shared password, ACL identity, or session). With HTTP auth
// disabled no request carries it, so ExecuteHTTP's requirepass gate can
// refuse anonymous commands exactly like the TCP path does.
type httpAuthedContextKey struct{}

// aclIdentityFromRequest resolves per-user ACL credentials from the request:
// HTTP Basic (username:password), or a Bearer token of the same shape as
// issued by /api/login with a username. It reports presented=false when the
// request carries no ACL credentials at all; presented credentials must
// validate, and the caller must refuse the request when they do not.
func (h *HTTPServer) aclIdentityFromRequest(r *http.Request) (*acl.User, bool, error) {
	if username, password, ok := r.BasicAuth(); ok {
		user, err := command.AuthenticateACL(username, password)
		return user, true, err
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	// Split on the LAST colon so usernames containing ':' (e.g. "a:b" with
	// password "c") authenticate; single-colon tokens parse identically to
	// the old first-colon split. A colon in a colon-less username's PASSWORD
	// is the trade-off: such users authenticate via Basic or sessions.
	if idx := strings.LastIndex(token, ":"); token != "" && idx > 0 {
		user, err := command.AuthenticateACL(token[:idx], token[idx+1:])
		return user, true, err
	}
	return nil, false, nil
}

// restACLUser returns the ACL identity authMiddleware resolved for the
// request, or nil for the unrestricted default user.
func restACLUser(r *http.Request) *acl.User {
	user, _ := r.Context().Value(aclIdentityContextKey{}).(*acl.User)
	return user
}

// restKeyRefused reports whether the resolved identity may run command on
// key. These REST handlers touch the store directly instead of going through
// the router, so the per-user rules must be checked here: the identity needs
// the command grant and a matching key pattern. A nil identity (the default
// user) is always allowed.
func restKeyRefused(r *http.Request, key, command string) bool {
	user := restACLUser(r)
	if user == nil {
		return false
	}
	denial, _ := user.Check(command, "", func() []acl.KeyRef {
		return []acl.KeyRef{{Name: key, Flags: acl.KeyReadWrite}}
	}, nil)
	return denial != acl.Allowed
}

func (h *HTTPServer) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Shared-password Bearer first: the default (unrestricted) identity.
		// Checked before ACL credentials so a shared password that happens to
		// contain a colon is never mistaken for a username:password pair.
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if h.config.Password != "" && token != "" && subtle.ConstantTimeCompare([]byte(token), []byte(h.config.Password)) == 1 {
			next(w, r.WithContext(context.WithValue(r.Context(), httpAuthedContextKey{}, true)))
			return
		}

		// Per-user ACL identity: presented credentials must validate even
		// when the shared password is unset; absent credentials fall back to
		// the anonymous default identity when authentication is disabled and
		// are refused when it is not.
		if user, presented, err := h.aclIdentityFromRequest(r); presented {
			if err != nil {
				h.writeError(w, http.StatusUnauthorized, "invalid username or password")
				return
			}
			ctx := context.WithValue(r.Context(), aclIdentityContextKey{}, user)
			next(w, r.WithContext(context.WithValue(ctx, httpAuthedContextKey{}, true)))
			return
		}

		// Try session token from cookie first. A session created by a
		// username login is bound to that ACL identity and runs with its
		// command and key rules; shared-password sessions stay user-less
		// and keep the default-user behaviour. If the bound user was deleted,
		// refuse the session instead of falling back to the unrestricted user.
		if cookie, err := r.Cookie("session_token"); err == nil && h.sessions.Valid(cookie.Value) {
			if username := h.sessions.User(cookie.Value); username != "" {
				user, ok := command.ACLUserByName(username)
				if !ok {
					h.writeError(w, http.StatusUnauthorized, "unauthorized")
					return
				}
				ctx := context.WithValue(r.Context(), aclIdentityContextKey{}, user)
				next(w, r.WithContext(context.WithValue(ctx, httpAuthedContextKey{}, true)))
				return
			}
			next(w, r.WithContext(context.WithValue(r.Context(), httpAuthedContextKey{}, true)))
			return
		}

		if h.config.Password == "" {
			if h.config.Protected && h.router.RequirePass() == "" && !isLoopbackAddr(r.RemoteAddr) {
				h.writeError(w, http.StatusForbidden, protectedModeMessage)
				return
			}
			// Authentication is disabled: the request stays anonymous. A
			// deployment that secured the server with requirepass must not
			// get an anonymous HTTP API just because HTTPConfig.Password is
			// empty — refuse anonymous access to the command surface; ACL
			// users can still authenticate via /api/login or Basic
			// credentials.
			if h.router.RequirePass() != "" {
				h.writeError(w, http.StatusUnauthorized, "NOAUTH Authentication required.")
				return
			}
			next(w, r)
			return
		}

		h.writeError(w, http.StatusUnauthorized, "unauthorized")
	}
}

func (h *HTTPServer) Start() error {
	if h.config.Password == "" {
		logger.Warn().Msg("HTTP server starting without authentication - this is insecure for production")
	}
	h.ready.Store(true)

	// Start background cleanup for sessions and rate limiter
	go h.cleanupLoop()

	return h.server.ListenAndServe()
}

func (h *HTTPServer) cleanupLoop() {
	defer logger.RecoverPanic("http-cleanup")
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			h.sessions.Cleanup()
			h.rateLimiter.Cleanup()
		}
	}
}

func (h *HTTPServer) SetReady(ready bool) {
	h.ready.Store(ready)
}

func (h *HTTPServer) handleReady(w http.ResponseWriter, _ *http.Request) {
	if !h.ready.Load() {
		h.writeError(w, http.StatusServiceUnavailable, "server not ready")
		return
	}
	if h.srv != nil && h.srv.persistenceError() != nil {
		h.writeError(w, http.StatusServiceUnavailable, errAOFUnavailable.Error())
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "ready",
		"uptime": time.Since(h.started).String(),
		"keys":   h.db0().KeyCount(),
	})
}

func (h *HTTPServer) Stop() error {
	// Use a fresh context for shutdown timeout — h.ctx would be cancelled immediately by h.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defer h.cancel()
	return h.server.Shutdown(ctx)
}

func (h *HTTPServer) writeJSON(w http.ResponseWriter, status int, data interface{}) {
	// The writes a response acknowledges reach the AOF's file first, as a
	// RESP reply's do.
	if h.srv != nil {
		h.srv.flushAOFForReply()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		logger.Debug().Err(err).Msg("failed to encode JSON response")
	}
}

func (h *HTTPServer) writeError(w http.ResponseWriter, status int, message string) {
	h.writeJSON(w, status, map[string]interface{}{
		"error":  true,
		"status": status,
		"reason": message,
	})
}

func (h *HTTPServer) handleHealth(w http.ResponseWriter, _ *http.Request) {
	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status": "ok",
		"uptime": time.Since(h.started).String(),
	})
}

func (h *HTTPServer) handleInfo(w http.ResponseWriter, _ *http.Request) {
	info := map[string]interface{}{
		"server": map[string]interface{}{
			"version":    version.Version,
			"uptime":     time.Since(h.started).String(),
			"keys":       h.db0().KeyCount(),
			"memory":     h.db0().MemUsage(),
			"started_at": h.started,
		},
		"store": map[string]interface{}{
			"shards":   store.NumShards,
			"keys":     h.db0().KeyCount(),
			"mem_used": h.db0().MemUsage(),
		},
	}
	h.writeJSON(w, http.StatusOK, info)
}

func (h *HTTPServer) handleMetrics(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	var clients int64
	if h.connCount != nil {
		clients = h.connCount()
	}
	writePrometheusMetrics(w, readServerMetrics(h.dbs, h.db0(), clients, h.started))
}

func (h *HTTPServer) handleKeys(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "GET":
		if h.srv != nil {
			h.srv.gate.global.RLock()
			defer h.srv.gate.global.RUnlock()
		}
		pattern := r.URL.Query().Get("pattern")
		if pattern == "" {
			pattern = "*"
		}

		// ACL: a restricted identity needs the KEYS command grant to list
		// and only sees keys matching its patterns — the same rules the
		// KEYS command applies on the TCP path.
		user := restACLUser(r)
		if user != nil && !user.CanExecuteCommand("KEYS") {
			h.writeError(w, http.StatusForbidden, "NOPERM the 'KEYS' command is not allowed for this identity")
			return
		}

		keys := h.db0().Keys()

		if pattern != "*" {
			filtered := make([]string, 0)
			for _, k := range keys {
				if matchPattern(k, pattern) {
					filtered = append(filtered, k)
				}
			}
			keys = filtered
		}

		keyData := make([]map[string]interface{}, 0)
		for _, k := range keys {
			if user != nil && !user.CanAccessKey(k) {
				continue
			}
			entry, exists := h.db0().Get(k)
			if exists {
				ttl := h.db0().TTL(k)
				ttlStr := "-1"
				if ttl > 0 {
					ttlStr = ttl.String()
				} else if ttl == -2 {
					ttlStr = "expired"
				}

				keyData = append(keyData, map[string]interface{}{
					"key":  k,
					"type": entry.Value().Type().String(),
					"ttl":  ttlStr,
					"size": entry.Value().SizeOf(),
					"tags": entry.TagList(),
				})
			}
		}

		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"count": len(keyData),
			"keys":  keyData,
		})

	case "POST":
		var req struct {
			Key   string        `json:"key"`
			Value string        `json:"value"`
			TTL   time.Duration `json:"ttl"`
			Type  string        `json:"type"`
			Tags  []string      `json:"tags"`
		}

		r.Body = http.MaxBytesReader(w, r.Body, 10*1024*1024) // 10MB limit
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			h.writeError(w, http.StatusBadRequest, "invalid JSON")
			return
		}

		// ACL: writing through the REST API is a SET on the key, so the
		// identity needs the command grant and a matching key pattern.
		if restKeyRefused(r, req.Key, "SET") {
			h.writeError(w, http.StatusForbidden, "NOPERM key '"+req.Key+"' is not allowed for this identity")
			return
		}

		var value store.Value
		switch strings.ToLower(req.Type) {
		case "string", "":
			value = &store.StringValue{Data: []byte(req.Value)}
		case "list":
			value = store.NewListFrom([][]byte{[]byte(req.Value)})
		case "set":
			value = store.NewSetFrom(map[string]struct{}{req.Value: {}})
		case "hash":
			value = store.NewHashFrom(map[string][]byte{"value": []byte(req.Value)})
		default:
			value = &store.StringValue{Data: []byte(req.Value)}
		}

		opts := store.SetOptions{TTL: req.TTL, Tags: req.Tags}
		var setErr error
		if !h.restWrite(w, []string{req.Key}, func() []command.ExecutedCommand {
			if setErr = h.db0().Set(req.Key, value, opts); setErr != nil {
				return nil
			}
			deadline, _ := h.db0().ExpiryDeadline(req.Key)
			return restSetCommands(req.Key, req.Type, req.Value, deadline, req.Tags)
		}) {
			return
		}
		if setErr != nil {
			h.writeError(w, http.StatusInternalServerError, setErr.Error())
			return
		}

		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"result": "OK",
			"key":    req.Key,
		})

	default:
		h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPServer) handleKey(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/api/key/")
	if key == "" {
		h.writeError(w, http.StatusBadRequest, "key required")
		return
	}

	switch r.Method {
	case "GET":
		if h.srv != nil {
			h.srv.gate.global.RLock()
			defer h.srv.gate.global.RUnlock()
		}
		// ACL: reading through the REST API is a GET on the key, so the
		// identity needs the command grant and a matching key pattern.
		if restKeyRefused(r, key, "GET") {
			h.writeError(w, http.StatusForbidden, "NOPERM key '"+key+"' is not allowed for this identity")
			return
		}
		entry, exists := h.db0().Get(key)
		if !exists {
			h.writeError(w, http.StatusNotFound, "key not found")
			return
		}

		ttl := h.db0().TTL(key)
		ttlStr := "-1"
		if ttl > 0 {
			ttlStr = ttl.String()
		}

		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"key":   key,
			"type":  entry.Value().Type().String(),
			"value": entry.Value().String(),
			"ttl":   ttlStr,
			"tags":  entry.TagList(),
			"size":  entry.Value().SizeOf(),
		})

	case "DELETE":
		// ACL: deleting through the REST API is a DEL on the key.
		if restKeyRefused(r, key, "DEL") {
			h.writeError(w, http.StatusForbidden, "NOPERM key '"+key+"' is not allowed for this identity")
			return
		}
		var deleted bool
		if !h.restWrite(w, []string{key}, func() []command.ExecutedCommand {
			if deleted = h.db0().Delete(key); deleted {
				return []command.ExecutedCommand{{Name: "DEL", Args: [][]byte{[]byte(key)}}}
			}
			return nil
		}) {
			return
		}
		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"deleted": deleted,
			"key":     key,
		})

	default:
		h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *HTTPServer) handleTags(w http.ResponseWriter, r *http.Request) {
	tagIndex := h.db0().GetTagIndex()
	if tagIndex == nil {
		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"count": 0,
			"tags":  []interface{}{},
		})
		return
	}

	// ACL: tag discovery is store-wide, so it needs the KEYS command grant,
	// and each tag's count is filtered to the keys the identity may access.
	// Tags with no accessible keys are omitted entirely.
	user := restACLUser(r)
	if user != nil && !user.CanExecuteCommand("KEYS") {
		h.writeError(w, http.StatusForbidden, "NOPERM the 'KEYS' command is not allowed for this identity")
		return
	}

	tags := tagIndex.Tags()
	tagInfo := make([]map[string]interface{}, 0, len(tags))
	listed := 0
	for _, tag := range tags {
		count := tagIndex.Count(tag)
		if user != nil {
			count = 0
			for _, key := range tagIndex.GetKeys(tag) {
				if user.CanAccessKey(key) {
					count++
				}
			}
			if count == 0 {
				continue
			}
		}
		tagInfo = append(tagInfo, map[string]interface{}{
			"name":  tag,
			"count": count,
		})
		listed++
	}

	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"count": listed,
		"tags":  tagInfo,
	})
}

func (h *HTTPServer) handleTag(w http.ResponseWriter, r *http.Request) {
	tag := strings.TrimPrefix(r.URL.Path, "/api/tag/")
	if tag == "" {
		h.writeError(w, http.StatusBadRequest, "tag required")
		return
	}

	tagIndex := h.db0().GetTagIndex()
	if tagIndex == nil {
		h.writeError(w, http.StatusNotFound, "tag not found")
		return
	}

	// ACL: tag discovery needs the KEYS command grant, and the key list is
	// filtered to the keys the identity may access.
	user := restACLUser(r)
	if user != nil && !user.CanExecuteCommand("KEYS") {
		h.writeError(w, http.StatusForbidden, "NOPERM the 'KEYS' command is not allowed for this identity")
		return
	}

	keys := tagIndex.GetKeys(tag)
	count := tagIndex.Count(tag)
	if user != nil {
		filtered := make([]string, 0, len(keys))
		for _, key := range keys {
			if user.CanAccessKey(key) {
				filtered = append(filtered, key)
			}
		}
		keys = filtered
		count = len(keys)
	}

	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"tag":   tag,
		"count": count,
		"keys":  keys,
	})
}

func (h *HTTPServer) handleInvalidate(w http.ResponseWriter, r *http.Request) {
	tag := strings.TrimPrefix(r.URL.Path, "/api/invalidate/")
	if tag == "" {
		h.writeError(w, http.StatusBadRequest, "tag required")
		return
	}

	if r.Method != "POST" {
		h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	tagIndex := h.db0().GetTagIndex()
	if tagIndex == nil {
		h.writeError(w, http.StatusNotFound, "tag not found")
		return
	}

	// ACL: invalidating a tag drops every key carrying it — an all-or-nothing
	// destructive operation, so the identity needs the DEL command grant and
	// every tagged key must be within its patterns. Refusing is safer than
	// partially dropping keys belonging to other users.
	user := restACLUser(r)
	if user != nil {
		if !user.CanExecuteCommand("DEL") {
			h.writeError(w, http.StatusForbidden, "NOPERM the 'DEL' command is not allowed for this identity")
			return
		}
		for _, key := range tagIndex.GetKeys(tag) {
			if !user.CanAccessKey(key) {
				h.writeError(w, http.StatusForbidden, "NOPERM key '"+key+"' is not allowed for this identity")
				return
			}
		}
	}

	var keys []string
	var deniedKey string
	deletedCount := 0
	if !h.restWrite(w, nil, func() []command.ExecutedCommand {
		if user != nil {
			for _, key := range tagIndex.GetKeys(tag) {
				if !user.CanAccessKey(key) {
					deniedKey = key
					return nil
				}
			}
		}
		keys = tagIndex.Invalidate(tag)
		var dels []command.ExecutedCommand
		for _, key := range keys {
			if h.db0().Delete(key) {
				deletedCount++
				dels = append(dels, command.ExecutedCommand{Name: "DEL", Args: [][]byte{[]byte(key)}})
			}
		}
		return dels
	}) {
		return
	}
	if deniedKey != "" {
		h.writeError(w, http.StatusForbidden, "NOPERM key '"+deniedKey+"' is not allowed for this identity")
		return
	}

	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"tag":          tag,
		"keys_deleted": deletedCount,
		"keys":         keys,
	})
}

func (h *HTTPServer) handleCluster(w http.ResponseWriter, _ *http.Request) {
	var c *cluster.Cluster
	if h.srv != nil {
		c = h.srv.router.Cluster()
	}
	if c == nil {
		h.writeError(w, http.StatusNotImplemented, errClusterDisabled.Error())
		return
	}
	info := map[string]string{}
	for _, line := range strings.Split(c.Info(), "\r\n") {
		if k, v, ok := strings.Cut(line, ":"); ok {
			info[k] = v
		}
	}
	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"enabled":  true,
		"id":       c.MyID(),
		"shard_id": c.MyShardID(),
		"info":     info,
		"nodes":    strings.Split(strings.TrimSuffix(c.Nodes(), "\n"), "\n"),
	})
}

// handleClusterJoin runs CLUSTER MEET with {"host", "port", "bus_port"};
// bus_port defaults to port + 10000.
func (h *HTTPServer) handleClusterJoin(w http.ResponseWriter, r *http.Request) {
	if h.srv == nil || h.srv.router.Cluster() == nil {
		h.writeError(w, http.StatusNotImplemented, errClusterDisabled.Error())
		return
	}
	if r.Method != http.MethodPost {
		h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if user := restACLUser(r); user != nil && !user.CanExecuteCommand("CLUSTER") {
		h.writeError(w, http.StatusForbidden, "NOPERM the 'CLUSTER' command is not allowed for this identity")
		return
	}
	var req struct {
		Host    string `json:"host"`
		Port    int    `json:"port"`
		BusPort int    `json:"bus_port"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if req.BusPort == 0 {
		req.BusPort = req.Port + 10000
	}
	if err := h.srv.router.Cluster().Meet(req.Host, req.Port, req.BusPort); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid node address "+net.JoinHostPort(req.Host, strconv.Itoa(req.Port)))
		return
	}
	h.writeJSON(w, http.StatusOK, map[string]interface{}{"message": "handshake started"})
}

// httpDangerousCommands are blocked from execution via the HTTP API, also when
// a script it runs calls them.
var httpDangerousCommands = map[string]bool{
	"SHUTDOWN":       true,
	"DEBUG":          true,
	"FLUSHALL":       true,
	"FLUSHDB":        true,
	"REPLICAOF":      true,
	"SLAVEOF":        true,
	"FAILOVER":       true,
	"SENTINEL":       true,
	"CLUSTER":        true,
	"MIGRATE":        true,
	"SWAPDB":         true,
	"CONFIG":         true,
	"BGREWRITEAOF":   true,
	"BGSAVE":         true,
	"SAVE":           true,
	"MONITOR":        true,
	"SYNC":           true,
	"PSYNC":          true,
	"ACL":            true,
	"MODULE":         true,
	"RESTORE-ASKING": true,
}

func (h *HTTPServer) handleExecute(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1*1024*1024) // 1MB limit
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	upperCmd := strings.ToUpper(req.Command)

	// Block dangerous commands from HTTP API
	if httpDangerousCommands[upperCmd] {
		h.writeError(w, http.StatusForbidden, "command '"+upperCmd+"' is not allowed via HTTP API")
		return
	}

	// Route through the command router for proper auth enforcement and AOF persistence
	args := make([][]byte, len(req.Args))
	for i, arg := range req.Args {
		args[i] = []byte(arg)
	}

	ctx := &command.Context{
		Command: upperCmd,
		Args:    args,
		Store:   h.db0(),
		DBs:     h.dbs,
		Refuses: func(cmd string) bool { return httpDangerousCommands[cmd] },
	}
	// Carry the ACL identity authMiddleware resolved (HTTP Basic or a
	// username login token) so ExecuteHTTP enforces that user's command and
	// key rules. No identity means the permissive default user, as before.
	if user, ok := r.Context().Value(aclIdentityContextKey{}).(*acl.User); ok && user != nil {
		ctx.ACLUser = user
		ctx.Username = user.Name
	}
	// Carry whether authMiddleware actually authenticated this request
	// (shared password, ACL identity, or session). With HTTP auth disabled
	// the request is anonymous, so ExecuteHTTP's requirepass gate can
	// refuse it exactly like the TCP path does.
	ctx.Authenticated, _ = r.Context().Value(httpAuthedContextKey{}).(bool)

	if h.srv != nil && h.srv.repl.ReadOnly() {
		ctx.ReplicaReadOnly = true
		if replicaRefuses(upperCmd, args) {
			h.writeError(w, http.StatusForbidden, readOnlyReplicaError)
			return
		}
	}
	ctx.CanDefer = true
	release := h.srv.holdGate(ctx)
	result, err := h.router.ExecuteHTTP(ctx)
	release()
	if after := ctx.AfterGate; after != nil && err == nil {
		if aerr := after(); aerr != nil {
			err = aerr
		}
	}
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errAOFUnavailable) {
			status = http.StatusServiceUnavailable
		}
		h.writeError(w, status, err.Error())
		return
	}

	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"result": result,
	})
}

func (h *HTTPServer) handleSlowlog(w http.ResponseWriter, r *http.Request) {
	count, err := strconv.Atoi(r.URL.Query().Get("count"))
	if err != nil {
		count = 0
	}
	entries := store.GlobalSlowLog.Get(count)
	rows := make([]map[string]interface{}, 0, len(entries))
	for i := range entries {
		entry := &entries[i]
		parts := make([]string, 1, len(entry.Args)+1)
		parts[0] = entry.Command
		for _, arg := range entry.Args {
			parts = append(parts, string(arg))
		}
		rows = append(rows, map[string]interface{}{
			"id":         entry.ID,
			"start_time": entry.Timestamp,
			"duration":   entry.Duration.String(),
			"command":    strings.Join(parts, " "),
		})
	}

	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"count":   len(rows),
		"entries": rows,
	})
}

func (h *HTTPServer) handleStats(w http.ResponseWriter, _ *http.Request) {
	tagIndex := h.db0().GetTagIndex()
	tagCount := 0
	if tagIndex != nil {
		tagCount = len(tagIndex.Tags())
	}

	h.writeJSON(w, http.StatusOK, map[string]interface{}{
		"keys":       h.db0().KeyCount(),
		"memory":     h.db0().MemUsage(),
		"tags":       tagCount,
		"uptime":     time.Since(h.started).String(),
		"shards":     store.NumShards,
		"started_at": h.started,
	})
}

func (h *HTTPServer) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1024) // 1KB limit for login
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}

	// Per-user login: authenticate against the ACL registry and return a
	// Bearer token of the "username:password" shape authMiddleware accepts.
	// Omitting the username keeps the legacy shared-password login working.
	if req.Username != "" {
		if _, err := command.AuthenticateACL(req.Username, req.Password); err != nil {
			h.writeError(w, http.StatusUnauthorized, "invalid username or password")
			return
		}

		// Bind the session to the authenticated ACL identity so the cookie
		// flow enforces the same per-user rules as the Bearer flow. The
		// Bearer token stays in the response for existing clients.
		sessionToken, err := h.sessions.Create()
		if err != nil {
			h.writeError(w, http.StatusInternalServerError, "failed to create session")
			return
		}
		h.sessions.Bind(sessionToken, req.Username)
		http.SetCookie(w, &http.Cookie{
			Name:     "session_token",
			Value:    sessionToken,
			Path:     "/",
			HttpOnly: true,
			Secure:   r.TLS != nil,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   86400, // 24 hours
		})

		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"success":  true,
			"username": req.Username,
			"token":    req.Username + ":" + req.Password,
			"session":  sessionToken,
		})
		return
	}

	if h.config.Password == "" {
		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true,
			"message": "no authentication required",
		})
		return
	}

	if subtle.ConstantTimeCompare([]byte(req.Password), []byte(h.config.Password)) == 1 {
		sessionToken, err := h.sessions.Create()
		if err != nil {
			h.writeError(w, http.StatusInternalServerError, "failed to create session")
			return
		}

		http.SetCookie(w, &http.Cookie{
			Name:     "session_token",
			Value:    sessionToken,
			Path:     "/",
			HttpOnly: true,
			Secure:   r.TLS != nil,
			SameSite: http.SameSiteStrictMode,
			MaxAge:   86400, // 24 hours
		})

		h.writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true,
			"token":   sessionToken,
		})
		return
	}

	h.writeError(w, http.StatusUnauthorized, "invalid password")
}

func (h *HTTPServer) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(adminUIHTML))
		return
	}

	h.writeError(w, http.StatusNotFound, "not found")
}

// matchPattern applies Redis' glob rules (the KEYS matcher), so the REST
// key listing filters exactly like KEYS on the RESP port.
func matchPattern(s, pattern string) bool {
	return store.MatchPattern(s, pattern)
}

const adminUIHTML = `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>CacheStorm Admin</title>
    <script src="https://cdn.tailwindcss.com/3.4.17" integrity="sha384-igm5BeiBt36UU4gqwWS7imYmelpTsZlQ45FZf+XBn9MuJbn4nQr7yx1yFydocC/K" crossorigin="anonymous"></script>
    <script defer src="https://unpkg.com/alpinejs@3.14.9/dist/cdn.min.js" integrity="sha384-9Ax3MmS9AClxJyd5/zafcXXjxmwFhZCdsT6HJoJjarvCaAkJlk5QDzjLJm+Wdx5F" crossorigin="anonymous"></script>
    <style>
        [x-cloak] { display: none !important; }
        .sidebar-item.active { background-color: rgb(30 58 138); }
        pre { white-space: pre-wrap; word-break: break-all; }
    </style>
</head>
<body class="bg-slate-900 text-slate-100 min-h-screen">
    <div x-data="adminApp()" x-init="init()" x-cloak>
        <div x-show="!authenticated && requiresAuth" class="min-h-screen flex items-center justify-center">
            <div class="bg-slate-800 p-8 rounded-xl shadow-2xl w-full max-w-md border border-slate-700">
                <div class="text-center mb-8">
                    <div class="inline-flex items-center justify-center w-16 h-16 bg-gradient-to-br from-blue-500 to-purple-600 rounded-xl mb-4">
                        <svg class="w-8 h-8 text-white" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                            <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M13 10V3L4 14h7v7l9-11h-7z"/>
                        </svg>
                    </div>
                    <h1 class="text-2xl font-bold text-white">CacheStorm Admin</h1>
                    <p class="text-slate-400 mt-2">Enter password to continue</p>
                </div>
                <form @submit.prevent="login()">
                    <input type="password" x-model="loginPassword" placeholder="Password"
                        class="w-full px-4 py-3 bg-slate-700 border border-slate-600 rounded-lg text-white placeholder-slate-400 focus:outline-none focus:ring-2 focus:ring-blue-500 mb-4">
                    <button type="submit" class="w-full py-3 bg-gradient-to-r from-blue-500 to-purple-600 text-white font-semibold rounded-lg hover:from-blue-600 hover:to-purple-700 transition-all">
                        Sign In
                    </button>
                    <p x-show="loginError" x-text="loginError" class="text-red-400 text-center mt-4"></p>
                </form>
            </div>
        </div>

        <div x-show="authenticated || !requiresAuth" class="flex min-h-screen">
            <aside class="w-64 bg-slate-800 border-r border-slate-700 flex flex-col">
                <div class="p-4 border-b border-slate-700">
                    <div class="flex items-center gap-3">
                        <div class="w-10 h-10 bg-gradient-to-br from-blue-500 to-purple-600 rounded-lg flex items-center justify-center">
                            <svg class="w-6 h-6 text-white" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                                <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M13 10V3L4 14h7v7l9-11h-7z"/>
                            </svg>
                        </div>
                        <div>
                            <h1 class="font-bold text-white">CacheStorm</h1>
                            <p class="text-xs text-slate-400">Admin Console</p>
                        </div>
                    </div>
                </div>
                <nav class="flex-1 p-4 space-y-1">
                    <button @click="currentView = 'dashboard'" :class="{'active': currentView === 'dashboard'}"
                        class="sidebar-item w-full flex items-center gap-3 px-4 py-2.5 rounded-lg text-slate-300 hover:bg-slate-700 transition-colors">
                        <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M4 6a2 2 0 012-2h2a2 2 0 012 2v2a2 2 0 01-2 2H6a2 2 0 01-2-2V6zM14 6a2 2 0 012-2h2a2 2 0 012 2v2a2 2 0 01-2 2h-2a2 2 0 01-2-2V6zM4 16a2 2 0 012-2h2a2 2 0 012 2v2a2 2 0 01-2 2H6a2 2 0 01-2-2v-2zM14 16a2 2 0 012-2h2a2 2 0 012 2v2a2 2 0 01-2 2h-2a2 2 0 01-2-2v-2z"/></svg>
                        Dashboard
                    </button>
                    <button @click="currentView = 'keys'" :class="{'active': currentView === 'keys'}"
                        class="sidebar-item w-full flex items-center gap-3 px-4 py-2.5 rounded-lg text-slate-300 hover:bg-slate-700 transition-colors">
                        <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M15 7a2 2 0 012 2m4 0a6 6 0 01-7.743 5.743L11 17H9v2H7v2H4a1 1 0 01-1-1v-2.586a1 1 0 01.293-.707l5.964-5.964A6 6 0 1121 9z"/></svg>
                        Keys
                    </button>
                    <button @click="currentView = 'tags'" :class="{'active': currentView === 'tags'}"
                        class="sidebar-item w-full flex items-center gap-3 px-4 py-2.5 rounded-lg text-slate-300 hover:bg-slate-700 transition-colors">
                        <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M7 7h.01M7 3h5c.512 0 1.024.195 1.414.586l7 7a2 2 0 010 2.828l-7 7a2 2 0 01-2.828 0l-7-7A1.994 1.994 0 013 12V7a4 4 0 014-4z"/></svg>
                        Tags
                    </button>
                    <button @click="currentView = 'cluster'" :class="{'active': currentView === 'cluster'}"
                        class="sidebar-item w-full flex items-center gap-3 px-4 py-2.5 rounded-lg text-slate-300 hover:bg-slate-700 transition-colors">
                        <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 12h14M5 12a2 2 0 01-2-2V6a2 2 0 012-2h14a2 2 0 012 2v4a2 2 0 01-2 2M5 12a2 2 0 00-2 2v4a2 2 0 002 2h14a2 2 0 002-2v-4a2 2 0 00-2-2m-2-4h.01M17 16h.01"/></svg>
                        Cluster
                    </button>
                    <button @click="currentView = 'console'" :class="{'active': currentView === 'console'}"
                        class="sidebar-item w-full flex items-center gap-3 px-4 py-2.5 rounded-lg text-slate-300 hover:bg-slate-700 transition-colors">
                        <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M8 9l3 3-3 3m5 0h3M5 20h14a2 2 0 002-2V6a2 2 0 00-2-2H5a2 2 0 00-2 2v12a2 2 0 002 2z"/></svg>
                        Console
                    </button>
                    <button @click="currentView = 'slowlog'" :class="{'active': currentView === 'slowlog'}"
                        class="sidebar-item w-full flex items-center gap-3 px-4 py-2.5 rounded-lg text-slate-300 hover:bg-slate-700 transition-colors">
                        <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z"/></svg>
                        Slow Log
                    </button>
                </nav>
                <div class="p-4 border-t border-slate-700">
                    <div class="flex items-center gap-3">
                        <div class="w-8 h-8 bg-green-500/20 rounded-full flex items-center justify-center">
                            <div class="w-2 h-2 bg-green-500 rounded-full"></div>
                        </div>
                        <div>
                            <p class="text-sm text-slate-300">Server Status</p>
                            <p class="text-xs text-green-400">Connected</p>
                        </div>
                    </div>
                </div>
            </aside>

            <main class="flex-1 p-6 overflow-auto">
                <div x-show="currentView === 'dashboard'" x-cloak>
                    <h2 class="text-2xl font-bold mb-6">Dashboard</h2>
                    <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-4 mb-8">
                        <div class="bg-slate-800 rounded-xl p-6 border border-slate-700">
                            <div class="flex items-center justify-between mb-4">
                                <span class="text-slate-400">Total Keys</span>
                                <div class="w-10 h-10 bg-blue-500/20 rounded-lg flex items-center justify-center">
                                    <svg class="w-5 h-5 text-blue-400" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M15 7a2 2 0 012 2m4 0a6 6 0 01-7.743 5.743L11 17H9v2H7v2H4a1 1 0 01-1-1v-2.586a1 1 0 01.293-.707l5.964-5.964A6 6 0 1121 9z"/></svg>
                                </div>
                            </div>
                            <p class="text-3xl font-bold text-white" x-text="stats.keys.toLocaleString()"></p>
                        </div>
                        <div class="bg-slate-800 rounded-xl p-6 border border-slate-700">
                            <div class="flex items-center justify-between mb-4">
                                <span class="text-slate-400">Memory Usage</span>
                                <div class="w-10 h-10 bg-purple-500/20 rounded-lg flex items-center justify-center">
                                    <svg class="w-5 h-5 text-purple-400" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 3v2m6-2v2M9 19v2m6-2v2M5 9H3m2 6H3m18-6h-2m2 6h-2M7 19h10a2 2 0 002-2V7a2 2 0 00-2-2H7a2 2 0 00-2 2v10a2 2 0 002 2zM9 9h6v6H9V9z"/></svg>
                                </div>
                            </div>
                            <p class="text-3xl font-bold text-white" x-text="formatBytes(stats.memory)"></p>
                        </div>
                        <div class="bg-slate-800 rounded-xl p-6 border border-slate-700">
                            <div class="flex items-center justify-between mb-4">
                                <span class="text-slate-400">Tags</span>
                                <div class="w-10 h-10 bg-green-500/20 rounded-lg flex items-center justify-center">
                                    <svg class="w-5 h-5 text-green-400" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M7 7h.01M7 3h5c.512 0 1.024.195 1.414.586l7 7a2 2 0 010 2.828l-7 7a2 2 0 01-2.828 0l-7-7A1.994 1.994 0 013 12V7a4 4 0 014-4z"/></svg>
                                </div>
                            </div>
                            <p class="text-3xl font-bold text-white" x-text="stats.tags.toLocaleString()"></p>
                        </div>
                        <div class="bg-slate-800 rounded-xl p-6 border border-slate-700">
                            <div class="flex items-center justify-between mb-4">
                                <span class="text-slate-400">Uptime</span>
                                <div class="w-10 h-10 bg-orange-500/20 rounded-lg flex items-center justify-center">
                                    <svg class="w-5 h-5 text-orange-400" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z"/></svg>
                                </div>
                            </div>
                            <p class="text-3xl font-bold text-white" x-text="stats.uptime"></p>
                        </div>
                    </div>
                    <div class="grid grid-cols-1 lg:grid-cols-2 gap-6">
                        <div class="bg-slate-800 rounded-xl p-6 border border-slate-700">
                            <h3 class="text-lg font-semibold mb-4">Recent Activity</h3>
                            <div class="space-y-3">
                                <template x-for="(activity, i) in recentActivity" :key="i">
                                    <div class="flex items-center gap-3 text-sm">
                                        <div class="w-2 h-2 rounded-full" :class="activity.color"></div>
                                        <span class="text-slate-400" x-text="activity.time"></span>
                                        <span class="text-slate-300" x-text="activity.message"></span>
                                    </div>
                                </template>
                            </div>
                        </div>
                        <div class="bg-slate-800 rounded-xl p-6 border border-slate-700">
                            <h3 class="text-lg font-semibold mb-4">Top Tags</h3>
                            <div class="space-y-3">
                                <template x-for="tag in topTags" :key="tag.name">
                                    <div class="flex items-center justify-between">
                                        <span class="text-slate-300" x-text="tag.name"></span>
                                        <div class="flex items-center gap-2">
                                            <div class="w-32 bg-slate-700 rounded-full h-2">
                                                <div class="bg-blue-500 h-2 rounded-full" :style="'width: ' + (tag.count / stats.keys * 100 || 0) + '%'"></div>
                                            </div>
                                            <span class="text-slate-400 text-sm w-12 text-right" x-text="tag.count"></span>
                                        </div>
                                    </div>
                                </template>
                            </div>
                        </div>
                    </div>
                </div>

                <div x-show="currentView === 'keys'" x-cloak>
                    <div class="flex items-center justify-between mb-6">
                        <h2 class="text-2xl font-bold">Keys</h2>
                        <div class="flex gap-3">
                            <input type="text" x-model="keySearch" @input="searchKeys()" placeholder="Search keys..."
                                class="px-4 py-2 bg-slate-800 border border-slate-700 rounded-lg text-white placeholder-slate-400 focus:outline-none focus:ring-2 focus:ring-blue-500">
                            <button @click="showAddKeyModal = true" class="px-4 py-2 bg-blue-600 text-white rounded-lg hover:bg-blue-700 transition-colors">
                                Add Key
                            </button>
                        </div>
                    </div>
                    <div class="bg-slate-800 rounded-xl border border-slate-700 overflow-hidden">
                        <table class="w-full">
                            <thead class="bg-slate-700/50">
                                <tr>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">Key</th>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">Type</th>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">TTL</th>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">Size</th>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">Tags</th>
                                    <th class="px-6 py-3 text-right text-xs font-medium text-slate-400 uppercase tracking-wider">Actions</th>
                                </tr>
                            </thead>
                            <tbody class="divide-y divide-slate-700">
                                <template x-for="key in filteredKeys" :key="key.key">
                                    <tr class="hover:bg-slate-700/30">
                                        <td class="px-6 py-4 text-sm text-white font-mono" x-text="key.key"></td>
                                        <td class="px-6 py-4">
                                            <span class="px-2 py-1 text-xs rounded-full bg-blue-500/20 text-blue-400" x-text="key.type"></span>
                                        </td>
                                        <td class="px-6 py-4 text-sm text-slate-400" x-text="key.ttl"></td>
                                        <td class="px-6 py-4 text-sm text-slate-400" x-text="formatBytes(key.size)"></td>
                                        <td class="px-6 py-4">
                                            <template x-for="tag in key.tags" :key="tag">
                                                <span class="inline-block px-2 py-1 text-xs rounded-full bg-green-500/20 text-green-400 mr-1" x-text="tag"></span>
                                            </template>
                                        </td>
                                        <td class="px-6 py-4 text-right">
                                            <button @click="viewKey(key)" class="text-blue-400 hover:text-blue-300 mr-3">View</button>
                                            <button @click="deleteKey(key.key)" class="text-red-400 hover:text-red-300">Delete</button>
                                        </td>
                                    </tr>
                                </template>
                            </tbody>
                        </table>
                        <div x-show="filteredKeys.length === 0" class="p-8 text-center text-slate-400">
                            No keys found
                        </div>
                    </div>
                </div>

                <div x-show="currentView === 'tags'" x-cloak>
                    <div class="flex items-center justify-between mb-6">
                        <h2 class="text-2xl font-bold">Tags</h2>
                        <button @click="refreshTags()" class="px-4 py-2 bg-slate-700 text-white rounded-lg hover:bg-slate-600 transition-colors">
                            Refresh
                        </button>
                    </div>
                    <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-4">
                        <template x-for="tag in tags" :key="tag.name">
                            <div class="bg-slate-800 rounded-xl p-6 border border-slate-700">
                                <div class="flex items-center justify-between mb-4">
                                    <h3 class="font-semibold text-white" x-text="tag.name"></h3>
                                    <span class="px-2 py-1 text-xs rounded-full bg-blue-500/20 text-blue-400" x-text="tag.count + ' keys'"></span>
                                </div>
                                <div class="flex gap-2">
                                    <button @click="viewTagKeys(tag.name)" class="flex-1 py-2 bg-slate-700 text-slate-300 rounded-lg hover:bg-slate-600 transition-colors text-sm">
                                        View Keys
                                    </button>
                                    <button @click="invalidateTag(tag.name)" class="flex-1 py-2 bg-red-600/20 text-red-400 rounded-lg hover:bg-red-600/30 transition-colors text-sm">
                                        Invalidate
                                    </button>
                                </div>
                            </div>
                        </template>
                    </div>
                    <div x-show="tags.length === 0" class="bg-slate-800 rounded-xl p-8 text-center text-slate-400 border border-slate-700">
                        No tags found
                    </div>
                </div>

                <div x-show="currentView === 'cluster'" x-cloak>
                    <div class="flex items-center justify-between mb-6">
                        <h2 class="text-2xl font-bold">Cluster</h2>
                        <button @click="showJoinClusterModal = true" class="px-4 py-2 bg-blue-600 text-white rounded-lg hover:bg-blue-700 transition-colors">
                            Join Cluster
                        </button>
                    </div>
                    <div class="bg-slate-800 rounded-xl p-6 border border-slate-700 mb-6">
                        <div class="flex items-center gap-4 mb-6">
                            <div class="w-4 h-4 rounded-full" :class="cluster.state === 'ok' ? 'bg-green-500' : 'bg-red-500'"></div>
                            <span class="text-lg font-semibold" x-text="'Cluster State: ' + cluster.state.toUpperCase()"></span>
                        </div>
                        <div class="grid grid-cols-2 md:grid-cols-4 gap-4">
                            <div class="bg-slate-700/50 rounded-lg p-4">
                                <p class="text-slate-400 text-sm">Known Nodes</p>
                                <p class="text-2xl font-bold text-white" x-text="cluster.known_nodes"></p>
                            </div>
                            <div class="bg-slate-700/50 rounded-lg p-4">
                                <p class="text-slate-400 text-sm">Cluster Size</p>
                                <p class="text-2xl font-bold text-white" x-text="cluster.size"></p>
                            </div>
                            <div class="bg-slate-700/50 rounded-lg p-4">
                                <p class="text-slate-400 text-sm">Slots Assigned</p>
                                <p class="text-2xl font-bold text-white" x-text="cluster.slots_assigned"></p>
                            </div>
                            <div class="bg-slate-700/50 rounded-lg p-4">
                                <p class="text-slate-400 text-sm">Current Epoch</p>
                                <p class="text-2xl font-bold text-white" x-text="cluster.current_epoch"></p>
                            </div>
                        </div>
                    </div>
                    <h3 class="text-lg font-semibold mb-4">Nodes</h3>
                    <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
                        <template x-for="node in cluster.nodes" :key="node.id">
                            <div class="bg-slate-800 rounded-xl p-6 border border-slate-700">
                                <div class="flex items-center justify-between mb-4">
                                    <span class="font-mono text-sm text-slate-400" x-text="node.id"></span>
                                    <span class="px-2 py-1 text-xs rounded-full" :class="node.role === 'master' ? 'bg-purple-500/20 text-purple-400' : 'bg-blue-500/20 text-blue-400'" x-text="node.role"></span>
                                </div>
                                <div class="space-y-2 text-sm">
                                    <div class="flex justify-between">
                                        <span class="text-slate-400">Address:</span>
                                        <span class="text-white font-mono" x-text="node.addr"></span>
                                    </div>
                                    <div class="flex justify-between">
                                        <span class="text-slate-400">Slots:</span>
                                        <span class="text-white" x-text="node.slots"></span>
                                    </div>
                                    <div class="flex justify-between">
                                        <span class="text-slate-400">Connected:</span>
                                        <span :class="node.connected ? 'text-green-400' : 'text-red-400'" x-text="node.connected ? 'Yes' : 'No'"></span>
                                    </div>
                                </div>
                            </div>
                        </template>
                    </div>
                </div>

                <div x-show="currentView === 'console'" x-cloak>
                    <h2 class="text-2xl font-bold mb-6">Console</h2>
                    <div class="bg-slate-800 rounded-xl border border-slate-700 overflow-hidden">
                        <div class="bg-slate-700/50 px-4 py-2 flex items-center gap-2">
                            <div class="w-3 h-3 rounded-full bg-red-500"></div>
                            <div class="w-3 h-3 rounded-full bg-yellow-500"></div>
                            <div class="w-3 h-3 rounded-full bg-green-500"></div>
                            <span class="ml-2 text-sm text-slate-400">CacheStorm Console</span>
                        </div>
                        <div id="console-output" class="h-96 overflow-auto p-4 font-mono text-sm bg-slate-900">
                            <template x-for="(line, i) in consoleHistory" :key="i">
                                <div class="mb-1" :class="line.type === 'error' ? 'text-red-400' : (line.type === 'command' ? 'text-green-400' : 'text-slate-300')">
                                    <span x-show="line.type === 'command'" class="text-blue-400">> </span>
                                    <span x-text="line.text"></span>
                                </div>
                            </template>
                        </div>
                        <div class="border-t border-slate-700 p-4 flex gap-2">
                            <input type="text" x-model="consoleInput" @keyup.enter="executeConsoleCommand()"
                                class="flex-1 px-4 py-2 bg-slate-900 border border-slate-700 rounded-lg text-white font-mono placeholder-slate-400 focus:outline-none focus:ring-2 focus:ring-blue-500"
                                placeholder="Enter command (e.g., GET mykey, SET mykey value, KEYS *)">
                            <button @click="executeConsoleCommand()" class="px-6 py-2 bg-blue-600 text-white rounded-lg hover:bg-blue-700 transition-colors">
                                Execute
                            </button>
                        </div>
                    </div>
                </div>

                <div x-show="currentView === 'slowlog'" x-cloak>
                    <div class="flex items-center justify-between mb-6">
                        <h2 class="text-2xl font-bold">Slow Log</h2>
                        <button @click="refreshSlowlog()" class="px-4 py-2 bg-slate-700 text-white rounded-lg hover:bg-slate-600 transition-colors">
                            Refresh
                        </button>
                    </div>
                    <div class="bg-slate-800 rounded-xl border border-slate-700 overflow-hidden">
                        <table class="w-full">
                            <thead class="bg-slate-700/50">
                                <tr>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">ID</th>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">Timestamp</th>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">Duration</th>
                                    <th class="px-6 py-3 text-left text-xs font-medium text-slate-400 uppercase tracking-wider">Command</th>
                                </tr>
                            </thead>
                            <tbody class="divide-y divide-slate-700">
                                <template x-for="entry in slowlog" :key="entry.id">
                                    <tr class="hover:bg-slate-700/30">
                                        <td class="px-6 py-4 text-sm text-slate-400" x-text="entry.id"></td>
                                        <td class="px-6 py-4 text-sm text-slate-300" x-text="entry.start_time"></td>
                                        <td class="px-6 py-4">
                                            <span class="px-2 py-1 text-xs rounded-full bg-yellow-500/20 text-yellow-400" x-text="entry.duration"></span>
                                        </td>
                                        <td class="px-6 py-4 text-sm text-white font-mono" x-text="entry.command"></td>
                                    </tr>
                                </template>
                            </tbody>
                        </table>
                        <div x-show="slowlog.length === 0" class="p-8 text-center text-slate-400">
                            No slow log entries
                        </div>
                    </div>
                </div>
            </main>
        </div>

        <div x-show="showAddKeyModal" x-cloak class="fixed inset-0 bg-black/50 flex items-center justify-center z-50">
            <div class="bg-slate-800 rounded-xl p-6 w-full max-w-md border border-slate-700">
                <h3 class="text-lg font-semibold mb-4">Add Key</h3>
                <div class="space-y-4">
                    <div>
                        <label class="block text-sm text-slate-400 mb-1">Key</label>
                        <input type="text" x-model="newKey.key" class="w-full px-4 py-2 bg-slate-700 border border-slate-600 rounded-lg text-white focus:outline-none focus:ring-2 focus:ring-blue-500">
                    </div>
                    <div>
                        <label class="block text-sm text-slate-400 mb-1">Value</label>
                        <textarea x-model="newKey.value" rows="3" class="w-full px-4 py-2 bg-slate-700 border border-slate-600 rounded-lg text-white focus:outline-none focus:ring-2 focus:ring-blue-500"></textarea>
                    </div>
                    <div>
                        <label class="block text-sm text-slate-400 mb-1">Type</label>
                        <select x-model="newKey.type" class="w-full px-4 py-2 bg-slate-700 border border-slate-600 rounded-lg text-white focus:outline-none focus:ring-2 focus:ring-blue-500">
                            <option value="string">String</option>
                            <option value="list">List</option>
                            <option value="set">Set</option>
                            <option value="hash">Hash</option>
                        </select>
                    </div>
                    <div>
                        <label class="block text-sm text-slate-400 mb-1">Tags (comma-separated)</label>
                        <input type="text" x-model="newKey.tags" class="w-full px-4 py-2 bg-slate-700 border border-slate-600 rounded-lg text-white focus:outline-none focus:ring-2 focus:ring-blue-500">
                    </div>
                </div>
                <div class="flex gap-3 mt-6">
                    <button @click="showAddKeyModal = false" class="flex-1 py-2 bg-slate-700 text-slate-300 rounded-lg hover:bg-slate-600 transition-colors">Cancel</button>
                    <button @click="addKey()" class="flex-1 py-2 bg-blue-600 text-white rounded-lg hover:bg-blue-700 transition-colors">Add</button>
                </div>
            </div>
        </div>

        <div x-show="showJoinClusterModal" x-cloak class="fixed inset-0 bg-black/50 flex items-center justify-center z-50">
            <div class="bg-slate-800 rounded-xl p-6 w-full max-w-md border border-slate-700">
                <h3 class="text-lg font-semibold mb-4">Join Cluster</h3>
                <div class="space-y-4">
                    <div>
                        <label class="block text-sm text-slate-400 mb-1">Host</label>
                        <input type="text" x-model="joinCluster.host" class="w-full px-4 py-2 bg-slate-700 border border-slate-600 rounded-lg text-white focus:outline-none focus:ring-2 focus:ring-blue-500">
                    </div>
                    <div>
                        <label class="block text-sm text-slate-400 mb-1">Port</label>
                        <input type="number" x-model="joinCluster.port" class="w-full px-4 py-2 bg-slate-700 border border-slate-600 rounded-lg text-white focus:outline-none focus:ring-2 focus:ring-blue-500">
                    </div>
                </div>
                <div class="flex gap-3 mt-6">
                    <button @click="showJoinClusterModal = false" class="flex-1 py-2 bg-slate-700 text-slate-300 rounded-lg hover:bg-slate-600 transition-colors">Cancel</button>
                    <button @click="joinClusterNode()" class="flex-1 py-2 bg-blue-600 text-white rounded-lg hover:bg-blue-700 transition-colors">Join</button>
                </div>
            </div>
        </div>

        <div x-show="showViewKeyModal" x-cloak class="fixed inset-0 bg-black/50 flex items-center justify-center z-50">
            <div class="bg-slate-800 rounded-xl p-6 w-full max-w-lg border border-slate-700">
                <h3 class="text-lg font-semibold mb-4">Key Details</h3>
                <div class="space-y-3 font-mono text-sm">
                    <div class="flex justify-between">
                        <span class="text-slate-400">Key:</span>
                        <span class="text-white" x-text="viewingKey.key"></span>
                    </div>
                    <div class="flex justify-between">
                        <span class="text-slate-400">Type:</span>
                        <span class="text-blue-400" x-text="viewingKey.type"></span>
                    </div>
                    <div class="flex justify-between">
                        <span class="text-slate-400">TTL:</span>
                        <span class="text-white" x-text="viewingKey.ttl"></span>
                    </div>
                    <div class="flex justify-between">
                        <span class="text-slate-400">Size:</span>
                        <span class="text-white" x-text="formatBytes(viewingKey.size)"></span>
                    </div>
                    <div>
                        <span class="text-slate-400">Value:</span>
                        <pre class="mt-2 p-3 bg-slate-900 rounded-lg text-slate-300 text-xs overflow-auto max-h-48" x-text="viewingKey.value"></pre>
                    </div>
                </div>
                <button @click="showViewKeyModal = false" class="w-full mt-6 py-2 bg-slate-700 text-slate-300 rounded-lg hover:bg-slate-600 transition-colors">Close</button>
            </div>
        </div>

        <div x-show="showTagKeysModal" x-cloak class="fixed inset-0 bg-black/50 flex items-center justify-center z-50">
            <div class="bg-slate-800 rounded-xl p-6 w-full max-w-lg border border-slate-700">
                <h3 class="text-lg font-semibold mb-4">Keys for Tag: <span x-text="viewingTagName"></span></h3>
                <div class="max-h-64 overflow-auto space-y-2">
                    <template x-for="key in viewingTagKeys" :key="key">
                        <div class="px-3 py-2 bg-slate-700/50 rounded-lg font-mono text-sm text-slate-300" x-text="key"></div>
                    </template>
                </div>
                <button @click="showTagKeysModal = false" class="w-full mt-6 py-2 bg-slate-700 text-slate-300 rounded-lg hover:bg-slate-600 transition-colors">Close</button>
            </div>
        </div>

        <div x-show="notification.show" x-cloak
            x-transition:enter="transition ease-out duration-300"
            x-transition:enter-start="opacity-0 transform translate-y-2"
            x-transition:enter-end="opacity-100 transform translate-y-0"
            x-transition:leave="transition ease-in duration-200"
            x-transition:leave-start="opacity-100 transform translate-y-0"
            x-transition:leave-end="opacity-0 transform translate-y-2"
            class="fixed bottom-6 right-6 px-6 py-3 rounded-lg shadow-lg z-50"
            :class="notification.type === 'success' ? 'bg-green-600' : (notification.type === 'error' ? 'bg-red-600' : 'bg-blue-600')">
            <span x-text="notification.message"></span>
        </div>
    </div>

    <script>
        function adminApp() {
            return {
                authenticated: false,
                requiresAuth: true,
                loginPassword: '',
                loginError: '',
                currentView: 'dashboard',
                stats: { keys: 0, memory: 0, tags: 0, uptime: '0s', shards: 256, started_at: null },
                keys: [],
                filteredKeys: [],
                keySearch: '',
                tags: [],
                cluster: { state: 'ok', known_nodes: 1, size: 1, slots_assigned: 16384, current_epoch: 1, nodes: [] },
                slowlog: [],
                consoleHistory: [],
                consoleInput: '',
                recentActivity: [],
                topTags: [],
                showAddKeyModal: false,
                showJoinClusterModal: false,
                showViewKeyModal: false,
                showTagKeysModal: false,
                newKey: { key: '', value: '', type: 'string', tags: '' },
                joinCluster: { host: '127.0.0.1', port: 6379 },
                viewingKey: {},
                viewingTagName: '',
                viewingTagKeys: [],
                notification: { show: false, message: '', type: 'success' },
                refreshInterval: null,

                async init() {
                    try {
                        const resp = await fetch('/api/health');
                        const data = await resp.json();
                        this.requiresAuth = false;
                        this.authenticated = true;
                        await this.loadAll();
                        this.startAutoRefresh();
                    } catch (e) {
                        this.requiresAuth = true;
                    }
                },

                async login() {
                    try {
                        const resp = await fetch('/api/login', {
                            method: 'POST',
                            headers: { 'Content-Type': 'application/json' },
                            body: JSON.stringify({ password: this.loginPassword })
                        });
                        const data = await resp.json();
                        if (data.success) {
                            this.authenticated = true;
                            await this.loadAll();
                            this.startAutoRefresh();
                        } else {
                            this.loginError = 'Invalid password';
                        }
                    } catch (e) {
                        this.loginError = 'Login failed';
                    }
                },

                startAutoRefresh() {
                    this.refreshInterval = setInterval(() => this.refreshStats(), 5000);
                },

                async loadAll() {
                    await Promise.all([
                        this.refreshStats(),
                        this.refreshKeys(),
                        this.refreshTags(),
                        this.refreshCluster()
                    ]);
                },

                getAuthHeaders() {
                    return { 'Content-Type': 'application/json' };
                },

                async refreshStats() {
                    try {
                        const resp = await fetch('/api/stats', { headers: this.getAuthHeaders() });
                        const data = await resp.json();
                        this.stats = data;
                    } catch (e) {
                        console.error('Failed to refresh stats:', e);
                    }
                },

                async refreshKeys() {
                    try {
                        const resp = await fetch('/api/keys', { headers: this.getAuthHeaders() });
                        const data = await resp.json();
                        this.keys = data.keys || [];
                        this.filteredKeys = this.keys;
                    } catch (e) {
                        console.error('Failed to refresh keys:', e);
                    }
                },

                searchKeys() {
                    const search = this.keySearch.toLowerCase();
                    this.filteredKeys = this.keys.filter(k =>
                        k.key.toLowerCase().includes(search) ||
                        k.type.toLowerCase().includes(search)
                    );
                },

                async refreshTags() {
                    try {
                        const resp = await fetch('/api/tags', { headers: this.getAuthHeaders() });
                        const data = await resp.json();
                        this.tags = data.tags || [];
                        this.topTags = this.tags.slice(0, 5);
                    } catch (e) {
                        console.error('Failed to refresh tags:', e);
                    }
                },


                async refreshCluster() {
                    try {
                        const resp = await fetch('/api/cluster', { headers: this.getAuthHeaders() });
                        const data = await resp.json();
                        this.cluster = data;
                    } catch (e) {
                        console.error('Failed to refresh cluster:', e);
                    }
                },

                async refreshSlowlog() {
                    try {
                        const resp = await fetch('/api/slowlog', { headers: this.getAuthHeaders() });
                        const data = await resp.json();
                        this.slowlog = data.entries || [];
                    } catch (e) {
                        console.error('Failed to refresh slowlog:', e);
                    }
                },

                async addKey() {
                    try {
                        const tags = this.newKey.tags.split(',').map(t => t.trim()).filter(t => t);
                        const resp = await fetch('/api/keys', {
                            method: 'POST',
                            headers: this.getAuthHeaders(),
                            body: JSON.stringify({ ...this.newKey, tags })
                        });
                        const data = await resp.json();
                        if (data.result === 'OK') {
                            this.showAddKeyModal = false;
                            this.newKey = { key: '', value: '', type: 'string', tags: '' };
                            await this.refreshKeys();
                            await this.refreshStats();
                            this.notify('Key added successfully', 'success');
                        } else {
                            this.notify(data.reason || 'Failed to add key', 'error');
                        }
                    } catch (e) {
                        this.notify('Failed to add key', 'error');
                    }
                },

                async viewKey(key) {
                    try {
                        const resp = await fetch('/api/key/' + encodeURIComponent(key.key), { headers: this.getAuthHeaders() });
                        const data = await resp.json();
                        this.viewingKey = data;
                        this.showViewKeyModal = true;
                    } catch (e) {
                        this.notify('Failed to load key details', 'error');
                    }
                },

                async deleteKey(key) {
                    if (!confirm('Delete key "' + key + '"?')) return;
                    try {
                        const resp = await fetch('/api/key/' + encodeURIComponent(key), {
                            method: 'DELETE',
                            headers: this.getAuthHeaders()
                        });
                        const data = await resp.json();
                        if (data.deleted) {
                            await this.refreshKeys();
                            await this.refreshStats();
                            this.notify('Key deleted', 'success');
                        }
                    } catch (e) {
                        this.notify('Failed to delete key', 'error');
                    }
                },

                async viewTagKeys(tag) {
                    try {
                        const resp = await fetch('/api/tag/' + encodeURIComponent(tag), { headers: this.getAuthHeaders() });
                        const data = await resp.json();
                        this.viewingTagName = tag;
                        this.viewingTagKeys = data.keys || [];
                        this.showTagKeysModal = true;
                    } catch (e) {
                        this.notify('Failed to load tag keys', 'error');
                    }
                },

                async invalidateTag(tag) {
                    if (!confirm('Invalidate all keys with tag "' + tag + '"?')) return;
                    try {
                        const resp = await fetch('/api/invalidate/' + encodeURIComponent(tag), {
                            method: 'POST',
                            headers: this.getAuthHeaders()
                        });
                        const data = await resp.json();
                        await this.refreshKeys();
                        await this.refreshTags();
                        await this.refreshStats();
                        this.notify('Invalidated ' + data.keys_deleted + ' keys', 'success');
                    } catch (e) {
                        this.notify('Failed to invalidate tag', 'error');
                    }
                },



                async joinClusterNode() {
                    try {
                        const resp = await fetch('/api/cluster/join', {
                            method: 'POST',
                            headers: this.getAuthHeaders(),
                            body: JSON.stringify(this.joinCluster)
                        });
                        const data = await resp.json();
                        this.showJoinClusterModal = false;
                        this.notify(data.message || 'Joined cluster', 'success');
                        await this.refreshCluster();
                    } catch (e) {
                        this.notify('Failed to join cluster', 'error');
                    }
                },

                async executeConsoleCommand() {
                    if (!this.consoleInput.trim()) return;
                    const input = this.consoleInput.trim();
                    this.consoleHistory.push({ type: 'command', text: input });
                    this.consoleInput = '';

                    const parts = input.split(/\s+/);
                    const cmd = parts[0].toUpperCase();
                    const args = parts.slice(1);

                    try {
                        const resp = await fetch('/api/execute', {
                            method: 'POST',
                            headers: this.getAuthHeaders(),
                            body: JSON.stringify({ command: cmd, args: args })
                        });
                        const data = await resp.json();
                        let result = data.result;
                        if (typeof result === 'object') {
                            result = JSON.stringify(result, null, 2);
                        }
                        this.consoleHistory.push({ type: 'result', text: result !== null ? String(result) : '(nil)' });
                    } catch (e) {
                        this.consoleHistory.push({ type: 'error', text: 'Error: ' + e.message });
                    }

                    this.$nextTick(() => {
                        const el = document.getElementById('console-output');
                        if (el) el.scrollTop = el.scrollHeight;
                    });
                },

                formatBytes(bytes) {
                    if (bytes === 0) return '0 B';
                    const k = 1024;
                    const sizes = ['B', 'KB', 'MB', 'GB'];
                    const i = Math.floor(Math.log(bytes) / Math.log(k));
                    return parseFloat((bytes / Math.pow(k, i)).toFixed(2)) + ' ' + sizes[i];
                },

                notify(message, type = 'success') {
                    this.notification = { show: true, message, type };
                    setTimeout(() => { this.notification.show = false; }, 3000);
                }
            };
        }
    </script>
</body>
</html>
`

// restSetCommands is the REST key write as commands, for the AOF and the
// replicas: the value of the requested type, its tags and its TTL.
func restSetCommands(key, typ, value string, deadline int64, tags []string) []command.ExecutedCommand {
	b := func(parts ...string) [][]byte {
		out := make([][]byte, len(parts))
		for i, p := range parts {
			out[i] = []byte(p)
		}
		return out
	}
	var cmds []command.ExecutedCommand
	switch strings.ToLower(typ) {
	case "list":
		cmds = append(cmds, command.ExecutedCommand{Name: "DEL", Args: b(key)},
			command.ExecutedCommand{Name: "RPUSH", Args: b(key, value)})
	case "set":
		cmds = append(cmds, command.ExecutedCommand{Name: "DEL", Args: b(key)},
			command.ExecutedCommand{Name: "SADD", Args: b(key, value)})
	case "hash":
		cmds = append(cmds, command.ExecutedCommand{Name: "DEL", Args: b(key)},
			command.ExecutedCommand{Name: "HSET", Args: b(key, "value", value)})
	default:
		cmds = append(cmds, command.ExecutedCommand{Name: "SET", Args: b(key, value)})
	}
	if len(tags) > 0 {
		cmds = append(cmds, command.ExecutedCommand{Name: "ADDTAG", Args: b(append([]string{key}, tags...)...)})
	}
	if deadline > 0 {
		cmds = append(cmds, command.ExecutedCommand{Name: "PEXPIREAT", Args: b(key, strconv.FormatInt(deadline, 10))})
	}
	return cmds
}

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// ── CORS ──────────────────────────────────────────────────────────────────────

// corsMiddleware adds CORS headers to every response.
// allowedOrigins is a comma-separated list of origins; "*" allows all (dev default).
// When a specific list is provided, only matching origins get the allow header.
func corsMiddleware(allowedOrigins string) func(http.Handler) http.Handler {
	origins := splitTrim(allowedOrigins)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			matched := resolveOrigin(origins, origin)
			if matched != "" {
				w.Header().Set("Access-Control-Allow-Origin", matched)
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key")

			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusOK)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func splitTrim(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// resolveOrigin returns the value to set in Access-Control-Allow-Origin.
// Returns "*" if no restrictions configured, the matched origin if found,
// or "" if the origin is not allowed.
func resolveOrigin(allowed []string, origin string) string {
	if len(allowed) == 0 {
		return "*" // no restriction configured → dev mode
	}
	for _, a := range allowed {
		if a == "*" || a == origin {
			return a
		}
	}
	return "" // origin not in allowlist
}

// ── Rate limiter ──────────────────────────────────────────────────────────────

// ipRateLimiter maintains one token-bucket limiter per client IP.
// Limiters are created on first request and never evicted (fine for a bounded
// tracker client set; add a cleanup ticker if you expect unbounded IPs).
type ipRateLimiter struct {
	mu      sync.Mutex
	clients map[string]*rate.Limiter
	limit   rate.Limit
	burst   int
}

func newIPRateLimiter(r rate.Limit, b int) *ipRateLimiter {
	return &ipRateLimiter{
		clients: make(map[string]*rate.Limiter),
		limit:   r,
		burst:   b,
	}
}

func (l *ipRateLimiter) get(ip string) *rate.Limiter {
	l.mu.Lock()
	defer l.mu.Unlock()
	if lim, ok := l.clients[ip]; ok {
		return lim
	}
	lim := rate.NewLimiter(l.limit, l.burst)
	l.clients[ip] = lim
	return lim
}

// rateLimitMiddleware rejects requests with 429 when the per-IP bucket is empty.
func rateLimitMiddleware(lim *ipRateLimiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		if !lim.get(ip).Allow() {
			http.Error(w, "rate limit exceeded — slow down", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ── Ingest API key ────────────────────────────────────────────────────────────

// ingestKeyMiddleware enforces INGEST_KEY on POST /events.
// Clients must send one of:
//
//	Authorization: Bearer <key>
//	X-API-Key: <key>
//
// If key is empty the middleware is a no-op (dev mode — no key required).
func ingestKeyMiddleware(key string, next http.Handler) http.Handler {
	if key == "" {
		return next // dev mode
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			got := r.Header.Get("X-API-Key")
			if got == "" {
				got = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			}
			if !hmac.Equal([]byte(got), []byte(key)) {
				http.Error(w, "invalid or missing API key", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// ── JWT (HS256, no external library) ─────────────────────────────────────────

type jwtPayload struct {
	Sub string `json:"sub"`
	Exp int64  `json:"exp"`
	Iat int64  `json:"iat"`
}

var jwtHeader = base64.RawURLEncoding.EncodeToString(
	[]byte(`{"alg":"HS256","typ":"JWT"}`),
)

// newJWTToken creates a signed HS256 token with the given subject and TTL.
func newJWTToken(secret, subject string, ttl time.Duration) (string, error) {
	now := time.Now()
	raw, err := json.Marshal(jwtPayload{
		Sub: subject,
		Exp: now.Add(ttl).Unix(),
		Iat: now.Unix(),
	})
	if err != nil {
		return "", err
	}
	unsigned := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(raw)
	return unsigned + "." + jwtSign(secret, unsigned), nil
}

// parseJWTToken verifies the signature and expiry, returning the subject.
func parseJWTToken(secret, token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", fmt.Errorf("malformed token")
	}
	unsigned := parts[0] + "." + parts[1]
	if !hmac.Equal([]byte(jwtSign(secret, unsigned)), []byte(parts[2])) {
		return "", fmt.Errorf("invalid signature")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", fmt.Errorf("decode payload: %w", err)
	}
	var p jwtPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return "", fmt.Errorf("parse payload: %w", err)
	}
	if time.Now().Unix() > p.Exp {
		return "", fmt.Errorf("token expired")
	}
	return p.Sub, nil
}

func jwtSign(secret, data string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(data))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// jwtMiddleware validates Bearer tokens on protected routes.
// SSE clients may pass the token as ?token=<jwt> since EventSource
// does not support custom headers in the browser.
// If secret is empty the middleware is a no-op (dev mode).
func jwtMiddleware(secret string, next http.Handler) http.Handler {
	if secret == "" {
		return next // dev mode
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Header takes priority; fall back to query param for SSE clients.
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if token == "" {
			http.Error(w, "authorization required", http.StatusUnauthorized)
			return
		}
		if _, err := parseJWTToken(secret, token); err != nil {
			http.Error(w, "invalid or expired token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ── Login handler ─────────────────────────────────────────────────────────────

// loginHandler handles POST /auth/login → returns a 24-hour JWT.
// If secret is empty (auth not enabled), responds 404.
func loginHandler(secret, wantUser, wantPass string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if secret == "" {
			http.Error(w, "auth not enabled", http.StatusNotFound)
			return
		}
		var creds struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&creds); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		// Constant-time comparison to prevent timing attacks.
		userOK := hmac.Equal([]byte(creds.Username), []byte(wantUser))
		passOK := hmac.Equal([]byte(creds.Password), []byte(wantPass))
		if !userOK || !passOK {
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
		token, err := newJWTToken(secret, creds.Username, 24*time.Hour)
		if err != nil {
			http.Error(w, "token generation failed", http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{
			"token":      token,
			"expires_in": "86400",
		})
	}
}

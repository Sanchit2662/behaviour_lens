package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"golang.org/x/time/rate"

	"behaviourlens/internal/db"
	"behaviourlens/internal/engine"
	"behaviourlens/internal/models"
	"behaviourlens/internal/pubsub"
	"behaviourlens/internal/state"
)

// ── global singletons ─────────────────────────────────────────────────────────

var (
	eventChannel = make(chan models.Event, 1000)
	hub          = newSSEHub()

	// Initialised in main() — nil when the optional service is not configured.
	manager *state.StateManager
	store   *db.Store             // nil → in-memory only
	rdb     *pubsub.Client        // nil → direct SSE broadcast (single-instance mode)
	webhook *webhookDispatcher    // nil → no webhook alerts
)

// ── health ────────────────────────────────────────────────────────────────────

func healthHandler(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{
		"status":    "ok",
		"timestamp": time.Now().UnixMilli(),
	}

	// DB health — only present when a database is configured.
	if store != nil {
		hCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := store.Ping(hCtx); err != nil {
			resp["db"] = "error: " + err.Error()
			resp["status"] = "degraded"
		} else {
			resp["db"] = "ok"
		}
	}

	// Redis health — only present when Redis is configured.
	if rdb != nil {
		hCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := rdb.Ping(hCtx); err != nil {
			resp["redis"] = "error: " + err.Error()
			resp["status"] = "degraded"
		} else {
			resp["redis"] = "ok"
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

// ── /events ───────────────────────────────────────────────────────────────────

func eventHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {

	case http.MethodPost:
		var e models.Event

		err := json.NewDecoder(r.Body).Decode(&e)
		if err != nil {
			http.Error(w, "Invalid JSON", http.StatusBadRequest)
			return
		}

		// Sanitize — trim whitespace before any validation.
		e.UserID = strings.TrimSpace(e.UserID)
		e.Action = strings.TrimSpace(e.Action)
		e.Page = strings.TrimSpace(e.Page)

		if e.UserID == "" || e.Action == "" || e.Page == "" || e.Timestamp == 0 {
			http.Error(w, "Missing required fields", http.StatusBadRequest)
			return
		}

		if len(e.UserID) > 200 {
			http.Error(w, "user_id too long (max 200 chars)", http.StatusBadRequest)
			return
		}
		if len(e.Page) > 500 {
			http.Error(w, "page too long (max 500 chars)", http.StatusBadRequest)
			return
		}

		if !models.ValidActions[e.Action] {
			http.Error(w, "Invalid action: must be one of click, scroll, idle, navigate, abandon, tab_hidden, tab_visible, confirm, purchase", http.StatusBadRequest)
			return
		}

		select {
		case eventChannel <- e:
			writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
		default:
			http.Error(w, "Server overloaded", http.StatusServiceUnavailable)
		}

	case http.MethodGet:
		userID := r.URL.Query().Get("user_id")
		if userID == "" {
			http.Error(w, "user_id query param required", http.StatusBadRequest)
			return
		}

		events, exists := manager.GetUserEvents(userID)
		if !exists {
			http.Error(w, "No events found for user", http.StatusNotFound)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(events)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// ── POST /events/batch ────────────────────────────────────────────────────────

// batchEventHandler accepts an array of events from the SDK.
// Each event is validated and enqueued individually.
// Returns 202 with a count of accepted events.
func batchEventHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var events []models.Event
	if err := json.NewDecoder(r.Body).Decode(&events); err != nil {
		http.Error(w, "Invalid JSON array", http.StatusBadRequest)
		return
	}

	if len(events) == 0 {
		writeJSON(w, http.StatusAccepted, map[string]any{"accepted": 0})
		return
	}

	// Cap batch size to prevent abuse.
	const maxBatch = 100
	if len(events) > maxBatch {
		events = events[:maxBatch]
	}

	accepted := 0
	for _, e := range events {
		e.UserID = strings.TrimSpace(e.UserID)
		e.Action = strings.TrimSpace(e.Action)
		e.Page = strings.TrimSpace(e.Page)

		if e.UserID == "" || e.Action == "" || e.Page == "" || e.Timestamp == 0 {
			continue
		}
		if len(e.UserID) > 200 || len(e.Page) > 500 {
			continue
		}
		if !models.ValidActions[e.Action] {
			continue
		}

		select {
		case eventChannel <- e:
			accepted++
		default:
			// Channel full — drop remaining events, return what we accepted so far.
			writeJSON(w, http.StatusAccepted, map[string]any{"accepted": accepted})
			return
		}
	}

	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": accepted})
}

// ── /api/users/{id}/events ────────────────────────────────────────────────────

// userEventsHandler serves GET /api/users/{id}/events.
// It extracts the user ID from the URL path and returns the current event window.
func userEventsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Path: /api/users/{id}/events  →  trim prefix and suffix to get id.
	path := strings.TrimPrefix(r.URL.Path, "/api/users/")
	path = strings.TrimSuffix(path, "/events")
	userID := strings.TrimSpace(path)

	if userID == "" {
		http.Error(w, "user_id missing from path", http.StatusBadRequest)
		return
	}

	events, exists := manager.GetUserEvents(userID)
	if !exists {
		http.Error(w, "No events found for user", http.StatusNotFound)
		return
	}

	writeJSON(w, http.StatusOK, events)
}

// ── consumer goroutine ────────────────────────────────────────────────────────

// startConsumer drains the event channel, updates state, runs the rule engine,
// generates explanations, stores patterns, and broadcasts new patterns.
//
// Broadcast path:
//   - Redis configured  → publish to Redis channel; all instances receive and
//     broadcast to their own SSE clients (horizontal scaling).
//   - Redis not configured → broadcast directly to the local SSE hub (single-instance mode).
func startConsumer(ai *engine.AIExplainer) {
	ruleEngine := engine.NewRuleEngine()

	go func() {
		for event := range eventChannel {
			snapshot := manager.ProcessEvent(event)
			patterns := ruleEngine.Evaluate(snapshot)

			for _, p := range patterns {
				p.Explanation = engine.ExplainPatternWithAI(p, snapshot, ai)
				manager.StorePattern(p)

				// Fire webhook alert (async, non-blocking).
				if webhook != nil {
					webhook.dispatch(p)
				}

				if rdb != nil {
					// Publish to Redis — all instances (including this one) will
					// receive it via the subscriber started in main().
					pubCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					if err := rdb.Publish(pubCtx, pubsub.ChannelPatterns, p); err != nil {
						log.Printf("redis: publish failed, broadcasting locally: %v", err)
						hub.BroadcastPattern(p)
					}
					cancel()
				} else {
					hub.BroadcastPattern(p)
				}

				log.Printf("pattern detected: type=%s user=%s page=%s severity=%s | %s",
					p.Type, p.UserID, p.Page, p.Severity, p.Explanation)
			}
		}
	}()
}

// ── entry point ───────────────────────────────────────────────────────────────

func main() {
	// ── Configuration from environment ───────────────────────────────────────
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	// Security config — all optional; leaving them unset keeps dev behavior unchanged.
	ingestKey     := os.Getenv("INGEST_KEY")      // API key for POST /events
	dashSecret    := os.Getenv("DASHBOARD_SECRET") // JWT signing secret for /api/*
	dashUser      := os.Getenv("DASHBOARD_USER")   // dashboard login username
	dashPass      := os.Getenv("DASHBOARD_PASSWORD") // dashboard login password
	allowedOrigins := os.Getenv("ALLOWED_ORIGINS") // comma-separated CORS origins

	if dashUser == "" {
		dashUser = "admin" // sensible default username
	}

	webhookURL         := os.Getenv("WEBHOOK_URL")
	webhookMinSeverity := os.Getenv("WEBHOOK_MIN_SEVERITY")

	if ingestKey != "" {
		log.Println("security: ingest API key enabled")
	}
	if dashSecret != "" {
		log.Println("security: JWT dashboard auth enabled")
	}

	// Optional AI explanation layer (PRD §6).
	// Set ANTHROPIC_API_KEY to enable; leave unset for fully rule-based mode.
	ai := engine.NewAIExplainer(os.Getenv("ANTHROPIC_API_KEY"))
	if ai != nil {
		log.Println("AI explanation layer enabled (claude-haiku)")
	} else {
		log.Println("AI explanation disabled — using rule-based explanations")
	}

	// Shutdown context: cancelled when OS signal arrives.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Optional Postgres persistence layer.
	// Set DATABASE_URL to enable; leave unset for pure in-memory mode.
	if dsn := os.Getenv("DATABASE_URL"); dsn != "" {
		var err error
		store, err = db.New(ctx, dsn)
		if err != nil {
			log.Fatalf("db: %v", err)
		}
		defer store.Close()
		log.Println("database connected — persistence enabled")
	} else {
		log.Println("DATABASE_URL not set — running in-memory only")
	}

	// Optional Redis pub/sub for horizontal scaling.
	// Set REDIS_URL to enable (e.g. "redis://localhost:6379").
	// When enabled, patterns are published to Redis so all instances broadcast them.
	if redisURL := os.Getenv("REDIS_URL"); redisURL != "" {
		var err error
		rdb, err = pubsub.New(ctx, redisURL)
		if err != nil {
			log.Fatalf("redis: %v", err)
		}
		defer rdb.Close()

		// Subscribe: receive patterns published by any instance and broadcast locally.
		rdb.Subscribe(ctx, pubsub.ChannelPatterns, func(data []byte) {
			var p models.Pattern
			if err := json.Unmarshal(data, &p); err != nil {
				log.Printf("redis: unmarshal pattern: %v", err)
				return
			}
			hub.BroadcastPattern(p)
		})

		log.Println("redis connected — pub/sub enabled (horizontal scaling mode)")
	} else {
		log.Println("REDIS_URL not set — single-instance broadcast mode")
	}

	// Init state manager (with or without DB).
	manager = state.NewStateManager(5*time.Minute, 200, store)

	// Restore patterns from DB so history survives restarts.
	manager.LoadFromDB(ctx)

	// Optional webhook alerts.
	webhook = newWebhookDispatcher(webhookURL, webhookMinSeverity)
	if webhook != nil {
		log.Printf("webhook alerts enabled (min severity: %s) → %s", webhookMinSeverity, webhookURL)
	}

	startConsumer(ai)

	// Stats ticker stops cleanly when ctx is cancelled.
	hub.StartStatsTicker(ctx, 5*time.Second, manager.GetMetrics)

	// ── Rate limiter: 60 req/s per IP, burst 120 ─────────────────────────────
	limiter := newIPRateLimiter(rate.Limit(60), 120)

	// jwt wraps a handler with JWT auth (no-op when dashSecret is empty).
	jwt := func(h http.Handler) http.Handler { return jwtMiddleware(dashSecret, h) }

	mux := http.NewServeMux()

	// Demo sandbox — self-contained e-commerce site with tracker pre-installed
	mux.HandleFunc("/demo", demoHandler)

	// Auth endpoint — always available regardless of auth mode
	mux.HandleFunc("/auth/login", loginHandler(dashSecret, dashUser, dashPass))

	// Core ingestion — rate limited + optional API key
	ingest := rateLimitMiddleware(limiter, ingestKeyMiddleware(ingestKey, http.HandlerFunc(eventHandler)))
	mux.Handle("/events", ingest)

	// Batch ingestion — SDK sends arrays of events in one request
	mux.Handle("/events/batch", rateLimitMiddleware(limiter,
		ingestKeyMiddleware(ingestKey, http.HandlerFunc(batchEventHandler)),
	))

	// SDK — serve the tracker.js file (public, no auth)
	mux.HandleFunc("/sdk/tracker.js", sdkHandler)

	// Health check — public, no auth
	mux.HandleFunc("/health", healthHandler)

	// Pattern & stats queries — protected by JWT (no-op in dev)
	mux.Handle("/api/patterns/trends", jwt(http.HandlerFunc(trendsHandler)))
	mux.Handle("/api/patterns", jwt(http.HandlerFunc(patternsHandler)))
	mux.Handle("/api/patterns/", jwt(http.HandlerFunc(resolvePatternHandler)))
	mux.Handle("/api/stats", jwt(http.HandlerFunc(statsHandler)))

	// User queries — protected by JWT
	mux.Handle("/api/users/active", jwt(http.HandlerFunc(activeUsersHandler)))
	mux.Handle("/api/users/", jwt(http.HandlerFunc(userEventsHandler)))

	// Real-time SSE stream — protected by JWT (supports ?token= for EventSource)
	mux.Handle("/api/stream", jwt(streamHandler(hub)))

	// SPA — catch-all, must be last. Serves the embedded React build.
	// Falls back to index.html for any path the file server doesn't recognise.
	mux.Handle("/", uiHandler())

	cors := corsMiddleware(allowedOrigins)
	server := &http.Server{
		Addr:    ":" + port,
		Handler: cors(mux),
	}

	// Start serving in a goroutine so we can block on the signal channel below.
	go func() {
		log.Printf("BehaviourLens server started on :%s", port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server: %v", err)
		}
	}()

	// Block until SIGINT or SIGTERM.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("Shutting down gracefully…")
	cancel() // stop stats ticker and any context-aware goroutines

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("server shutdown error: %v", err)
	}
	log.Println("Server stopped.")
}

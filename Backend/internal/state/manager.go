package state

import (
	"context"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"behaviourlens/internal/db"
	"behaviourlens/internal/models"
)

// active window used for the "active users" count in metrics.
const activeWindow = 60 * time.Second

const maxPatterns = 500 // maximum patterns kept in memory

// ActiveUser is a lightweight snapshot of a user's current presence.
// Used by GET /api/users/active — avoids exposing full UserState to the API layer.
type ActiveUser struct {
	UserID      string `json:"user_id"`
	CurrentPage string `json:"current_page"`
	LastSeen    int64  `json:"last_seen"` // unix epoch ms
}

type StateManager struct {
	states         map[string]*models.UserState
	mu             sync.RWMutex
	windowDuration time.Duration
	maxEvents      int

	// Pattern store — global across all users, bounded to maxPatterns.
	// Protected by mu (same lock as states; avoids a second lock).
	patterns []models.Pattern

	// Counters use atomic ops so they can be read without holding mu.
	totalEvents   atomic.Int64
	totalPatterns atomic.Int64

	// Optional database store. nil = in-memory only mode.
	store *db.Store
}

func NewStateManager(window time.Duration, maxEvents int, store *db.Store) *StateManager {
	return &StateManager{
		states:         make(map[string]*models.UserState),
		windowDuration: window,
		maxEvents:      maxEvents,
		store:          store,
	}
}

// LoadFromDB pre-populates the in-memory pattern store from the database.
// Should be called once at startup after NewStateManager.
// Safe to call when store is nil (no-op).
func (sm *StateManager) LoadFromDB(ctx context.Context) {
	if sm.store == nil {
		return
	}

	patterns, err := sm.store.LoadPatterns(ctx, maxPatterns)
	if err != nil {
		log.Printf("db: failed to load patterns on startup: %v", err)
		return
	}

	sm.mu.Lock()
	sm.patterns = patterns
	sm.totalPatterns.Store(int64(len(patterns)))
	sm.mu.Unlock()

	log.Printf("db: loaded %d patterns from database", len(patterns))
}

// ProcessEvent updates user state for the incoming event and returns a
// deep-copied snapshot of the updated state. The copy is safe to read
// outside the lock (e.g. in the rule engine) without further synchronization.
func (sm *StateManager) ProcessEvent(e models.Event) models.UserState {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	state, exists := sm.states[e.UserID]
	if !exists {
		state = &models.UserState{
			UserID:          e.UserID,
			SessionStart:    e.Timestamp,
			PageVisitCounts: make(map[string]int),
			TabVisible:      true,
		}
		sm.states[e.UserID] = state
	}

	// Count every event that successfully enters the pipeline.
	sm.totalEvents.Add(1)

	// Update basic tracking fields
	state.Events = append(state.Events, e)
	state.CurrentPage = e.Page
	state.LastSeen = e.Timestamp

	// PageVisitCounts is NOT incremented here.
	// It is rebuilt from the surviving window after trimEvents runs,
	// so it always reflects only the current window — never stale history.

	if e.Action == models.ActionTabHidden {
		state.TabVisible = false
	}

	if e.Action == models.ActionTabVisible {
		state.TabVisible = true
	}

	if e.Page == "/cart" {
		state.CheckoutDepth = 1
	}
	if e.Page == "/checkout" {
		state.CheckoutDepth = 2
	}
	if e.Page == "/payment" {
		state.CheckoutDepth = 3
	}

	sm.trimEvents(state)

	// Return a deep copy so the rule engine can read state outside this lock.
	// We copy Events and PageVisitCounts because they are reference types;
	// all scalar fields copy by value automatically.
	eventsCopy := make([]models.Event, len(state.Events))
	copy(eventsCopy, state.Events)

	countsCopy := make(map[string]int, len(state.PageVisitCounts))
	for k, v := range state.PageVisitCounts {
		countsCopy[k] = v
	}

	return models.UserState{
		UserID:          state.UserID,
		Events:          eventsCopy,
		CurrentPage:     state.CurrentPage,
		LastSeen:        state.LastSeen,
		SessionStart:    state.SessionStart,
		PageVisitCounts: countsCopy,
		TabVisible:      state.TabVisible,
		CheckoutDepth:   state.CheckoutDepth,
	}
}

func (sm *StateManager) trimEvents(state *models.UserState) {
	cutoff := time.Now().Add(-sm.windowDuration).UnixMilli()

	filtered := state.Events[:0]
	for _, e := range state.Events {
		if e.Timestamp >= cutoff {
			filtered = append(filtered, e)
		}
	}
	state.Events = filtered

	if len(state.Events) > sm.maxEvents {
		state.Events = state.Events[len(state.Events)-sm.maxEvents:]
	}

	// Rebuild PageVisitCounts from only the events still in the window.
	// This ensures loop detection always works on current data, not full history.
	state.PageVisitCounts = make(map[string]int)
	for _, e := range state.Events {
		if e.Action == models.ActionNavigate {
			state.PageVisitCounts[e.Page]++
		}
	}
}

func (sm *StateManager) GetUserEvents(userID string) ([]models.Event, bool) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	state, exists := sm.states[userID]
	if !exists {
		return nil, false
	}

	copied := make([]models.Event, len(state.Events))
	copy(copied, state.Events)

	return copied, true
}

func (sm *StateManager) GetActiveUsers(within time.Duration) int {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	cutoff := time.Now().Add(-within).UnixMilli()
	count := 0

	for _, state := range sm.states {
		if state.LastSeen >= cutoff {
			count++
		}
	}

	return count
}

// GetAllActiveUsers returns a snapshot of every user seen within the given duration.
// Each entry contains only the fields the dashboard needs — not the full event history.
func (sm *StateManager) GetAllActiveUsers(within time.Duration) []ActiveUser {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	cutoff := time.Now().Add(-within).UnixMilli()
	result := make([]ActiveUser, 0) // non-nil so JSON encodes as [] not null

	for _, state := range sm.states {
		if state.LastSeen >= cutoff {
			result = append(result, ActiveUser{
				UserID:      state.UserID,
				CurrentPage: state.CurrentPage,
				LastSeen:    state.LastSeen,
			})
		}
	}

	return result
}

// StorePattern appends a detected pattern to the global store.
// If the store exceeds maxPatterns, the oldest entry is evicted.
// If a database store is configured, it also persists asynchronously.
func (sm *StateManager) StorePattern(p models.Pattern) {
	sm.mu.Lock()
	sm.patterns = append(sm.patterns, p)
	if len(sm.patterns) > maxPatterns {
		sm.patterns = sm.patterns[1:]
	}
	sm.totalPatterns.Add(1)
	sm.mu.Unlock()

	if sm.store != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := sm.store.InsertPattern(ctx, p); err != nil {
				log.Printf("db: insert pattern: %v", err)
			}
		}()
	}
}

// GetPatterns returns up to `limit` patterns, most recent first.
// Passing limit <= 0 returns all stored patterns.
// Returns a defensive copy — callers cannot mutate internal state.
func (sm *StateManager) GetPatterns(limit int) []models.Pattern {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	src := sm.patterns
	if limit > 0 && limit < len(src) {
		// Take the last `limit` entries (they are the most recent).
		src = src[len(src)-limit:]
	}

	// Return a copy in reverse order so index 0 is the most recent pattern.
	result := make([]models.Pattern, len(src))
	for i, p := range src {
		result[len(src)-1-i] = p
	}
	return result
}

// ResolvePattern marks a pattern as resolved by ID.
// Returns the updated pattern and true if found; zero value and false otherwise.
// If a database store is configured, it also persists the change asynchronously.
func (sm *StateManager) ResolvePattern(id string) (models.Pattern, bool) {
	sm.mu.Lock()
	var found models.Pattern
	var ok bool
	for i := range sm.patterns {
		if sm.patterns[i].PatternID == id {
			sm.patterns[i].Resolved = true
			found = sm.patterns[i]
			ok = true
			break
		}
	}
	sm.mu.Unlock()

	if ok && sm.store != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := sm.store.UpdateResolved(ctx, id); err != nil {
				log.Printf("db: update resolved: %v", err)
			}
		}()
	}

	return found, ok
}

// GetTrends returns `hours` hourly buckets (oldest first) covering the last
// `hours` hours, counting patterns by type within each bucket.
// Empty hours are included as zero-value buckets so the chart has a fixed width.
func (sm *StateManager) GetTrends(hours int) []models.TrendBucket {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	now := time.Now().UTC()
	cutoff := now.Add(-time.Duration(hours) * time.Hour)

	type bucket struct{ h, nl, a int }
	buckets := make(map[int64]*bucket)

	for _, p := range sm.patterns {
		ts := time.UnixMilli(p.DetectedAt).UTC()
		if ts.Before(cutoff) {
			continue
		}
		key := ts.Truncate(time.Hour).Unix()
		if buckets[key] == nil {
			buckets[key] = &bucket{}
		}
		b := buckets[key]
		switch p.Type {
		case models.PatternHesitation:
			b.h++
		case models.PatternNavigationLoop:
			b.nl++
		case models.PatternAbandonment:
			b.a++
		}
	}

	result := make([]models.TrendBucket, hours)
	for i := 0; i < hours; i++ {
		hourStart := now.Add(-time.Duration(hours-1-i) * time.Hour).Truncate(time.Hour)
		tb := models.TrendBucket{Hour: hourStart.Format(time.RFC3339)}
		if b := buckets[hourStart.Unix()]; b != nil {
			tb.Hesitation = b.h
			tb.NavigationLoop = b.nl
			tb.Abandonment = b.a
			tb.Total = b.h + b.nl + b.a
		}
		result[i] = tb
	}
	return result
}

// GetMetrics returns a point-in-time SystemMetrics snapshot.
// Atomic counters are read without holding mu; the states map is read under RLock.
func (sm *StateManager) GetMetrics() models.SystemMetrics {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	cutoff := time.Now().Add(-activeWindow).UnixMilli()
	activeCount := 0
	totalUsers := len(sm.states)

	for _, state := range sm.states {
		if state.LastSeen >= cutoff {
			activeCount++
		}
	}

	// Compute abandonment rate: abandonment patterns emitted / total users seen.
	// We scan the live pattern slice here (already under RLock).
	abandonCount := 0
	for _, p := range sm.patterns {
		if p.Type == models.PatternAbandonment {
			abandonCount++
		}
	}

	var abandonRate float64
	if totalUsers > 0 {
		abandonRate = float64(abandonCount) / float64(totalUsers)
	}

	return models.SystemMetrics{
		TotalEvents:      sm.totalEvents.Load(),
		ActiveUsers:      activeCount,
		PatternsDetected: sm.totalPatterns.Load(),
		AbandonmentRate:  abandonRate,
		AsOf:             time.Now().UnixMilli(),
	}
}

package oidc

import (
	"sync"
	"time"
)

type State struct {
	ProviderID   string
	State        string
	Nonce        string
	CodeVerifier string
	RedirectTo   string
	CreatedAt    time.Time
}

const DefaultMaxStates = 10000

type StateStore struct {
	mu        sync.Mutex
	ttl       time.Duration
	maxStates int
	states    map[string]State
}

func NewStateStore(ttl time.Duration) *StateStore {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &StateStore{
		ttl:       ttl,
		maxStates: DefaultMaxStates,
		states:    make(map[string]State),
	}
}

func (s *StateStore) Save(state State) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	if state.CreatedAt.IsZero() {
		state.CreatedAt = now
	}

	// Lazily evict all expired entries on Save to prevent unbounded memory growth.
	for k, v := range s.states {
		if now.Sub(v.CreatedAt) > s.ttl {
			delete(s.states, k)
		}
	}

	maxCap := s.maxStates
	if maxCap <= 0 {
		maxCap = DefaultMaxStates
	}

	// Enforce maximum capacity by evicting the earliest-expiring (oldest CreatedAt) entries.
	if _, exists := s.states[state.State]; !exists && len(s.states) >= maxCap {
		for len(s.states) >= maxCap {
			var oldestKey string
			var oldestTime time.Time
			first := true
			for k, v := range s.states {
				if first || v.CreatedAt.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.CreatedAt
					first = false
				}
			}
			if first {
				break
			}
			delete(s.states, oldestKey)
		}
	}

	s.states[state.State] = state
}

func (s *StateStore) Consume(value string) (State, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	state, ok := s.states[value]
	if !ok {
		return State{}, false
	}
	delete(s.states, value)
	if time.Since(state.CreatedAt) > s.ttl {
		return State{}, false
	}
	return state, true
}

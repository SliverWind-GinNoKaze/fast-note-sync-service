package oidc

import (
	"testing"
	"time"
)

func TestStateStoreConsumeRemovesState(t *testing.T) {
	store := NewStateStore(time.Minute)
	state := State{
		ProviderID:   "dex",
		State:        "state-1",
		Nonce:        "nonce-1",
		CodeVerifier: "verifier-1",
		RedirectTo:   "/webgui/",
	}

	store.Save(state)
	got, ok := store.Consume("state-1")
	if !ok {
		t.Fatal("Consume() ok = false, want true")
	}
	if got.ProviderID != "dex" || got.Nonce != "nonce-1" || got.CodeVerifier != "verifier-1" || got.RedirectTo != "/webgui/" {
		t.Fatalf("Consume() = %#v", got)
	}

	if _, ok := store.Consume("state-1"); ok {
		t.Fatal("Consume() ok = true after first consume, want false")
	}
}

func TestStateStoreConsumeRejectsExpiredState(t *testing.T) {
	store := NewStateStore(10 * time.Millisecond)
	store.Save(State{
		State:        "state-1",
		Nonce:        "nonce-1",
		CodeVerifier: "verifier-1",
	})

	time.Sleep(20 * time.Millisecond)
	if _, ok := store.Consume("state-1"); ok {
		t.Fatal("Consume() ok = true for expired state, want false")
	}
}

func TestStateStoreSaveCleansExpiredAndEnforcesMaxCapacity(t *testing.T) {
	store := NewStateStore(50 * time.Millisecond)
	store.maxStates = 3

	// Save expired entries
	oldTime := time.Now().Add(-time.Second)
	store.Save(State{State: "expired-1", CreatedAt: oldTime})
	store.Save(State{State: "expired-2", CreatedAt: oldTime})

	// Saving a fresh state lazily removes all expired entries
	t0 := time.Now()
	store.Save(State{State: "s1", CreatedAt: t0})
	store.mu.Lock()
	if got := len(store.states); got != 1 {
		store.mu.Unlock()
		t.Fatalf("len(states) after lazy cleanup = %d, want 1", got)
	}
	store.mu.Unlock()

	// Fill up to maxStates=3 and then add a 4th -> earliest (s1) must be evicted
	store.Save(State{State: "s2", CreatedAt: t0.Add(time.Millisecond)})
	store.Save(State{State: "s3", CreatedAt: t0.Add(2 * time.Millisecond)})
	store.Save(State{State: "s4", CreatedAt: t0.Add(3 * time.Millisecond)})

	store.mu.Lock()
	gotLen := len(store.states)
	_, hasS1 := store.states["s1"]
	_, hasS4 := store.states["s4"]
	store.mu.Unlock()

	if gotLen != 3 {
		t.Fatalf("len(states) = %d, want 3", gotLen)
	}
	if hasS1 {
		t.Fatal("expected earliest state s1 to be evicted when capacity exceeded")
	}
	if !hasS4 {
		t.Fatal("expected newest state s4 to be present")
	}
}

package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestHealthService_NormalRestartHasNoRisk(t *testing.T) {
	dir := t.TempDir()
	first := NewHealthService(dir, "test", "tag", zap.NewNop())
	if err := first.Start(); err != nil {
		t.Fatalf("first start: %v", err)
	}
	if snap := first.Snapshot(); !snap.Available || snap.Status != "healthy" || len(snap.Events) != 0 {
		t.Fatalf("unexpected fresh snapshot: %+v", snap)
	}
	if err := first.MarkCleanShutdown(); err != nil {
		t.Fatalf("clean shutdown: %v", err)
	}

	second := NewHealthService(dir, "test", "tag", zap.NewNop())
	if err := second.Start(); err != nil {
		t.Fatalf("second start: %v", err)
	}
	snap := second.Snapshot()
	if !snap.Available || snap.Status != "healthy" || len(snap.Events) != 0 {
		t.Fatalf("clean restart should not create risk event: %+v", snap)
	}
	if snap.RunningSince == "" {
		t.Fatal("runningSince should be set after start")
	}
}

func TestHealthService_UncleanShutdownPersistsAcrossCleanRestart(t *testing.T) {
	dir := t.TempDir()
	first := NewHealthService(dir, "test", "tag", zap.NewNop())
	if err := first.Start(); err != nil {
		t.Fatalf("first start: %v", err)
	}
	// Simulate a crash/power loss: no MarkCleanShutdown before the next start.
	second := NewHealthService(dir, "test", "tag", zap.NewNop())
	if err := second.Start(); err != nil {
		t.Fatalf("second start: %v", err)
	}
	snap := second.Snapshot()
	if !snap.Available || snap.Status != "risk" || len(snap.Events) != 1 {
		t.Fatalf("expected one risk event after unclean restart: %+v", snap)
	}
	event := snap.Events[0]
	if event.Type != "unclean_shutdown" || event.Severity != "warning" || event.ID == "" {
		t.Fatalf("unexpected risk event: %+v", event)
	}
	if event.Details["pid"] != "" && event.Details["previousStartedAt"] == "" {
		t.Fatalf("expected previous run details: %+v", event.Details)
	}

	if err := second.MarkCleanShutdown(); err != nil {
		t.Fatalf("clean shutdown: %v", err)
	}
	third := NewHealthService(dir, "test", "tag", zap.NewNop())
	if err := third.Start(); err != nil {
		t.Fatalf("third start: %v", err)
	}
	thirdSnap := third.Snapshot()
	if thirdSnap.Status != "risk" || len(thirdSnap.Events) != 1 {
		t.Fatalf("risk event must stay queryable after restart: %+v", thirdSnap)
	}
}

func TestHealthService_RecordRiskEventDeduplicatesRecentType(t *testing.T) {
	dir := t.TempDir()
	svc := NewHealthService(dir, "test", "tag", zap.NewNop())
	if err := svc.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	svc.RecordRiskEvent("database_error", "error", "Database check failed", map[string]string{"error": "boom"})
	svc.RecordRiskEvent("database_error", "error", "Database check failed", map[string]string{"error": "boom-2"})
	snap := svc.Snapshot()
	if snap.Status != "risk" || len(snap.Events) != 1 || snap.Events[0].Type != "database_error" {
		t.Fatalf("expected one deduplicated database_error event: %+v", snap)
	}
}

func TestHealthService_DetectsClockRollback(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(dir, 0o754); err != nil {
		t.Fatal(err)
	}
	state := healthState{
		LastSeenAt: time.Now().Add(2 * time.Hour).Format(time.RFC3339),
	}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, healthStateFileName), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	svc := NewHealthService(dir, "test", "tag", zap.NewNop())
	if err := svc.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	snap := svc.Snapshot()
	found := false
	for _, event := range snap.Events {
		if event.Type == "clock_rollback" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected clock_rollback event: %+v", snap)
	}
}

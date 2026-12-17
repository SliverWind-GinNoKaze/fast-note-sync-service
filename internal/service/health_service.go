package service

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"go.uber.org/zap"
)

const (
	healthStateFileName        = "state.json"
	healthClockRollbackWindow  = 5 * time.Minute
	healthEventDedupeWindow    = 10 * time.Minute
	healthStateFileMode        = 0o644
	healthStateDirectoryMode   = 0o754
	healthStatusHealthy        = "healthy"
	healthStatusRisk           = "risk"
	healthStatusUnknown        = "unknown"
	healthEventUncleanShutdown = "unclean_shutdown"
	healthEventClockRollback   = "clock_rollback"
	healthEventStateCorrupt    = "health_state_corrupt"
	healthEventDatabaseCheck   = "database_error"
	healthSeverityWarning      = "warning"
	healthSeverityError        = "error"
)

// HealthService maintains a low-intrusion dirty-shutdown marker and persisted risk events.
// HealthService 维护低侵入的非正常退出标记与持久化风险事件。
type HealthService interface {
	Start() error
	MarkCleanShutdown() error
	Snapshot() *dto.HealthIntegrityDTO
	RecordRiskEvent(eventType, severity, message string, details map[string]string)
}

type healthRunMarker struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"startedAt"`
	Version   string `json:"version,omitempty"`
	GitTag    string `json:"gitTag,omitempty"`
}

type healthEventRecord struct {
	ID        string            `json:"id"`
	Type      string            `json:"type"`
	Severity  string            `json:"severity"`
	CreatedAt string            `json:"createdAt"`
	Message   string            `json:"message"`
	Details   map[string]string `json:"details,omitempty"`
}

type healthState struct {
	Running             *healthRunMarker    `json:"running,omitempty"`
	Events              []healthEventRecord `json:"events,omitempty"`
	LastSeenAt          string              `json:"lastSeenAt,omitempty"`
	LastCleanShutdownAt string              `json:"lastCleanShutdownAt,omitempty"`
}

type healthService struct {
	mu        sync.RWMutex
	dir       string
	filePath  string
	logger    *zap.Logger
	version   string
	gitTag    string
	state     healthState
	started   bool
	available bool
}

// NewHealthService creates a health service storing state under dir.
// NewHealthService 创建在 dir 下保存状态的健康服务。
func NewHealthService(dir, version, gitTag string, logger *zap.Logger) HealthService {
	if logger == nil {
		logger = zap.NewNop()
	}
	if dir == "" {
		dir = filepath.Join("storage", "database", "health")
	}
	return &healthService{
		dir:      dir,
		filePath: filepath.Join(dir, healthStateFileName),
		logger:   logger,
		version:  version,
		gitTag:   gitTag,
	}
}

func (s *healthService) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, healthStateDirectoryMode); err != nil {
		s.available = false
		return err
	}

	var state healthState
	raw, err := os.ReadFile(s.filePath)
	if err != nil && !os.IsNotExist(err) {
		s.available = false
		return err
	}
	if err == nil && len(raw) > 0 {
		if unmarshalErr := json.Unmarshal(raw, &state); unmarshalErr != nil {
			s.logger.Warn("integrity state file corrupted; starting with a new state", zap.String("path", s.filePath), zap.Error(unmarshalErr))
			state = healthState{}
			now := time.Now()
			state.Events = append(state.Events, healthEventRecord{
				ID:        newHealthEventID(healthEventStateCorrupt, now),
				Type:      healthEventStateCorrupt,
				Severity:  healthSeverityWarning,
				CreatedAt: now.Format(time.RFC3339),
				Message:   "Integrity state file was corrupted and could not be read",
				Details:   map[string]string{"path": s.filePath},
			})
		}
	}

	now := time.Now()
	nowText := now.Format(time.RFC3339)

	if state.Running != nil {
		eventID := fmt.Sprintf("%s-%s-%d", healthEventUncleanShutdown, state.Running.StartedAt, state.Running.PID)
		if !hasHealthEventID(state.Events, eventID) {
			details := map[string]string{
				"pid":               strconv.Itoa(state.Running.PID),
				"previousStartedAt": state.Running.StartedAt,
			}
			if state.Running.Version != "" {
				details["version"] = state.Running.Version
			}
			if state.Running.GitTag != "" {
				details["gitTag"] = state.Running.GitTag
			}
			state.Events = append(state.Events, healthEventRecord{
				ID:        eventID,
				Type:      healthEventUncleanShutdown,
				Severity:  healthSeverityWarning,
				CreatedAt: nowText,
				Message:   "Service exited without a clean shutdown",
				Details:   details,
			})
		}
	}

	if state.LastSeenAt != "" {
		if previous, parseErr := time.Parse(time.RFC3339, state.LastSeenAt); parseErr == nil &&
			now.Add(healthClockRollbackWindow).Before(previous) &&
			!hasRecentHealthEventType(state.Events, healthEventClockRollback, now, healthEventDedupeWindow) {
			state.Events = append(state.Events, healthEventRecord{
				ID:        newHealthEventID(healthEventClockRollback, now),
				Type:      healthEventClockRollback,
				Severity:  healthSeverityWarning,
				CreatedAt: nowText,
				Message:   "System clock moved backwards since the last service run",
				Details: map[string]string{
					"previousTime": previous.Format(time.RFC3339),
					"currentTime":  nowText,
				},
			})
		}
	}

	state.Running = &healthRunMarker{
		PID:       os.Getpid(),
		StartedAt: nowText,
		Version:   s.version,
		GitTag:    s.gitTag,
	}
	state.LastSeenAt = nowText

	if err := s.writeStateLocked(&state); err != nil {
		s.available = false
		return err
	}
	s.state = state
	s.started = true
	s.available = true
	return nil
}

func (s *healthService) MarkCleanShutdown() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.started {
		return nil
	}

	nowText := time.Now().Format(time.RFC3339)
	s.state.Running = nil
	s.state.LastSeenAt = nowText
	s.state.LastCleanShutdownAt = nowText
	if err := s.writeStateLocked(&s.state); err != nil {
		s.logger.Warn("failed to persist clean shutdown marker", zap.Error(err))
		return err
	}
	s.started = false
	return nil
}

func (s *healthService) Snapshot() *dto.HealthIntegrityDTO {
	s.mu.RLock()
	defer s.mu.RUnlock()

	events := make([]dto.HealthIntegrityEventDTO, 0, len(s.state.Events))
	for i := len(s.state.Events) - 1; i >= 0; i-- {
		item := s.state.Events[i]
		events = append(events, dto.HealthIntegrityEventDTO{
			ID:        item.ID,
			Type:      item.Type,
			Severity:  item.Severity,
			CreatedAt: item.CreatedAt,
			Message:   item.Message,
			Details:   item.Details,
		})
	}

	status := healthStatusHealthy
	if !s.available {
		status = healthStatusUnknown
	} else if len(events) > 0 {
		status = healthStatusRisk
	}

	result := &dto.HealthIntegrityDTO{
		Status:              status,
		Available:           s.available,
		LastCleanShutdownAt: s.state.LastCleanShutdownAt,
		Events:              events,
	}
	if s.state.Running != nil {
		result.RunningSince = s.state.Running.StartedAt
	}
	return result
}

func (s *healthService) RecordRiskEvent(eventType, severity, message string, details map[string]string) {
	if eventType == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now()
	if hasRecentHealthEventType(s.state.Events, eventType, now, healthEventDedupeWindow) {
		return
	}
	if severity == "" {
		severity = healthSeverityWarning
	}
	if message == "" {
		message = eventType
	}
	event := healthEventRecord{
		ID:        newHealthEventID(eventType, now),
		Type:      eventType,
		Severity:  severity,
		CreatedAt: now.Format(time.RFC3339),
		Message:   message,
		Details:   details,
	}
	s.state.Events = append(s.state.Events, event)
	s.state.LastSeenAt = event.CreatedAt
	if err := s.writeStateLocked(&s.state); err != nil {
		s.logger.Warn("failed to persist integrity risk event", zap.String("type", eventType), zap.Error(err))
	}
}

func (s *healthService) writeStateLocked(state *healthState) error {
	if err := os.MkdirAll(s.dir, healthStateDirectoryMode); err != nil {
		return err
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(s.dir, "state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, healthStateFileMode); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.filePath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func newHealthEventID(eventType string, now time.Time) string {
	var random [6]byte
	if _, err := rand.Read(random[:]); err == nil {
		return fmt.Sprintf("%s-%d-%s", eventType, now.UnixMilli(), hex.EncodeToString(random[:]))
	}
	return fmt.Sprintf("%s-%d", eventType, now.UnixNano())
}

func hasHealthEventID(events []healthEventRecord, id string) bool {
	for _, event := range events {
		if event.ID == id {
			return true
		}
	}
	return false
}

func hasRecentHealthEventType(events []healthEventRecord, eventType string, now time.Time, window time.Duration) bool {
	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		if event.Type != eventType {
			continue
		}
		createdAt, err := time.Parse(time.RFC3339, event.CreatedAt)
		if err != nil {
			return true
		}
		diff := now.Sub(createdAt)
		if diff >= -window && diff <= window {
			return true
		}
	}
	return false
}

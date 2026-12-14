package logger

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/zap/zapcore"
)

func TestLoggerInitialization(t *testing.T) {
	// Nop logger
	assert.NotNil(t, Nop())

	// Global Logger
	assert.NotNil(t, L())
	assert.NotNil(t, S())

	// SetLevel
	SetLevel(zapcore.DebugLevel)
}

func TestNewLogger(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "test.log")

	cfg := Config{
		Level:      "info",
		File:       logFile,
		Production: false,
	}

	log, err := NewLogger(cfg)
	assert.NoError(t, err)
	assert.NotNil(t, log)

	log.Info("test info")
	log.Sync()

	stat, err := os.Stat(logFile)
	assert.NoError(t, err)
	assert.True(t, stat.Size() > 0)
}

func TestNewLoggerWithCloser(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "closer.log")

	lg, closer, err := NewLoggerWithCloser(Config{
		Level:      "info",
		File:       logFile,
		Production: true,
	})
	assert.NoError(t, err)
	assert.NotNil(t, lg)
	assert.NotNil(t, closer)

	lg.Info("hello closer")
	// Calling closer multiple times must be safe and idempotent
	closer()
	closer()

	stat, err := os.Stat(logFile)
	assert.NoError(t, err)
	assert.True(t, stat.Size() > 0)
}

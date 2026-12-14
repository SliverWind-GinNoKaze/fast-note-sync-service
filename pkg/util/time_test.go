package util

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestParseDuration(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    time.Duration
		wantErr bool
	}{
		{name: "valid days", input: "7d", want: 7 * 24 * time.Hour},
		{name: "zero days", input: "0d", want: 0},
		{name: "max safe days", input: fmt.Sprintf("%dd", maxDurationDays), want: time.Duration(maxDurationDays) * 24 * time.Hour},
		{name: "overflow days by 1", input: fmt.Sprintf("%dd", maxDurationDays+1), wantErr: true},
		{name: "huge overflow days", input: "999999999d", wantErr: true},
		{name: "int64 overflow days", input: "99999999999999999999999d", wantErr: true},
		{name: "negative days", input: "-1d", wantErr: true},
		{name: "invalid days", input: "abcd", wantErr: true},
		{name: "valid hours", input: "2h30m", want: 2*time.Hour + 30*time.Minute},
		{name: "pure seconds", input: "60", want: 60 * time.Second},
		{name: "zero seconds", input: "0", want: 0},
		{name: "negative duration", input: "-5m", wantErr: true},
		{name: "negative pure number", input: "-10", wantErr: true},
		{name: "trimmed whitespace", input: "  3d  ", want: 3 * 24 * time.Hour},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseDuration(tt.input)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNormalizeTimestampMillis(t *testing.T) {
	tests := []struct {
		name  string
		input int64
		want  int64
	}{
		{name: "zero unchanged", input: 0, want: 0},
		{name: "negative unchanged", input: -100, want: -100},
		{name: "10-digit unix seconds", input: 1700000000, want: 1700000000000},
		{name: "small positive seconds", input: 1, want: 1000},
		{name: "just below threshold", input: 99999999999, want: 99999999999000},
		{name: "at threshold unchanged", input: 100000000000, want: 100000000000},
		{name: "13-digit millis unchanged", input: 1700000000123, want: 1700000000123},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NormalizeTimestampMillis(tt.input))
		})
	}
}

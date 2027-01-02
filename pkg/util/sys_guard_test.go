package util

import "testing"

func TestRecommendedMaxWorkers(t *testing.T) {
	// 2 vCPU / 1800 MiB host with legacy default 100 workers -> capped to 16
	smallHost := HardwareProfile{EffectiveCPU: 2, MemoryLimitMB: 1800}
	if got := RecommendedMaxWorkers(100, smallHost); got != 16 {
		t.Fatalf("2 vCPU / 1.8GB got %d want 16", got)
	}
	// Explicit low override is respected
	if got := RecommendedMaxWorkers(12, smallHost); got != 12 {
		t.Fatalf("explicit low override got %d want 12", got)
	}
	// 8 vCPU / 16GB host -> capped to 64
	largeHost := HardwareProfile{EffectiveCPU: 8, MemoryLimitMB: 16384}
	if got := RecommendedMaxWorkers(100, largeHost); got != 64 {
		t.Fatalf("8 vCPU / 16GB got %d want 64", got)
	}
}

func TestComputeLoadSnapshot(t *testing.T) {
	hw := HardwareProfile{EffectiveCPU: 2, MemoryLimitMB: 1800}

	normal := ComputeLoadSnapshot(hw, 0.4, 50, 2, 16, 0, 1000)
	if normal.Throttled || normal.PressureLevel != PressureNormal || normal.RecommendedMaxConcurrency != 6 {
		t.Fatalf("unexpected normal snapshot: %+v", normal)
	}

	elevated := ComputeLoadSnapshot(hw, 1.6, 55, 4, 16, 0, 1000)
	if !elevated.Throttled || elevated.PressureLevel != PressureElevated || elevated.ThrottleReason != "cpu" || elevated.RecommendedDelayMs != 150 {
		t.Fatalf("unexpected elevated snapshot: %+v", elevated)
	}

	high := ComputeLoadSnapshot(hw, 2.3, 60, 13, 16, 0, 1000)
	if !high.Throttled || high.PressureLevel != PressureHigh || high.RecommendedMaxConcurrency != 2 || high.RecommendedDelayMs != 500 {
		t.Fatalf("unexpected high snapshot: %+v", high)
	}

	critical := ComputeLoadSnapshot(hw, 3.2, 93, 15, 16, 800, 1000)
	if !critical.Throttled || critical.PressureLevel != PressureCritical || critical.RecommendedMaxConcurrency != 1 || critical.RecommendedDelayMs != 1200 {
		t.Fatalf("unexpected critical snapshot: %+v", critical)
	}
}

package util

import (
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HardwareProfile captures the host/container effective CPU and memory budget.
type HardwareProfile struct {
	EffectiveCPU  float64
	MemoryLimitMB int64
	CPULimited    bool
	MemoryLimited bool
}

// LoadSnapshot represents current server resource pressure and advisory client throttling guidance.
type LoadSnapshot struct {
	CPULimited                bool   `json:"cpuLimited"`
	MemoryLimited             bool   `json:"memoryLimited"`
	PressureLevel             string `json:"pressureLevel,omitempty"`
	Throttled                 bool   `json:"throttled,omitempty"`
	RecommendedMaxConcurrency int    `json:"recommendedMaxConcurrency,omitempty"`
	RecommendedDelayMs        int    `json:"recommendedDelayMs,omitempty"`
	ThrottleReason            string `json:"throttleReason,omitempty"`
}

const (
	PressureNormal   = "normal"
	PressureElevated = "elevated"
	PressureHigh     = "high"
	PressureCritical = "critical"
)

var (
	hwOnce        sync.Once
	cachedHW      HardwareProfile
	loadCacheMu   sync.Mutex
	loadCacheAt   time.Time
	loadCacheSnap LoadSnapshot
)

// DetectHardwareProfile inspects host and Linux cgroup CPU/memory limits once and caches the result.
func DetectHardwareProfile() HardwareProfile {
	hwOnce.Do(func() {
		cachedHW = DetectHardwareProfileWith(runtime.GOOS, runtime.NumCPU(), func(path string) string {
			b, _ := os.ReadFile(path)
			return string(b)
		})
	})
	return cachedHW
}

// DetectHardwareProfileWith is the deterministic, testable implementation of DetectHardwareProfile.
func DetectHardwareProfileWith(goos string, numCPU int, read func(string) string) HardwareProfile {
	if numCPU < 1 {
		numCPU = 1
	}
	prof := HardwareProfile{
		EffectiveCPU: float64(numCPU),
		CPULimited:   numCPU == 1,
	}
	if goos != "linux" {
		return prof
	}
	parseInt := func(s string) int64 {
		v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return 0
		}
		return v
	}

	const root = "/sys/fs/cgroup/"
	cpuFields := strings.Fields(read(root + "cpu.max"))
	if len(cpuFields) != 2 {
		cpuFields = []string{read(root + "cpu/cpu.cfs_quota_us"), read(root + "cpu/cpu.cfs_period_us")}
	}
	if len(cpuFields) == 2 {
		if q, p := parseInt(cpuFields[0]), parseInt(cpuFields[1]); q > 0 && p > 0 {
			quotaCPU := float64(q) / float64(p)
			if quotaCPU < prof.EffectiveCPU {
				prof.EffectiveCPU = quotaCPU
			}
			if q <= p/2 {
				prof.CPULimited = true
			}
		}
	}

	var limitBytes int64
	mem := strings.TrimSpace(read(root + "memory.max"))
	if mem == "" {
		mem = strings.TrimSpace(read(root + "memory/memory.limit_in_bytes"))
	}
	if n := parseInt(mem); n > 0 && n < (1<<60) {
		limitBytes = n
		if n <= 512<<20 {
			prof.MemoryLimited = true
		}
	}
	if memTotalKB, _ := parseProcMeminfo(read("/proc/meminfo")); memTotalKB > 0 {
		hostBytes := memTotalKB << 10
		if limitBytes == 0 || hostBytes < limitBytes {
			limitBytes = hostBytes
		}
		if memTotalKB <= 512<<10 {
			prof.MemoryLimited = true
		}
	}
	if limitBytes > 0 {
		prof.MemoryLimitMB = limitBytes >> 20
	}
	return prof
}

func parseProcMeminfo(content string) (totalKB int64, availKB int64) {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || v <= 0 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalKB = v
		case "MemAvailable:":
			availKB = v
		}
	}
	return totalKB, availKB
}

// RecommendedMaxWorkers computes a safe upper bound for WorkerPool size when the legacy default
// (100 workers) would otherwise oversubscribe a small host/container.
func RecommendedMaxWorkers(configuredMax int, hw HardwareProfile) int {
	if configuredMax <= 0 {
		configuredMax = 100
	}
	// Preserve explicit low user overrides; only auto-guard large/default pools.
	if configuredMax < 32 {
		return configuredMax
	}
	effCPU := hw.EffectiveCPU
	if effCPU < 0.5 {
		effCPU = 0.5
	}
	capByCPU := int(math.Ceil(effCPU * 8))
	if capByCPU < 8 {
		capByCPU = 8
	}
	if capByCPU > 64 {
		capByCPU = 64
	}
	safeCap := capByCPU
	if hw.MemoryLimitMB > 0 {
		if hw.MemoryLimitMB <= 768 && safeCap > 10 {
			safeCap = 10
		} else if hw.MemoryLimitMB <= 1024 && safeCap > 12 {
			safeCap = 12
		} else if hw.MemoryLimitMB <= 2048 && safeCap > 16 {
			safeCap = 16
		} else if hw.MemoryLimitMB <= 4096 && safeCap > 32 {
			safeCap = 32
		}
	}
	if configuredMax > safeCap {
		return safeCap
	}
	return configuredMax
}

// BaselineClientConcurrency computes the healthy-state recommended max sync concurrency for a client.
func BaselineClientConcurrency(hw HardwareProfile) int {
	effCPU := hw.EffectiveCPU
	if effCPU < 0.5 {
		effCPU = 0.5
	}
	base := int(math.Ceil(effCPU * 4))
	if base < 2 {
		base = 2
	}
	if base > 16 {
		base = 16
	}
	if hw.MemoryLimitMB > 0 {
		if hw.MemoryLimitMB <= 1024 && base > 4 {
			base = 4
		} else if hw.MemoryLimitMB <= 2048 && base > 6 {
			base = 6
		} else if hw.MemoryLimitMB <= 4096 && base > 10 {
			base = 10
		}
	}
	return base
}

// EvaluateLoadSnapshot samples live host/container load and worker pool saturation (cached for 2s).
func EvaluateLoadSnapshot(activeWorkers int64, maxWorkers int, queuedTasks int, queueSize int) LoadSnapshot {
	hw := DetectHardwareProfile()
	loadCacheMu.Lock()
	defer loadCacheMu.Unlock()

	now := time.Now()
	// Always recompute immediately if worker pool usage is already elevated; otherwise cache 2s.
	poolRatio := 0.0
	if maxWorkers > 0 {
		poolRatio = float64(activeWorkers) / float64(maxWorkers)
	}
	queueRatio := 0.0
	if queueSize > 0 {
		queueRatio = float64(queuedTasks) / float64(queueSize)
	}
	if !loadCacheAt.IsZero() && now.Sub(loadCacheAt) < 2*time.Second && poolRatio < 0.60 && queueRatio < 0.40 {
		return loadCacheSnap
	}

	load1, memPct := sampleLinuxRuntimeLoad(hw)
	snap := ComputeLoadSnapshot(hw, load1, memPct, activeWorkers, maxWorkers, queuedTasks, queueSize)
	loadCacheAt = now
	loadCacheSnap = snap
	return snap
}

func sampleLinuxRuntimeLoad(hw HardwareProfile) (load1 float64, memUsedPct float64) {
	if runtime.GOOS != "linux" {
		return 0, 0
	}
	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		fields := strings.Fields(string(raw))
		if len(fields) > 0 {
			if v, err := strconv.ParseFloat(fields[0], 64); err == nil && v >= 0 {
				load1 = v
			}
		}
	}
	// Prefer cgroup current memory usage when inside a memory-limited container.
	const root = "/sys/fs/cgroup/"
	var curBytes int64
	for _, p := range []string{root + "memory.current", root + "memory/memory.usage_in_bytes"} {
		if b, err := os.ReadFile(p); err == nil {
			if v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64); err == nil && v > 0 {
				curBytes = v
				break
			}
		}
	}
	if curBytes > 0 && hw.MemoryLimitMB > 0 {
		limitBytes := hw.MemoryLimitMB << 20
		pct := float64(curBytes) * 100 / float64(limitBytes)
		if pct > 0 && pct <= 100 {
			memUsedPct = pct
		}
	}
	if memUsedPct == 0 {
		if b, err := os.ReadFile("/proc/meminfo"); err == nil {
			totalKB, availKB := parseProcMeminfo(string(b))
			if totalKB > 0 && availKB >= 0 && availKB <= totalKB {
				memUsedPct = float64(totalKB-availKB) * 100 / float64(totalKB)
			}
		}
	}
	return load1, memUsedPct
}

// ComputeLoadSnapshot derives pressure level and adaptive client throttling advice from telemetry.
func ComputeLoadSnapshot(
	hw HardwareProfile,
	load1 float64,
	memUsedPct float64,
	activeWorkers int64,
	maxWorkers int,
	queuedTasks int,
	queueSize int,
) LoadSnapshot {
	effCPU := hw.EffectiveCPU
	if effCPU < 0.5 {
		effCPU = 0.5
	}
	loadPerCPU := load1 / effCPU
	poolRatio := 0.0
	if maxWorkers > 0 {
		poolRatio = float64(activeWorkers) / float64(maxWorkers)
	}
	queueRatio := 0.0
	if queueSize > 0 {
		queueRatio = float64(queuedTasks) / float64(queueSize)
	}

	baseConc := BaselineClientConcurrency(hw)
	level := PressureNormal
	reason := ""
	setLevel := func(next string, r string) {
		rank := func(s string) int {
			switch s {
			case PressureCritical:
				return 3
			case PressureHigh:
				return 2
			case PressureElevated:
				return 1
			default:
				return 0
			}
		}
		if rank(next) > rank(level) {
			level = next
			reason = r
		}
	}

	if loadPerCPU >= 1.50 {
		setLevel(PressureCritical, "cpu")
	} else if loadPerCPU >= 1.10 {
		setLevel(PressureHigh, "cpu")
	} else if loadPerCPU >= 0.75 {
		setLevel(PressureElevated, "cpu")
	}

	if memUsedPct >= 92 {
		setLevel(PressureCritical, "memory")
	} else if memUsedPct >= 85 {
		setLevel(PressureHigh, "memory")
	} else if memUsedPct >= 75 {
		setLevel(PressureElevated, "memory")
	}

	if poolRatio >= 0.90 || queueRatio >= 0.75 {
		setLevel(PressureCritical, "queue")
	} else if poolRatio >= 0.80 || queueRatio >= 0.50 {
		setLevel(PressureHigh, "queue")
	} else if poolRatio >= 0.60 || queueRatio >= 0.25 {
		setLevel(PressureElevated, "queue")
	}

	recConc := baseConc
	delayMs := 0
	switch level {
	case PressureElevated:
		recConc = baseConc / 2
		if recConc < 2 {
			recConc = 2
		}
		delayMs = 150
	case PressureHigh:
		recConc = 2
		delayMs = 500
	case PressureCritical:
		recConc = 1
		delayMs = 1200
	}

	return LoadSnapshot{
		CPULimited:                hw.CPULimited,
		MemoryLimited:             hw.MemoryLimited,
		PressureLevel:             level,
		Throttled:                 level != PressureNormal,
		RecommendedMaxConcurrency: recConc,
		RecommendedDelayMs:        delayMs,
		ThrottleReason:            reason,
	}
}

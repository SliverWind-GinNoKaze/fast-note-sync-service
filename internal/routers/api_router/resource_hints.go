package api_router

import (
	"os"
	"runtime"
	"strconv"
	"strings"

	"github.com/haierkeys/fast-note-sync-service/pkg/util"
)

// Report advisory flags and adaptive sync pacing hints only. Never expose machine inventory through public health.
type resourceHints struct {
	CPULimited                bool   `json:"cpuLimited"`
	MemoryLimited             bool   `json:"memoryLimited"`
	PressureLevel             string `json:"pressureLevel,omitempty"`
	Throttled                 bool   `json:"throttled,omitempty"`
	RecommendedMaxConcurrency int    `json:"recommendedMaxConcurrency,omitempty"`
	RecommendedDelayMs        int    `json:"recommendedDelayMs,omitempty"`
	ThrottleReason            string `json:"throttleReason,omitempty"`
}

func currentResourceHints() resourceHints {
	return detectLimits(runtime.NumCPU(), func(path string) string { b, _ := os.ReadFile(path); return string(b) })
}

func resourceHintsFromSnapshot(snap util.LoadSnapshot) resourceHints {
	return resourceHints{
		CPULimited:                snap.CPULimited,
		MemoryLimited:             snap.MemoryLimited,
		PressureLevel:             snap.PressureLevel,
		Throttled:                 snap.Throttled,
		RecommendedMaxConcurrency: snap.RecommendedMaxConcurrency,
		RecommendedDelayMs:        snap.RecommendedDelayMs,
		ThrottleReason:            snap.ThrottleReason,
	}
}

func detectLimits(cores int, read func(string) string) resourceHints {
	hints := resourceHints{CPULimited: cores == 1}
	if runtime.GOOS != "linux" {
		return hints
	}
	number := func(s string) int64 {
		v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		if err != nil {
			return 0
		}
		return v
	}
	const root = "/sys/fs/cgroup/"
	cpu := strings.Fields(read(root + "cpu.max"))
	if len(cpu) != 2 {
		cpu = []string{read(root + "cpu/cpu.cfs_quota_us"), read(root + "cpu/cpu.cfs_period_us")}
	}
	if q, p := number(cpu[0]), number(cpu[1]); q > 0 && q <= p/2 {
		hints.CPULimited = true
	}
	mem := read(root + "memory.max")
	if mem == "" {
		mem = read(root + "memory/memory.limit_in_bytes")
	}
	if n := number(mem); n > 0 && n <= 512<<20 {
		hints.MemoryLimited = true
	}
	if fields := strings.Fields(read("/proc/meminfo")); len(fields) >= 3 && fields[0] == "MemTotal:" && fields[2] == "kB" {
		if n := number(fields[1]); n > 0 && n <= 512<<10 {
			hints.MemoryLimited = true
		}
	}
	return hints
}

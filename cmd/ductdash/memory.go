package main

import (
	"log/slog"
	"os"
	"runtime/debug"
)

const (
	// memoryLimit is the soft Go memory limit used when GOMEMLIMIT is not set.
	memoryLimit = 40 << 20
	// gcPercent makes collections more frequent than usual when GOGC is not set. Live data is about 6 MB,
	// so the extra collections barely show on the CPU, while the heap grows noticeably less.
	gcPercent = 50
)

// tuneMemory fits the process into the memory budget from spec.md. GOMEMLIMIT and GOGC take precedence.
func tuneMemory(log *slog.Logger) {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(memoryLimit)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(gcPercent)
	}
	if err := disableHugePages(); err != nil {
		log.Warn("huge pages not disabled, the process will use more memory", "err", err)
	}
}

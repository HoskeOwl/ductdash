package main

import (
	"log/slog"
	"os"
	"runtime/debug"
)

const (
	// memoryLimit — мягкий лимит памяти Go, если GOMEMLIMIT не задан.
	memoryLimit = 40 << 20
	// gcPercent — сборка чаще обычной, если GOGC не задан. Живых данных около 6 МБ,
	// поэтому лишние сборки почти не видны на процессоре, а куча растёт заметно меньше.
	gcPercent = 50
)

// tuneMemory настраивает процесс под бюджет памяти из spec.md. Переменные GOMEMLIMIT и GOGC важнее.
func tuneMemory(log *slog.Logger) {
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(memoryLimit)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(gcPercent)
	}
	if err := disableHugePages(); err != nil {
		log.Warn("большие страницы памяти не отключены, процесс займёт больше памяти", "err", err)
	}
}

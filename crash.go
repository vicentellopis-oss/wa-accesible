package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"
)

var lastCrash string // summary of the previous run's crash.log, if it died

// setupCrash keeps the previous crash log for F8 and makes fatal errors write their stack to crash.log.
func setupCrash() {
	p := filepath.Join(dataDir(), "crash.log")
	if b, err := os.ReadFile(p); err == nil && len(strings.TrimSpace(string(b))) > 0 {
		s := strings.TrimSpace(string(b))
		lines := strings.Split(s, "\n")
		var keep []string
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if l != "" {
				keep = append(keep, l)
			}
			if len(keep) >= 6 {
				break
			}
		}
		lastCrash = strings.Join(keep, " | ")
		if len(lastCrash) > 400 {
			lastCrash = lastCrash[:400]
		}
		os.Rename(p, filepath.Join(dataDir(), "crash-anterior.log"))
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		debug.SetCrashOutput(f, debug.CrashOptions{})
	}
}

// logCall appends one line to llamada.log and flushes it, so it survives a crash.
func logCall(format string, a ...any) {
	f, err := os.OpenFile(filepath.Join(dataDir(), "llamada.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	fmt.Fprintf(f, "%s %s\n", time.Now().Format("2006-01-02 15:04:05.000"), fmt.Sprintf(format, a...))
	f.Sync()
	f.Close()
}

// recovered logs a panic with its stack to crash.log and returns a short text for NVDA, or "" if none.
func recovered(where string) string {
	r := recover()
	if r == nil {
		return ""
	}
	st := debug.Stack()
	if f, err := os.OpenFile(filepath.Join(dataDir(), "crash.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		fmt.Fprintf(f, "%s panic en %s: %v\n%s\n", time.Now().Format("2006-01-02 15:04:05"), where, r, st)
		f.Sync()
		f.Close()
	}
	logCall("PANIC en %s: %v", where, r)
	return fmt.Sprintf("Error interno en %s: %v. Mira crash.log", where, r)
}

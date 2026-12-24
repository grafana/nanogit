package clients

import (
	"bytes"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// ProcStats is the cost of one or more subprocesses run in sequence.
type ProcStats struct {
	Wall time.Duration
	// PeakRSS is in bytes. For a process tree it is the largest single
	// process, not the sum, so it understates commands that fork helpers.
	PeakRSS int64
}

// Add accumulates a later command into the stats.
func (s *ProcStats) Add(other ProcStats) {
	s.Wall += other.Wall
	s.PeakRSS = max(s.PeakRSS, other.PeakRSS)
}

// RunMeasured runs cmd to completion and returns its stdout and cost.
func RunMeasured(cmd *exec.Cmd) ([]byte, ProcStats, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	stats := ProcStats{Wall: time.Since(start)}

	if cmd.ProcessState != nil {
		if usage, ok := cmd.ProcessState.SysUsage().(*syscall.Rusage); ok {
			stats.PeakRSS = int64(usage.Maxrss)
			// Linux reports kilobytes, macOS bytes.
			if runtime.GOOS == "linux" {
				stats.PeakRSS *= 1024
			}
		}
	}

	if err != nil {
		// Arguments are left out: they can carry a URL with credentials.
		return stdout.Bytes(), stats, fmt.Errorf("%s: %w: %s", filepath.Base(cmd.Path), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), stats, nil
}

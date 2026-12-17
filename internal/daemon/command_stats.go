package daemon

import (
	"net/http"
	"sync"
	"time"
)

// commandStatsCap is how many finished turns GET /v1/command/stats remembers.
const commandStatsCap = 200

// commandTurnStat is one finished turn as the stats route shows it: numbers and an outcome code, never text.
type commandTurnStat struct {
	// At is when the turn started, Unix milliseconds.
	At int64 `json:"at"`
	// Outcome is the code the log carries: done, held_<reason>, superseded, timeout, client_gone, truncated, model_error.
	Outcome string `json:"outcome"`
	Lines   int    `json:"lines"`
	// FirstLineMS is the time to the first line sent; -1 when the turn sent none.
	FirstLineMS int64 `json:"first_line_ms"`
	TotalMS     int64 `json:"total_ms"`
	// Retries counts busy-model (429/503) retries and fallback-model switches before the reply started.
	Retries int `json:"retries"`
}

// commandStats is a fixed ring of the last commandStatsCap turns; its zero value is ready.
type commandStats struct {
	mu   sync.Mutex
	ring [commandStatsCap]commandTurnStat
	n    int // turns ever recorded
}

func (s *commandStats) add(t commandTurnStat) {
	s.mu.Lock()
	s.ring[s.n%commandStatsCap] = t
	s.n++
	s.mu.Unlock()
}

// snapshot returns the remembered turns, oldest first.
func (s *commandStats) snapshot() []commandTurnStat {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := min(s.n, commandStatsCap)
	out := make([]commandTurnStat, 0, kept)
	for i := s.n - kept; i < s.n; i++ {
		out = append(out, s.ring[i%commandStatsCap])
	}
	return out
}

// handleCommandStats answers GET /v1/command/stats. It is open whether or not command mode is on (it holds no
// screen text, and it is empty until a turn has run).
func (d *Daemon) handleCommandStats(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"capacity": commandStatsCap,
		"turns":    d.cmd.stats.snapshot(),
	})
}

// commandRun is what runCommandTurn measured besides its error.
type commandRun struct {
	lines     int
	retries   int
	firstLine time.Duration // since the turn's start; 0 until a line went out
}

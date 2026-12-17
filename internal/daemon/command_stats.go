package daemon

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anatolykoptev/ox-say/internal/meeting"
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
	// Skipped counts the fallback-list models passed over before the reply started, by reason (429, 503, connect,
	// truncated, error). Ids are in the log line only.
	Skipped map[string]int `json:"skipped,omitempty"`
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
	attempts  int           // model calls made, fallback switches and busy retries included
	model     string        // id of the model that made the last call: the one that produced the lines on success
	skipped   []commandSkip // models passed over before the reply started
}

// commandSkip is one fallback-list model passed over, and why: an HTTP status, "connect", "truncated" or "error".
type commandSkip struct{ model, reason string }

// commandSkipCap bounds the skipped list in the log line (a long busy wait restarts the list several times).
const commandSkipCap = 8

// commandSkipReason names why err made the turn leave its model: ids and codes only, never message text.
func commandSkipReason(err error) string {
	if se, busy := commandBusy(err); busy {
		return strconv.Itoa(se.Code)
	}
	switch {
	case commandUnreachable(err):
		return "connect"
	case errors.Is(err, meeting.ErrTruncated):
		return "truncated"
	}
	return "error"
}

func (r *commandRun) skip(reason string) {
	r.skipped = append(r.skipped, commandSkip{model: r.model, reason: reason})
}

// skippedLog renders the skipped models as id:reason,... for the log, at most commandSkipCap entries.
func (r commandRun) skippedLog() string {
	parts := make([]string, 0, len(r.skipped))
	for _, s := range r.skipped[:min(len(r.skipped), commandSkipCap)] {
		parts = append(parts, s.model+":"+s.reason)
	}
	return strings.Join(parts, ",")
}

func (r commandRun) skippedCounts() map[string]int {
	var out map[string]int
	for _, s := range r.skipped {
		if out == nil {
			out = map[string]int{}
		}
		out[s.reason]++
	}
	return out
}

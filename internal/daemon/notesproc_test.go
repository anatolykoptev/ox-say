package daemon

import (
	"os"
	"testing"
	"time"
)

// ps prints a process's CPU time as [[DD-]HH:]MM:SS[.cc]; the progress fallback compares two reads of it.
func TestParsePSTime(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]time.Duration{
		"0:00.00":    0,
		"0:01.23":    1230 * time.Millisecond,
		" 12:34.56 ": 12*time.Minute + 34*time.Second + 560*time.Millisecond,
		"1:02:03.5":  time.Hour + 2*time.Minute + 3*time.Second + 500*time.Millisecond,
		"2-03:04:05": 48*time.Hour + 3*time.Hour + 4*time.Minute + 5*time.Second,
	} {
		got, err := parsePSTime(in)
		if err != nil || got != want {
			t.Errorf("parsePSTime(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "12", "a:b", "1:2:3:4", "-1:00"} {
		if got, err := parsePSTime(bad); err == nil {
			t.Errorf("parsePSTime(%q) = %v, want an error", bad, got)
		}
	}
}

// The real read works on a live process: this one has spent some CPU by now.
func TestNotesProcessCPUTimeReadsALiveProcess(t *testing.T) {
	t.Parallel()
	got, err := notesProcessCPUTime(os.Getpid())
	if err != nil || got <= 0 {
		t.Fatalf("notesProcessCPUTime(self) = %v, %v; want a positive time", got, err)
	}
}

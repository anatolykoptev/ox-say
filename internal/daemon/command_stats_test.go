package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type statsBody struct {
	Capacity int               `json:"capacity"`
	Turns    []json.RawMessage `json:"turns"`
}

// getStats polls GET /v1/command/stats until it holds want turns: a turn is recorded just after its closing event.
func (r *cmdRig) getStats(t *testing.T, want int) (statsBody, string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(r.srv.URL + "/v1/command/stats")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var b statsBody
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatalf("stats body %q: %v", raw, err)
		}
		if len(b.Turns) >= want {
			return b, string(raw)
		}
		if time.Now().After(deadline) {
			t.Fatalf("stats hold %d turns after 5s, want %d: %s", len(b.Turns), want, raw)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func decodeStat(t *testing.T, raw json.RawMessage) commandTurnStat {
	t.Helper()
	var s commandTurnStat
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCommandStats_RecordsDoneTurnWithRetries(t *testing.T) {
	rig := newCmdRig(t, true, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n < 2 {
			http.Error(w, `{"error":{"message":"busy","type":"busy"}}`, http.StatusTooManyRequests)
			return
		}
		cmdDeltas(w, "open Notes\n", "press \"4\"\n")
	})
	fastBusy(rig.d)
	readEvents(t, rig.post(t, context.Background(), cmdBody))
	b, raw := rig.getStats(t, 1)
	if b.Capacity != commandStatsCap || len(b.Turns) != 1 {
		t.Fatalf("stats = %s", raw)
	}
	s := decodeStat(t, b.Turns[0])
	if s.Outcome != "done" || s.Lines != 2 || s.Retries != 2 {
		t.Fatalf("turn = %+v, want done, 2 lines, 2 retries", s)
	}
	if s.FirstLineMS < 0 || s.TotalMS < s.FirstLineMS {
		t.Fatalf("turn = %+v: want 0 <= first_line_ms <= total_ms", s)
	}
	// Numbers and codes only: neither the request, the observation nor a command line may appear.
	for _, secret := range []string{"open Notes", "New", "press"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("stats leak %q: %s", secret, raw)
		}
	}
}

func TestCommandStats_HeldTurnHasNoFirstLine(t *testing.T) {
	rig := newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":{"message":"busy","type":"busy"}}`, http.StatusTooManyRequests)
	})
	fastBusy(rig.d)
	readEvents(t, rig.post(t, context.Background(), cmdBody))
	b, _ := rig.getStats(t, 1)
	s := decodeStat(t, b.Turns[0])
	if s.Outcome != "held_model_busy" || s.Lines != 0 || s.FirstLineMS != -1 || s.Retries != 4 {
		t.Fatalf("turn = %+v, want held_model_busy, 0 lines, first_line_ms -1, 4 retries", s)
	}
}

func TestCommandStats_RingKeepsTheLast200OldestFirst(t *testing.T) {
	var s commandStats
	if got := s.snapshot(); len(got) != 0 {
		t.Fatalf("empty ring = %v", got)
	}
	for i := range 250 {
		s.add(commandTurnStat{Lines: i})
	}
	got := s.snapshot()
	if len(got) != commandStatsCap || got[0].Lines != 50 || got[len(got)-1].Lines != 249 {
		t.Fatalf("ring holds %d turns, first %d, last %d; want 200, 50, 249", len(got), got[0].Lines, got[len(got)-1].Lines)
	}
}

func TestCommandStats_IsBehindTheGuard(t *testing.T) {
	_, mux := meetingFixture(t, nil)
	h := Guard(mux)
	for _, tc := range []struct {
		host, site string
		want       int
	}{
		{"127.0.0.1:9", "", http.StatusOK},
		{"rebind.example", "", http.StatusForbidden},
		{"127.0.0.1:9", "cross-site", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/v1/command/stats", nil)
		if tc.site != "" {
			req.Header.Set("Sec-Fetch-Site", tc.site)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("Host %s site %q: status %d, want %d", tc.host, tc.site, rec.Code, tc.want)
		}
	}
}

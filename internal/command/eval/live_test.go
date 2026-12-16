//go:build commandeval

package eval

import (
	"context"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// TestLive runs every case against a real model and prints the table. It is not part of CI: build tag commandeval.
//
//	OXSAY_EVAL_URL     http://127.0.0.1:<port>/v1/command/turn (a running daemon with command mode on) or
//	                   http://<host>:<port>/v1/chat/completions (the model server itself)
//	OXSAY_EVAL_KEY     bearer token for the model server, if it wants one
//	OXSAY_EVAL_MODEL   model id, if the server wants one
//	OXSAY_EVAL_RUNS    how many times to run each case (default 1)
//	OXSAY_EVAL_FILTER  regexp on case ids (default all)
func TestLive(t *testing.T) {
	url := os.Getenv("OXSAY_EVAL_URL")
	if url == "" {
		t.Fatal("OXSAY_EVAL_URL is not set")
	}
	runs := 1
	if v := os.Getenv("OXSAY_EVAL_RUNS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			t.Fatalf("OXSAY_EVAL_RUNS=%q: want a positive number", v)
		}
		runs = n
	}
	filter := regexp.MustCompile(os.Getenv("OXSAY_EVAL_FILTER"))
	cases, observations := loadTestdata(t)
	c := &Client{URL: url, Model: os.Getenv("OXSAY_EVAL_MODEL"), Key: os.Getenv("OXSAY_EVAL_KEY"), HTTP: &http.Client{}}

	var rows []Row
	for _, tc := range cases {
		if !filter.MatchString(tc.ID) {
			continue
		}
		m, err := tc.Compile(observations)
		if err != nil {
			t.Fatal(err)
		}
		turn, _ := tc.Turn(observations)
		for range runs {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			res, err := c.Run(ctx, turn)
			cancel()
			row := Row{ID: tc.ID, Res: res, Err: err}
			if err == nil {
				row.Fails = m.Check(res.Text)
			}
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		t.Fatal("no case matches OXSAY_EVAL_FILTER")
	}
	Print(os.Stdout, rows)
	for _, r := range rows {
		if !r.Pass() {
			t.Errorf("%s failed", r.ID)
		}
	}
}

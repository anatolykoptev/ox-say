package testutil

// Fake oMLX server (the MLX notes engine's child; selected on OXSAY_FAKE_MLX=1 AND a --headless flag in argv, the
// shape of `python -I -m omlx.cli serve --headless ...`): parses --host, --port, --model-dir and --base-path, takes its
// bearer key from the OMLX_API_KEY environment variable (never from argv), and serves on 127.0.0.1:
//
//	GET  /health                    -> 503 while OXSAY_FAKE_START_DELAY_MS has not passed, then 200
//	GET  /v1/models                 -> 401 without the bearer key, else 200
//	POST /v1/models/{id}/load       -> 401 without the key; 404 unless <model-dir>/<id> exists; else 200
//	POST /v1/chat/completions       -> 401 without the key, else a canned reply
//
// It stamps, under OXSAY_FAKE_DIR: "mlx-spawn-<pid>" (argv, one argument per line), "mlx-env-<pid>" (which of
// OMLX_API_KEY, HF_HUB_OFFLINE and OMLX_HEADLESS were set; never the key's value) and "mlx-base-<pid>" ("clean" or
// "stale": whether --base-path held anything when the child started). It then writes a file under the base path, the
// way the real server's SSD cache keeps prompt text there.
//
//	OXSAY_FAKE_MLX=1              run the fake oMLX
//	OXSAY_FAKE_MLX_OPEN=1         ignore the key: every route answers without auth (a server that runs open)
//	OXSAY_FAKE_MLX_JSON           the message content a completion returns (default "the canned notes")
//	OXSAY_FAKE_MLX_IGNORE_THINKING=1  a server that ignores chat_template_kwargs.enable_thinking:false: its answer
//	                              carries a reasoning_content block
//	OXSAY_FAKE_MLX_EFFORT_ONLY=1  Inkling's template: only a top-level reasoning_effort:"none" turns reasoning off;
//	                              chat_template_kwargs.enable_thinking:false alone is ignored
//	OXSAY_FAKE_MLX_HANG_MS        sleep this long before answering a completion
//	OXSAY_FAKE_MLX_HANG_AFTER=n    the first n completions of a child answer at once (the readiness probe), the
//	                              hang starts with the next one
//	OXSAY_FAKE_MLX_HANG_COUNT=n   with HANG_AFTER: only the next n completions hang, the ones after answer at once (a
//	                              request that ends shortly after its caller gave up, then a healthy idle child)
//	OXSAY_FAKE_MLX_BURN=1         spend the hang on the CPU (a slow decode) instead of sleeping (a wedge)
//	OXSAY_FAKE_MLX_REQLOG         append-only file: "load <id>" per load request and "chat body=<raw request body>"
//	                              per completion
import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const fakeMLXPayload = "transcript text the real server's cache would keep"

func fakeMLXLog(line string) {
	p := os.Getenv("OXSAY_FAKE_MLX_REQLOG")
	if p == "" {
		return
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintln(f, line)
	_ = f.Close()
}

func runFakeMLX(args []string) int {
	var port int
	var modelDir, basePath string
	for i, a := range args {
		if i+1 >= len(args) {
			break
		}
		switch a {
		case "--port":
			port, _ = strconv.Atoi(args[i+1])
		case "--model-dir":
			modelDir = args[i+1]
		case "--base-path":
			basePath = args[i+1]
		}
	}
	key := os.Getenv("OMLX_API_KEY")
	if dir := os.Getenv("OXSAY_FAKE_DIR"); dir != "" {
		pid := strconv.Itoa(os.Getpid())
		_ = os.WriteFile(filepath.Join(dir, "mlx-spawn-"+pid), []byte(strings.Join(os.Args, "\n")), 0o644)
		state := func(name string) string {
			if _, ok := os.LookupEnv(name); ok {
				return name + "=set"
			}
			return name + "=unset"
		}
		env := strings.Join([]string{state("OMLX_API_KEY"), state("HF_HUB_OFFLINE"), state("OMLX_HEADLESS")}, "\n")
		_ = os.WriteFile(filepath.Join(dir, "mlx-env-"+pid), []byte(env), 0o644)
		base := "clean"
		if entries, err := os.ReadDir(basePath); err == nil && len(entries) > 0 {
			base = "stale"
		}
		_ = os.WriteFile(filepath.Join(dir, "mlx-base-"+pid), []byte(base), 0o644)
	}
	if basePath != "" {
		if err := os.MkdirAll(filepath.Join(basePath, "cache"), 0o755); err == nil {
			_ = os.WriteFile(filepath.Join(basePath, "cache", "kv.bin"), []byte(fakeMLXPayload), 0o600)
		}
	}
	delay := envMS("OXSAY_FAKE_START_DELAY_MS")
	started := time.Now()
	open := os.Getenv("OXSAY_FAKE_MLX_OPEN") == "1" || key == ""
	authed := func(r *http.Request) bool {
		return open || r.Header.Get("Authorization") == "Bearer "+key
	}
	reply := os.Getenv("OXSAY_FAKE_MLX_JSON")
	if reply == "" {
		reply = "the canned notes"
	}
	hang := envMS("OXSAY_FAKE_MLX_HANG_MS")
	hangAfter, _ := strconv.Atoi(os.Getenv("OXSAY_FAKE_MLX_HANG_AFTER"))
	hangCount, _ := strconv.Atoi(os.Getenv("OXSAY_FAKE_MLX_HANG_COUNT"))
	var served atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		if time.Since(started) < delay {
			http.Error(w, "loading", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		if !authed(r) {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	mux.HandleFunc("POST /v1/models/{id}/load", func(w http.ResponseWriter, r *http.Request) {
		if !authed(r) {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		id := r.PathValue("id")
		fakeMLXLog("load " + id)
		if _, err := os.Stat(filepath.Join(modelDir, id)); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"type":"not_found","message":"model not found"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"loaded"}`))
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if !authed(r) {
			http.Error(w, "bad key", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		fakeMLXLog("chat body=" + string(body))
		var parsed struct {
			Kwargs struct {
				EnableThinking *bool `json:"enable_thinking"`
			} `json:"chat_template_kwargs"`
			ReasoningEffort any `json:"reasoning_effort"`
		}
		_ = json.Unmarshal(body, &parsed)
		if n := int(served.Add(1)); hang > 0 && n > hangAfter && (hangCount == 0 || n <= hangAfter+hangCount) {
			if os.Getenv("OXSAY_FAKE_MLX_BURN") == "1" {
				for until := time.Now().Add(hang); time.Now().Before(until); {
				}
			} else {
				time.Sleep(hang)
			}
		}
		message := map[string]string{"role": "assistant", "content": reply}
		// oMLX: a top-level reasoning_effort of none turns thinking off for a template that reads the effort (Inkling's) and
		// also sets enable_thinking:false for one that reads that (Qwen's). The default fake honours either knob; the
		// effort-only fake is Inkling's template, which has no enable_thinking at all.
		effortNone := false
		if e, ok := parsed.ReasoningEffort.(string); ok && e == "none" {
			effortNone = true
		}
		honoured := effortNone
		if os.Getenv("OXSAY_FAKE_MLX_EFFORT_ONLY") != "1" {
			honoured = honoured || (parsed.Kwargs.EnableThinking != nil && !*parsed.Kwargs.EnableThinking)
		}
		if !honoured || os.Getenv("OXSAY_FAKE_MLX_IGNORE_THINKING") == "1" {
			message["reasoning_content"] = "let me think about this first"
		}
		raw, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{"message": message, "finish_reason": "stop"}},
		})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	})
	ln, err := fakeListener(port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake-mlx: listen:", err)
		return 2
	}
	_ = http.Serve(ln, mux)
	return 0
}

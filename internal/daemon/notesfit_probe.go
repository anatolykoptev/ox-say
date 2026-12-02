package daemon

// The GPU budget probe behind the notes fit check, split from the darwin
// file so the composition and the parsers run on the Linux CI too: only the
// raw sysctl read lives behind the build tag, everything else takes its
// inputs as seams.
//
// Both real sources were measured on a stock Mac (no sudo, no cgo):
//
//   - the limit is Metal's recommendedMaxWorkingSetSize, which the pinned
//     llama-server prints in `ox-llm --list-devices` ("MTL0: ... (38338 MiB,
//     38337 MiB free)": the first figure is the total), and MLX reports as
//     max_recommended_working_set_size (the same 38338 MiB on one 48 GB Mac):
//     an MLX install has no ox-llm, so it reads it through the pack's Python.
//     The call costs about 3 s of Metal init, so it runs in the background (at daemon start, and
//     again at a spawn while the total is still unknown, one at a time) and
//     until it answers the limit is unknown; once it has answered it never
//     runs again in this process. An explicit
//     iogpu.wired_limit_mb (> 0: the user's or the gate's own setting, which
//     Metal follows) wins; 0 there means "the system default", not unknown.
//   - what is already allocated, system-wide (the STT engines, the window
//     server, the browser in the call) is the IOAccelerator
//     PerformanceStatistics "Alloc system memory" read through ioreg, fresh
//     before each spawn.
//
// Any failure — a missing binary, a timeout, an output nobody recognises —
// reports unknown: /status says "unchecked" and llama.cpp fits with its
// default margin (the OOM retry still guards).

import (
	"context"
	"log/slog"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// ioregPath is exec'd by absolute path: the daemon runs with a
	// LaunchAgent's minimal PATH.
	ioregPath = "/usr/sbin/ioreg"

	ioregTimeout       = 2 * time.Second
	listDevicesTimeout = 30 * time.Second
)

var (
	// mtlDeviceRe matches the Metal device line of `--list-devices`.
	mtlDeviceRe = regexp.MustCompile(`(?m)^\s*MTL\d+:.*\((\d+) MiB, \d+ MiB free\)`)
	// allocRe matches one accelerator's allocated bytes.
	allocRe = regexp.MustCompile(`"Alloc system memory"=(\d+)`)
)

// parseListDevicesTotal returns the first Metal device's total memory in
// bytes from `ox-llm --list-devices` output; ok is false when no Metal
// device line (or only a zero total) is present.
func parseListDevicesTotal(out string) (uint64, bool) {
	m := mtlDeviceRe.FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	mib, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil || mib == 0 {
		return 0, false
	}
	return mib << 20, true
}

// parseIoregAlloc sums "Alloc system memory" (bytes) over every
// PerformanceStatistics line of `ioreg -r -d 1 -c IOAccelerator` output; ok
// is false when no such figure is present.
func parseIoregAlloc(out string) (uint64, bool) {
	var sum uint64
	found := false
	for line := range strings.SplitSeq(out, "\n") {
		if !strings.Contains(line, `"PerformanceStatistics"`) {
			continue
		}
		m := allocRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		n, err := strconv.ParseUint(m[1], 10, 64)
		if err != nil {
			continue
		}
		sum += n
		found = true
	}
	return sum, found
}

// metalSource is how one engine reads Metal's total: the executable, its arguments and the parser of its output.
// The total is a property of the Mac, so the first source that answers serves every engine for the rest of the
// process; which source runs is the notes engine's (llama.cpp: ox-llm --list-devices; MLX: the pack's own Python,
// which has no ox-llm beside it).
type metalSource struct {
	Bin   string
	Args  []string
	Parse func(out string) (uint64, bool)
}

// mlxMetalScript prints Metal's recommendedMaxWorkingSetSize in bytes through MLX, the same figure ox-llm
// --list-devices prints in MiB. mx.device_info is the current spelling, mx.metal.device_info the older one.
const mlxMetalScript = "import mlx.core as mx\n" +
	"f = getattr(mx, 'device_info', None) or mx.metal.device_info\n" +
	"print(int(f()['max_recommended_working_set_size']))\n"

// parseMetalBytes reads the one integer mlxMetalScript prints; ok is false for anything else or zero.
func parseMetalBytes(out string) (uint64, bool) {
	n, err := strconv.ParseUint(strings.TrimSpace(out), 10, 64)
	if err != nil || n == 0 {
		return 0, false
	}
	return n, true
}

// cmdRunner runs a command and returns its stdout.
type cmdRunner func(ctx context.Context, name string, args ...string) (string, error)

func execRun(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return string(out), err
}

// gpuProbe composes the limit and the used figure from its seams.
type gpuProbe struct {
	sysctlMB func() uint64 // iogpu.wired_limit_mb; 0 = unset or unreadable
	run      cmdRunner

	retrying atomic.Bool    // a --list-devices call is in flight
	wg       sync.WaitGroup // the background calls, for tests to wait on
	metal    atomic.Uint64  // bytes; 0 until known
	warnOnce sync.Once
}

func newGPUProbe(sysctlMB func() uint64, run cmdRunner) *gpuProbe {
	return &gpuProbe{sysctlMB: sysctlMB, run: run}
}

// warm starts a background --list-devices call unless the total is known
// already or a call is in flight: at most one at a time, never blocking its
// caller, and none after a success.
func (p *gpuProbe) warm(src metalSource) {
	if p.metal.Load() != 0 || !p.retrying.CompareAndSwap(false, true) {
		return
	}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		defer p.retrying.Store(false)
		if p.metal.Load() != 0 {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), listDevicesTimeout)
		defer cancel()
		out, err := p.run(ctx, src.Bin, src.Args...)
		total, ok := src.Parse(out)
		if err != nil || !ok {
			slog.Warn("notes fit: Metal memory total unavailable; the GPU budget is unchecked until a later start reads it", "err", err, "parsed", ok, "source", filepath.Base(src.Bin))
			return
		}
		p.metal.Store(total)
	}()
}

// limit is the Metal wired limit in bytes, 0 while unknown. It never starts
// or waits for the Metal call.
func (p *gpuProbe) limit() uint64 {
	if mb := p.sysctlMB(); mb > 0 {
		return mb << 20
	}
	return p.metal.Load()
}

// used is the system-wide allocated GPU memory in bytes, read now.
func (p *gpuProbe) used() (uint64, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), ioregTimeout)
	defer cancel()
	out, err := p.run(ctx, ioregPath, "-r", "-d", "1", "-c", "IOAccelerator")
	n, ok := parseIoregAlloc(out)
	if err != nil || !ok {
		p.warnOnce.Do(func() {
			slog.Warn("notes fit: allocated GPU memory unreadable; the GPU fit check is skipped", "err", err, "parsed", ok)
		})
		return 0, false
	}
	return n, true
}

// wired is the (limit, used) pair notesGPUWired reports; (0, 0) is unknown.
// While the limit is unknown it starts (without waiting for) one background
// retry of the Metal read, so a start that missed it at daemon start gets it
// for the next spawn.
func (p *gpuProbe) wired(src metalSource) (limit, used uint64) {
	limit = p.limit()
	if limit == 0 {
		p.warm(src)
		return 0, 0
	}
	used, ok := p.used()
	if !ok {
		return 0, 0
	}
	return limit, used
}

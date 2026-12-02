// Command ox-say-gate-info prints the two facts scripts/probe-notes-mlx.sh takes from the code instead of keeping a copy:
//
//	go run ./cmd/ox-say-gate-info body <model-id>   the production chunk request body (JSON) for that model id
//	go run ./cmd/ox-say-gate-info default-mlx-id    the catalog id of the automatic MLX row on an Apple Silicon Mac of 64 GB, macOS 15
//
// A developer tool: it is not packaged.
package main

import (
	"fmt"
	"os"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/daemon"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "body" {
		raw, err := meeting.ChunkProbeBody(os.Args[2], daemon.NotesThinkingOff(config.NotesEngineMLX))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(string(raw))
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "default-mlx-id" {
		host := config.NotesHost{HostMem: 64 << 30, Arch: "arm64", MacOSMajor: 15, Transition: true}
		e := config.NotesAutomaticEntry(config.NotesCatalog, host)
		if e == nil || e.Engine != config.NotesEngineMLX {
			fmt.Fprintln(os.Stderr, "the catalog has no automatic MLX row for a 64 GB Apple Silicon Mac")
			os.Exit(1)
		}
		fmt.Println(e.ID)
		return
	}
	fmt.Fprintln(os.Stderr, "usage: ox-say-gate-info body <model-id> | default-mlx-id")
	os.Exit(2)
}

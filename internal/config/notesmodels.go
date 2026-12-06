package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The notes engines a catalog row can run on. mlx is the Apple Silicon
// engine; llamacpp is the llama.cpp build today's releases install.
const (
	NotesEngineMLX      = "mlx"
	NotesEngineLlamaCpp = "llamacpp"
)

// NotesFile is one pinned file of a notes model. llama.cpp rows have one;
// MLX rows name every file of their model directory.
type NotesFile struct {
	Name   string
	Bytes  int64
	SHA256 string
}

// The notes-model catalog: the one place that names the files the daemon can
// download for meeting notes. Kind drives behaviour, not order: standard and
// compact are the automatic choices (in this order); uncensored and optional are
// offered only where they fit and are never picked automatically. custom is not a row —
// it is the user's own file, which ox-say never downloads and never deletes.
type NotesModelEntry struct {
	ID       string // catalog id, as PUT /v1/meetings/notes-model takes it
	Kind     string // standard | compact | uncensored
	Name     string // shown in the app's model list
	Engine   string // mlx | llamacpp
	Files    []NotesFile
	Dir      string // MLX model directory inside <home>/models; empty for a single-file GGUF
	Revision string // pinned Hugging Face revision of a directory model
	URL      string // https://huggingface.co/<repo>/resolve/<rev> a GGUF file is fetched from
	// ResidentBytes is the memory the loaded model itself occupies. It is not
	// TotalBytes: TotalBytes is download/disk size, while resident bytes feed
	// the memory-floor validation. 0 means the row does not know its residency.
	ResidentBytes int64
	MinMemoryGB   int    // the smallest Mac this model is offered on
	MinMacOS      int    // the oldest macOS major version this row runs on; 0 = no row-specific floor
	Arch          string // the one host architecture this row serves; "" = the legacy llama.cpp rule
	// ModelType is the model_type the row's config.json declares. Documentation of the pin only: it does not gate a
	// user's own model folder (NotesMLXModelTypeAllowed).
	ModelType string
}

const (
	NotesKindStandard   = "standard"
	NotesKindCompact    = "compact"
	NotesKindUncensored = "uncensored"
	// NotesKindOptional is a row a user may choose where it fits but the automatic choice never names (a lighter or
	// heavier alternative to the row that serves its tier).
	NotesKindOptional = "optional"
	// NotesCustomID is the resolved id of a model that is not in the catalog:
	// the user's own GGUF (OX_SAY_NOTES_MODEL or a saved {"path"} choice).
	NotesCustomID = "custom"
)

// notesInklingRevision is the one place the Inkling row's commit is written: Revision and the URL both derive from it
// (scripts/pin-notes-mlx-row.sh prints the value; the Files block below was computed at this commit).
const notesInklingRevision = "3eea042751cd296b7266628a8342c1749242e1fe"

// NotesCatalog is ordered for the automatic choice: the standard model first,
// the compact one as its lighter fallback. The uncensored and optional entries
// are offered to a user who asks for them, never picked on their own. The GGUF
// rows serve Intel Macs (and an Apple Silicon Mac that still runs one while the
// engine transition is open). On Apple Silicon the automatic choice is the MLX
// row of the Mac's memory tier, from each row's MinMemoryGB:
//
//	36 GB and up  Inkling-2-Mini oQ4e
//	32-35 GB      Inkling-2-Mini oQ3e
//	24-31 GB      Qwen3.5-9B MLX 4-bit
//	16-23 GB      Qwen3.5-4B MLX 4-bit
//
// Inkling oQ2.5e is selectable at 32 GB and up, never automatic.
var NotesCatalog = []NotesModelEntry{
	{
		// Inkling-2-Mini oQ4e with its MTP head, on the oMLX 0.8.4 pack: the automatic default on Apple Silicon from
		// 36 GB. Measured by the notes evals (oMLX 0.8.4, pack with --no-cache): coverage RU 0.915 and EN 0.969
		// (rubric v2.1, 12 dev meetings x 2 languages), 0 invented numbers on 12 real meetings, 47-48 tok/s, 11.8-13.2
		// GB peak RSS on a 48 GB M-series Mac (krolik notes REPORT.md, addenda 2026-11-29, 2026-11-30 and 2026-12-01).
		// Files, Revision and URL come from scripts/pin-notes-mlx-row.sh (every size and sha256 computed from the bytes
		// it read).
		ID: "inkling-2-mini-oq4e", Kind: NotesKindStandard, Name: "Inkling-2-Mini oQ4e (MLX)",
		Engine: NotesEngineMLX, Dir: "Inkling-2-Mini-oQ4e-mtp",
		Revision:  notesInklingRevision,
		URL:       "https://huggingface.co/mlx-community/Inkling-2-Mini-oQ4e-mtp/resolve/" + notesInklingRevision,
		ModelType: "inkling2_loop",
		Files: []NotesFile{
			{Name: ".gitattributes", Bytes: 1570, SHA256: "34448b82c17d60fec9b65b1f093c115ddbaadc04beb1b0140b6bfed2e012a930"},
			{Name: "README.md", Bytes: 2258, SHA256: "0169fca4308aea7d0a972b65d654e0859276a6ed84c30cb60127395728169163"},
			{Name: "chat_template.jinja", Bytes: 6868, SHA256: "53a9035f3255945704b5857657cfb00c1165090c0641c4f782a0cbf268cc16dc"},
			{Name: "config.json", Bytes: 24033, SHA256: "748bb4b83536f53a6088efa7c227a0ff33a0177214b306d46e6659d0ffa058a4"},
			{Name: "generation_config.json", Bytes: 98, SHA256: "a08737c07a65a8fdf69f7cf086576210e5aad4b241437090b26d7b0c4f7905f7"},
			{Name: "model-00001-of-00004.safetensors", Bytes: 5077690550, SHA256: "373cb3fc7ac7062b26c5e0b7076ababf0a1e30e645559a5459bb02bc04a9c52d"},
			{Name: "model-00002-of-00004.safetensors", Bytes: 5063799732, SHA256: "707f7027e43c4c8fd44acc14a8809acbacea8096c13599461ab2df95367ed9fb"},
			{Name: "model-00003-of-00004.safetensors", Bytes: 5256611079, SHA256: "913fd1e825cc296957c77ae05e0fac846ce8359dd343a36cd4bd069f87c748dc"},
			{Name: "model-00004-of-00004.safetensors", Bytes: 813590578, SHA256: "fefe61b2e58b41aabc44e1113c8d903aac0fb2472322eaba0bba78fc75de1ada"},
			{Name: "model.safetensors.index.json", Bytes: 90429, SHA256: "b4004624596ed521094a7b2c054e12687d91a85082d5cb73e8b4935b96488e7d"},
			{Name: "mtp.safetensors", Bytes: 635801416, SHA256: "7c3b651317f01f73bcf4e1dceba66ef8b7e1a1eac6bc171e882e690a4b10a1d2"},
			{Name: "processor_config.json", Bytes: 461, SHA256: "d7350adce18c8be4b607f261c8f0f7eabbf720bb7aaf648a43d4f8372bbacc2d"},
			{Name: "special_tokens_map.json", Bytes: 529, SHA256: "c16f44b3594563d82743ddb0417a2be1bfe3e2000dfad2da4b8f32554593e1a0"},
			{Name: "tokenizer.json", Bytes: 26178678, SHA256: "7f332727f9a3f093dd452a39cc978e6757627e5dad1b0673aa4e75174f236dd6"},
			{Name: "tokenizer_config.json", Bytes: 13235, SHA256: "bf09342d285139fd37ce10c70878af1d52cb390e9901e10248654293a80ee636"},
		},
		// The weights stay resident in unified memory (about 15.7 GiB with the MTP head): RSS undercounts them, so the
		// floor is derived from this, not from the 13.2 GB RSS peak. 36 GB is resident + 17 GB (KV cache, the call's
		// browser, macOS) rounded up to the Mac sizes that exist; the F2 bound ceil(TotalBytes/GiB*1.2)+12 is 31.
		ResidentBytes: 17_000_000_000,
		MinMemoryGB:   36,
		MinMacOS:      15,
		Arch:          "arm64",
	},
	{
		// Inkling-2-Mini oQ3e with its MTP head: the automatic choice on Apple Silicon with 32-35 GB. T8b eval (oMLX 0.8.4,
		// MTP on, same pipeline as oQ4e): 911 grounded items on 12 meetings against oQ4e's 917-952, 0 real inventions,
		// 2.50 min per 60 min of audio, peak footprint 18.25 GiB on a 48 GB Mac. Floor 32 is the F2 bound (28) and
		// resident + 17 GB (31) rounded up to the Mac sizes that exist; no real 32 GB Mac has run it yet, where oMLX's
		// prefill guard is expected to throttle chunks, not fail calls (ADDENDUM12). Pinned by scripts/pin-notes-mlx-row.sh.
		ID: "inkling-2-mini-oq3e", Kind: NotesKindStandard, Name: "Inkling-2-Mini oQ3e (MLX)",
		Engine: NotesEngineMLX, Dir: "Inkling-2-Mini-oQ3e-mtp",
		Revision:  "5552e32ec7a50fa8e9b0bfe2002aab72f8b78975",
		URL:       "https://huggingface.co/mlx-community/Inkling-2-Mini-oQ3e-mtp/resolve/5552e32ec7a50fa8e9b0bfe2002aab72f8b78975",
		ModelType: "inkling2_loop",
		Files: []NotesFile{
			{Name: ".gitattributes", Bytes: 1570, SHA256: "34448b82c17d60fec9b65b1f093c115ddbaadc04beb1b0140b6bfed2e012a930"},
			{Name: "README.md", Bytes: 2202, SHA256: "051766c82dcb1c6c30f1f12b3c1b4e6c322e8c707d0d59b281d1b09527a01fbc"},
			{Name: "chat_template.jinja", Bytes: 6868, SHA256: "53a9035f3255945704b5857657cfb00c1165090c0641c4f782a0cbf268cc16dc"},
			{Name: "config.json", Bytes: 15233, SHA256: "a5d4b22244cc253668eb209b617ba4dbae591bad41ec6389f7e0059a4fa46a55"},
			{Name: "generation_config.json", Bytes: 98, SHA256: "a08737c07a65a8fdf69f7cf086576210e5aad4b241437090b26d7b0c4f7905f7"},
			{Name: "model-00001-of-00003.safetensors", Bytes: 5210355613, SHA256: "2f5073870e115e83651541a125b1f12e231f1ea8d800920549fadb8dc2a4e8e8"},
			{Name: "model-00002-of-00003.safetensors", Bytes: 5262058719, SHA256: "151d2d41b0c6cf1c5d8885bd0f76620804c21d0f4ba894fcbbf65ab0a8049421"},
			{Name: "model-00003-of-00003.safetensors", Bytes: 2565819942, SHA256: "651d791ec135667bce1669b270899c7afea516970b4a014354fc3a863cf5bc60"},
			{Name: "model.safetensors.index.json", Bytes: 90189, SHA256: "68a565a3c8561dd2ebf03a120a212e8806f61148dbd43ee3989e077c3ca63079"},
			{Name: "mtp.safetensors", Bytes: 635801416, SHA256: "7c3b651317f01f73bcf4e1dceba66ef8b7e1a1eac6bc171e882e690a4b10a1d2"},
			{Name: "processor_config.json", Bytes: 461, SHA256: "d7350adce18c8be4b607f261c8f0f7eabbf720bb7aaf648a43d4f8372bbacc2d"},
			{Name: "special_tokens_map.json", Bytes: 529, SHA256: "c16f44b3594563d82743ddb0417a2be1bfe3e2000dfad2da4b8f32554593e1a0"},
			{Name: "tokenizer.json", Bytes: 26178678, SHA256: "7f332727f9a3f093dd452a39cc978e6757627e5dad1b0673aa4e75174f236dd6"},
			{Name: "tokenizer_config.json", Bytes: 13235, SHA256: "bf09342d285139fd37ce10c70878af1d52cb390e9901e10248654293a80ee636"},
		},
		ResidentBytes: 14_200_000_000,
		MinMemoryGB:   32,
		MinMacOS:      15,
		Arch:          "arm64",
	},
	{
		// Inkling-2-Mini oQ2.5e with its MTP head: the lighter alternative to oQ3e (3 GiB less peak footprint), selectable
		// only. T8b eval: 887 grounded items, 0 real inventions, 2.52 min per 60 min of audio, peak 15.87 GiB. It earns no
		// lower tier than oQ3e (floor 32: F2 bound 25, resident + 17 GB 29), so there is nothing for it to be the automatic
		// choice of; it is never picked automatically.
		ID: "inkling-2-mini-oq2.5e", Kind: NotesKindOptional, Name: "Inkling-2-Mini oQ2.5e (MLX)",
		Engine: NotesEngineMLX, Dir: "Inkling-2-Mini-oQ2.5e-mtp",
		Revision:  "d4a4f3f555fdf6f06102de1865d07e8ac5effe6d",
		URL:       "https://huggingface.co/mlx-community/Inkling-2-Mini-oQ2.5e-mtp/resolve/d4a4f3f555fdf6f06102de1865d07e8ac5effe6d",
		ModelType: "inkling2_loop",
		Files: []NotesFile{
			{Name: ".gitattributes", Bytes: 1570, SHA256: "34448b82c17d60fec9b65b1f093c115ddbaadc04beb1b0140b6bfed2e012a930"},
			{Name: "README.md", Bytes: 2345, SHA256: "23389ddea0dbb54e2d7c091fa55052aced061a2e3e87151a32961008e3c5f9ee"},
			{Name: "chat_template.jinja", Bytes: 6868, SHA256: "53a9035f3255945704b5857657cfb00c1165090c0641c4f782a0cbf268cc16dc"},
			{Name: "config.json", Bytes: 19437, SHA256: "50a56e1d40f81be6b4a3bb37887ac94ec0bdbd9ab2b2493c99011203c93dfe0b"},
			{Name: "generation_config.json", Bytes: 98, SHA256: "a08737c07a65a8fdf69f7cf086576210e5aad4b241437090b26d7b0c4f7905f7"},
			{Name: "model-00001-of-00003.safetensors", Bytes: 5046935768, SHA256: "5f456f6c1ee8023f7f353772a82de8291a5f105fb487538d962651fe182c9743"},
			{Name: "model-00002-of-00003.safetensors", Bytes: 5045903806, SHA256: "9ecf85ccba9541134189feb2375f4b73887485e007878cce55a18c05230bc00d"},
			{Name: "model-00003-of-00003.safetensors", Bytes: 810416000, SHA256: "c4604345eac00bf9e79a310355f6244ea3f8c0ec2f33a8ba47673605c05fe97e"},
			{Name: "model.safetensors.index.json", Bytes: 90189, SHA256: "f1a672a872e4104f93f8b980f0d521c2cb6e52ddf4c18cccd4756d4bd0bd695a"},
			{Name: "mtp.safetensors", Bytes: 635801416, SHA256: "7c3b651317f01f73bcf4e1dceba66ef8b7e1a1eac6bc171e882e690a4b10a1d2"},
			{Name: "processor_config.json", Bytes: 461, SHA256: "d7350adce18c8be4b607f261c8f0f7eabbf720bb7aaf648a43d4f8372bbacc2d"},
			{Name: "special_tokens_map.json", Bytes: 529, SHA256: "c16f44b3594563d82743ddb0417a2be1bfe3e2000dfad2da4b8f32554593e1a0"},
			{Name: "tokenizer.json", Bytes: 26178678, SHA256: "7f332727f9a3f093dd452a39cc978e6757627e5dad1b0673aa4e75174f236dd6"},
			{Name: "tokenizer_config.json", Bytes: 13235, SHA256: "bf09342d285139fd37ce10c70878af1d52cb390e9901e10248654293a80ee636"},
		},
		ResidentBytes: 12_900_000_000,
		MinMemoryGB:   32,
		MinMacOS:      15,
		Arch:          "arm64",
	},
	{
		// Qwen3.5-9B on MLX: the automatic choice on Apple Silicon with 24-31 GB, where no Inkling build fits (oMLX 0.8.4
		// cannot load the one small enough). No MTP head; thinking is off in every request. T8b eval: 920 grounded items,
		// 2 real misattributions on 12 meetings, 3.35 min per 60 min, peak 8.00 GiB. Floor 24: F2 bound 19, resident +
		// 17 GB 24, the 9B GGUF row's floor.
		ID: "qwen3.5-9b-mlx", Kind: NotesKindStandard, Name: "Qwen3.5-9B MLX 4-bit",
		Engine: NotesEngineMLX, Dir: "Qwen3.5-9B-MLX-4bit",
		Revision:  "938d8919941c6e7efd3c7150eff7fe9d12afa631",
		URL:       "https://huggingface.co/mlx-community/Qwen3.5-9B-MLX-4bit/resolve/938d8919941c6e7efd3c7150eff7fe9d12afa631",
		ModelType: "qwen3_5",
		Files: []NotesFile{
			{Name: ".gitattributes", Bytes: 1570, SHA256: "34448b82c17d60fec9b65b1f093c115ddbaadc04beb1b0140b6bfed2e012a930"},
			{Name: "README.md", Bytes: 1954, SHA256: "7cbe4c3e07a5465d52d60c94c71f8d578113550eb767d331553f9ca19538ce56"},
			{Name: "chat_template.jinja", Bytes: 7756, SHA256: "a4aee8afcf2e0711942cf848899be66016f8d14a889ff9ede07bca099c28f715"},
			{Name: "config.json", Bytes: 3331, SHA256: "a96942cb6a8a1d3f1d17514d81a1925d04362a6a3233b389d13012211baaa9f8"},
			{Name: "model-00001-of-00002.safetensors", Bytes: 5349771222, SHA256: "a68b87558c6ef43f74c2bd63ce7e9092ceddc3101f3def0030774bae5f42aadd"},
			{Name: "model-00002-of-00002.safetensors", Bytes: 600449850, SHA256: "b0a770bf8469c7f3f18756a0e0283f1c1174344a83e059a4e483f6af4907352d"},
			{Name: "model.safetensors.index.json", Bytes: 123592, SHA256: "dd023913fb87cfdae27fb11dcf695117c925833796ccac3c64117d6652d8ff1e"},
			{Name: "preprocessor_config.json", Bytes: 390, SHA256: "27225450ac9c6529872ee1924fcb0962ff5634834f817040f444118116f4e516"},
			{Name: "processor_config.json", Bytes: 1300, SHA256: "14932921ca485d458a04dafd8069fbb0a4505622a48208d19ed247115801385b"},
			{Name: "tokenizer.json", Bytes: 19989343, SHA256: "87a7830d63fcf43bf241c3c5242e96e62dd3fdc29224ca26fed8ea333db72de4"},
			{Name: "tokenizer_config.json", Bytes: 1139, SHA256: "e98f1901ac6f0adff67b1d540bfa0c36ac1a0cf59eb72ed78146ef89aafa1182"},
			{Name: "video_preprocessor_config.json", Bytes: 385, SHA256: "7768af27c1fafa9cc9011c1dc20067e03f8915e03b63504550e11d5066986d13"},
			{Name: "vocab.json", Bytes: 6722759, SHA256: "ce99b4cb2983d118806ce0a8b777a35b093e2000a503ebde25853284c9dfa003"},
		},
		ResidentBytes: 7_200_000_000,
		MinMemoryGB:   24,
		MinMacOS:      15,
		Arch:          "arm64",
	},
	{
		ID: "qwen3.5-9b", Kind: NotesKindStandard, Name: "Qwen3.5-9B Q4_K_M",
		Engine: NotesEngineLlamaCpp,
		Files: []NotesFile{
			{
				Name: "Qwen3.5-9B-Q4_K_M.gguf", Bytes: 5680522464,
				SHA256: "03b74727a860a56338e042c4420bb3f04b2fec5734175f4cb9fa853daf52b7e8",
			},
		},
		URL: "https://huggingface.co/unsloth/Qwen3.5-9B-GGUF/resolve/3885219b6810b007914f3a7950a8d1b469d598a5",
		// 24 GB: below it the 9B (about 7 GB resident, plus its KV cache) leaves
		// the browser running the call (1.5-4 GB) and macOS too little room; an
		// emulated 16 GB run fitted it with ~300 MB of GPU headroom.
		MinMemoryGB: 24,
		Arch:        "",
	},
	{
		ID: "qwen3.5-4b", Kind: NotesKindCompact, Name: "Qwen3.5-4B Q4_K_M",
		Engine: NotesEngineLlamaCpp,
		Files: []NotesFile{
			{
				Name: NotesModelFile, Bytes: NotesModelBytes,
				SHA256: "00fe7986ff5f6b463e62455821146049db6f9313603938a70800d1fb69ef11a4",
			},
		},
		URL: "https://huggingface.co/unsloth/Qwen3.5-4B-GGUF/resolve/e87f176479d0855a907a41277aca2f8ee7a09523",
		// NotesMinMemoryGB: the smallest Mac any catalog model is offered on.
		MinMemoryGB: NotesMinMemoryGB,
		Arch:        "",
	},
	{
		// Qwen3.5-4B on MLX: the automatic choice on Apple Silicon with 16-23 GB, the only build that fits there. No MTP
		// head. T8b eval: 811 grounded items, 4 real inventions on 12 meetings (the weakest row measured), 1.96 min per 60
		// min, peak footprint 5.22 GiB.
		ID: "qwen3.5-4b-mlx", Kind: NotesKindCompact, Name: "Qwen3.5-4B MLX 4-bit",
		Engine: NotesEngineMLX, Dir: "Qwen3.5-4B-MLX-4bit",
		Revision:  "32f3e8ecf65426fc3306969496342d504bfa13f3",
		URL:       "https://huggingface.co/mlx-community/Qwen3.5-4B-MLX-4bit/resolve/32f3e8ecf65426fc3306969496342d504bfa13f3",
		ModelType: "qwen3_5",
		Files: []NotesFile{
			{Name: ".gitattributes", Bytes: 1570, SHA256: "34448b82c17d60fec9b65b1f093c115ddbaadc04beb1b0140b6bfed2e012a930"},
			{Name: "README.md", Bytes: 2273, SHA256: "49c0a725bdd22705d2d34b93cfe20463b673e3339ce4de8b81a340c05cfef5bc"},
			{Name: "chat_template.jinja", Bytes: 7756, SHA256: "a4aee8afcf2e0711942cf848899be66016f8d14a889ff9ede07bca099c28f715"},
			{Name: "config.json", Bytes: 3366, SHA256: "f3efc81b2ea8d96a45301037d3ccccbcccdef44a961845c87f286aaddbc6eaaa"},
			{Name: "model.safetensors", Bytes: 3034300695, SHA256: "5fb9acd0246866381cf8c5c354c6db1019f6498eec4ccb4f5edcc71ffeacb2db"},
			{Name: "model.safetensors.index.json", Bytes: 101944, SHA256: "52e534c41f7b97708329c85f762e5882bf48bd5955a422c6ae74eba321e6048a"},
			{Name: "preprocessor_config.json", Bytes: 390, SHA256: "27225450ac9c6529872ee1924fcb0962ff5634834f817040f444118116f4e516"},
			{Name: "processor_config.json", Bytes: 1300, SHA256: "14932921ca485d458a04dafd8069fbb0a4505622a48208d19ed247115801385b"},
			{Name: "tokenizer.json", Bytes: 19989343, SHA256: "87a7830d63fcf43bf241c3c5242e96e62dd3fdc29224ca26fed8ea333db72de4"},
			{Name: "tokenizer_config.json", Bytes: 1139, SHA256: "e98f1901ac6f0adff67b1d540bfa0c36ac1a0cf59eb72ed78146ef89aafa1182"},
			{Name: "video_preprocessor_config.json", Bytes: 385, SHA256: "7768af27c1fafa9cc9011c1dc20067e03f8915e03b63504550e11d5066986d13"},
			{Name: "vocab.json", Bytes: 6722759, SHA256: "ce99b4cb2983d118806ce0a8b777a35b093e2000a503ebde25853284c9dfa003"},
		},
		// The floor is the catalog's lowest tier, like the 4B GGUF row's: the F2 bound ceil(TotalBytes/GiB x 1.2) + 12 is
		// 16. The "resident + 17 GB" bound does not govern here: its 17 GB of overhead was derived from a 7 GB resident
		// model and does not scale down to a 4 GB one (it would put this row at 21, leaving 16-23 GB Macs without notes),
		// and the measured peak footprint of 5.2 GiB leaves 10.8 GiB on a 16 GB Mac. Real 16 GB behaviour is unmeasured.
		ResidentBytes: 4_300_000_000,
		MinMemoryGB:   NotesMinMemoryGB,
		MinMacOS:      15,
		Arch:          "arm64",
	},
	{
		ID: "qwen3.8-27b-uncensored", Kind: NotesKindUncensored, Name: "Qwen3.8-27B abliterated UD Q5_K_XL",
		Engine: NotesEngineLlamaCpp,
		Files: []NotesFile{
			{
				Name: "Huihui-Qwen3.8-27B-abliterated-UD-Q5_K_XL.gguf", Bytes: 20673612704,
				SHA256: "a6ff520853eba5cad302a2a16144b7fe683792cca7fb2830a08479e78ebe12b6",
			},
		},
		URL:         "https://huggingface.co/huihui-ai/Huihui-Qwen3.8-27B-abliterated-GGUF/resolve/1c69098e9c32db6dc06fc48f1d6cc75ad07da89e",
		MinMemoryGB: 32,
		Arch:        "",
	},
}

// NotesMLXPack is one pinned oMLX engine build: a release asset of this
// repository, verified by size and sha256 before it is unpacked. Model rows
// must never rely on a floating pack, so every row names an immutable release
// tag. MinMacOS and MinMinor are the macOS version floor: macos26 runs from
// 26.2 (its mlx wheels carry a 26.2 deployment target), so 26.0 and 26.1 get
// macos15. NotesMLXPackFor derives the choice from these two fields alone.
type NotesMLXPack struct {
	Variant  string
	URL      string
	Bytes    int64
	SHA256   string
	MinMacOS int
	// UnpackedBytes is the pack's size once unpacked: the sum of the regular files' sizes in the tarball's own listing
	// (python tarfile over the published asset). The installer needs the archive and the unpacked tree on disk together
	// at its peak, so its disk check adds this to the remaining download.
	UnpackedBytes int64
	// MinMinor is the minor floor within MinMacOS (26.2 → MinMacOS 26, MinMinor 2): the one place the pack's
	// deployment target is written. NotesMLXPackFor picks from it; no second constant names 26.2.
	MinMinor int
}

// NotesMLXPacks pins the notes-mlx-omlx-0.8.5-r1 release (oMLX 0.8.5; the patches directory is empty).
// A bump is a new release tag and a new pin here; the values are the release's SHA256SUMS and asset
// sizes. Until the r1 pack is built and published, the digests and sizes below are the r2 release's.
var NotesMLXPacks = []NotesMLXPack{
	{
		Variant:  "macos15",
		URL:      "https://github.com/anatolykoptev/ox-say/releases/download/notes-mlx-omlx-0.8.5-r1/notes-mlx-macos15.tar.gz",
		Bytes:    372546663,
		SHA256:   "76ac980bb43550ec1629fab6ca933d698a197914a7ccbae354eb862fd54def87",
		MinMacOS: 15,
		// 31697 tar entries; the regular files' sizes summed over the published asset (python tarfile, r2 release).
		UnpackedBytes: 1176351152,
	},
	{
		Variant:  "macos26",
		URL:      "https://github.com/anatolykoptev/ox-say/releases/download/notes-mlx-omlx-0.8.5-r1/notes-mlx-macos26.tar.gz",
		Bytes:    407072891,
		SHA256:   "8464f3784e4216b1275bd86c1c815b98421c7acfdd6044061cc57b9bd14e4ecb",
		MinMacOS: 26,
		// 31697 tar entries; the regular files' sizes summed over the published asset (python tarfile, r2 release).
		UnpackedBytes: 1248066474,
		MinMinor:      2, // the macosx_26_0 mlx wheels carry minos 26.2 (libmlx.dylib, mlx/core.so)
	},
}

// NotesInstallMemoryBlock is the install-admission check for a row that is not on disk yet: with memory that could not
// be read, a row above the lowest tier is not downloaded on a guess, however it was chosen (an id, a pin, a saved pick).
// It shares notesFits with automatic selection. "" when the download may start (known memory is gated by NotesBlock).
func NotesInstallMemoryBlock(e *NotesModelEntry, hostMem uint64) (code, reason string) {
	if e == nil || hostMem != 0 || notesFits(e, hostMem) {
		return "", ""
	}
	return NotesReasonUnsupported, fmt.Sprintf("This Mac's memory could not be read, and %s needs at least %d GB. Restart ox-say, or choose a smaller notes model.",
		e.Name, e.MinMemoryGB)
}

// NotesMLXModelTypeAllowed reports whether a user's own MLX directory with this config.json model_type is admitted:
// any non-empty one. It is deliberately independent of the catalog: a row declaring its ModelType must not turn into an
// allowlist that refuses a custom folder the engine could load (the load itself is the next check). A catalog-owned
// folder is checked by its manifest instead.
func NotesMLXModelTypeAllowed(modelType string) bool {
	return modelType != ""
}

// NotesMLXPackFor is the pack variant this host runs: of the packs whose OS
// floor the host meets, the one with the highest floor (macos26 over macos15
// from macOS 26.2; macos15 below that). nil when no pack fits — macOS older
// than every floor, or a host whose version could not be read.
func NotesMLXPackFor(h NotesHost) *NotesMLXPack {
	var best *NotesMLXPack
	for i := range NotesMLXPacks {
		p := &NotesMLXPacks[i]
		if h.MacOSMajor == 0 || h.MacOSMajor < p.MinMacOS || (h.MacOSMajor == p.MinMacOS && h.MacOSMinor < p.MinMinor) {
			continue
		}
		if best == nil || p.MinMacOS > best.MinMacOS || (p.MinMacOS == best.MinMacOS && p.MinMinor > best.MinMinor) {
			best = p
		}
	}
	return best
}

// TotalBytes is the model's download and disk size: the sum of its pinned
// files, not a second number that can drift from them.
func (e NotesModelEntry) TotalBytes() int64 {
	var total int64
	for _, f := range e.Files {
		total += f.Bytes
	}
	return total
}

// Path is where the resolved model lives under modelsDir: the GGUF file for
// llama.cpp, the model directory for MLX.
func (e NotesModelEntry) Path(modelsDir string) string {
	if e.Dir != "" {
		return filepath.Join(modelsDir, e.Dir)
	}
	if len(e.Files) == 0 {
		return ""
	}
	return filepath.Join(modelsDir, e.Files[0].Name)
}

// NotesExclusiveBytes is the size above which a notes model is a large
// exclusive engine (see NotesExclusiveBelowGB); below it the notes engine may
// stay resident next to the voices on a big Mac.
const NotesExclusiveBytes = 12 << 30

// NotesExclusiveBelowGB is the Mac size under which a notes model over
// NotesExclusiveBytes takes turns with the other large engines — a wider net
// than OneLargeEngineBelowGB, because a 20 GB model does not share a 32 GB Mac.
const NotesExclusiveBelowGB = 48

// NotesModelEnv records that OX_SAY_NOTES_MODEL (or --notes-model) was given,
// so the resolver can tell an operator's pin from the built-in default even
// when the pin names the default path.

// Sources of the resolved notes model: env (OX_SAY_NOTES_MODEL, fixed by the
// install), saved (the user's stored choice), automatic (the catalog default).
const (
	NotesSourceEnv       = "env"
	NotesSourceSaved     = "saved"
	NotesSourceAutomatic = "automatic"
)

// Why the resolved model is not the preferred one. disk is the compact-model
// disk fallback today's installer already reports; legacy_engine is a
// llama.cpp row standing in for MLX during the engine transition.
const (
	NotesFallbackDisk         = "disk"
	NotesFallbackLegacyEngine = "legacy_engine"
)

// Why the row a fallback replaced could not run on this host.
const (
	NotesFallbackCauseUnsupportedArch = "unsupported_arch"
)

// NotesChoice is the user's stored pick of notes model — the contents of
// $OX_SAY_HOME/notes-model.json: {"id":"<catalog id>"} or {"path":"/abs/x.gguf"}.
// Exactly one of ID and Path is set; a file that holds neither (or an unknown
// id, or a relative path) is treated as no choice by the loader.
type NotesChoice struct {
	ID   string `json:"id,omitempty"`
	Path string `json:"path,omitempty"`
}

// NotesHost is what model resolution needs to know about this Mac. Arch is
// the process architecture (arm64, amd64; x86_64 is accepted as an alias).
// MacOSMajor is 15 for macOS 15.x, 0 when it cannot be read. Transition is
// true while llama.cpp is still allowed to serve Apple Silicon.
type NotesHost struct {
	HostMem    uint64
	Arch       string
	MacOSMajor int
	// MacOSMinor is the minor version (26.2 → 2), 0 when unread. Only a pack's finer OS floor reads it.
	MacOSMinor int
	Transition bool
	// NoMLX is set when this process is not on macOS (oMLX is macOS-only): an arm64 Linux CI runner or container is not
	// Apple Silicon, so no MLX row is offered, preferred or named as the blocked target. The zero value keeps the
	// literal hosts of the tests (and every Mac) as they were.
	NoMLX bool
}

// NotesResolveInput is what ResolveNotesModel needs; the caller gathers the
// IO (env, saved file, host facts, installed checks) so the choice itself
// stays pure and table-tested.
type NotesResolveInput struct {
	EnvPath   string            // OX_SAY_NOTES_MODEL, "" when unset
	Choice    *NotesChoice      // nil: no saved choice (absent, unreadable or unknown)
	ModelsDir string            // <home>/models
	Host      NotesHost         // memory, architecture, macOS and transition state
	Catalog   []NotesModelEntry // the rows the choice may name
	Installed func(string) bool // regular-file check on a model path
}

// NotesResolution is the answer: which file or directory the notes engine
// loads next, why that model, and whether it is on disk. Entry is nil for a
// custom file. Fallback names an engine substitution; it is empty whenever
// the resolution is the host's preferred engine.
type NotesResolution struct {
	Source    string           // env | saved | automatic
	ID        string           // catalog id, or "custom"
	Path      string           // the file or directory the notes engine names
	Entry     *NotesModelEntry // the catalog row, nil for a custom file
	Installed bool
	Host      NotesHost
	// Fallback names the substitution (legacy_engine); FallbackCause keeps why
	// the replaced row was unusable here (unsupported_arch) when that is known.
	Fallback      string
	FallbackCause string
}

// NotesModelByID finds a catalog entry by id.
func NotesModelByID(catalog []NotesModelEntry, id string) *NotesModelEntry {
	for i := range catalog {
		if catalog[i].ID == id {
			return &catalog[i]
		}
	}
	return nil
}

// NotesEntryForPath finds the catalog entry a model path belongs to. A GGUF
// path names its file; an MLX path names the model directory or a file inside
// it. This is the one by-path lookup, shared by the resolver and the daemon.
func NotesEntryForPath(catalog []NotesModelEntry, p string) *NotesModelEntry {
	if p == "" {
		return nil
	}
	clean := filepath.Clean(p)
	base := filepath.Base(clean)
	for i := range catalog {
		e := &catalog[i]
		if e.Dir != "" {
			// A directory row is named by its directory only: its file names (config.json, tokenizer.json) are shared by
			// every MLX row, so a file name says nothing about which row a path belongs to.
			if notesPathHasSegment(clean, e.Dir) {
				return e
			}
			continue
		}
		for _, f := range e.Files {
			if filepath.Base(f.Name) == base {
				return e
			}
		}
	}
	return nil
}

func notesPathHasSegment(path, want string) bool {
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == want {
			return true
		}
	}
	return false
}

// NotesEngineOf is the engine the resolution needs: the catalog row's engine,
// or the custom-path rule — a directory is MLX, a regular file is llama.cpp
// whatever its suffix. The .gguf suffix decides only a path that is not on
// disk yet, so a missing download keeps the gate it had before the stat.
func NotesEngineOf(r NotesResolution) string {
	if r.Entry != nil {
		return r.Entry.Engine
	}
	path := filepath.Clean(r.Path)
	if path == "." || path == string(filepath.Separator) {
		return ""
	}
	if st, err := os.Stat(path); err == nil {
		if st.IsDir() {
			return NotesEngineMLX
		}
		if st.Mode().IsRegular() {
			return NotesEngineLlamaCpp
		}
	}
	if strings.EqualFold(filepath.Ext(path), ".gguf") {
		return NotesEngineLlamaCpp
	}
	return NotesEngineMLX
}

// notesFits reports whether this Mac's memory runs the entry as a DOWNLOAD target. An unknown size (0) is treated as the
// smallest Mac any catalog model is offered on (NotesMinMemoryGB): a 16 GB Mac whose memory read failed must never be
// handed a 17 GB model. A model already installed is not held to it (ResolveNotesModel, NotesBlock): it keeps serving.
func notesFits(e *NotesModelEntry, hostMem uint64) bool {
	if hostMem == 0 {
		hostMem = NotesMinMemoryGB * bytesPerGB
	}
	return hostMem >= uint64(e.MinMemoryGB)*bytesPerGB
}

func notesNormalizedArch(arch string) string {
	switch strings.ToLower(arch) {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	default:
		return strings.ToLower(arch)
	}
}

func notesKnownEngine(engine string) bool {
	return engine == NotesEngineMLX || engine == NotesEngineLlamaCpp
}

const notesMLXMinMacOS = 15

func notesEntryMinMacOS(e *NotesModelEntry) int {
	if e == nil {
		return 0
	}
	if e.Engine == NotesEngineMLX && e.MinMacOS == 0 {
		return notesMLXMinMacOS
	}
	return e.MinMacOS
}

// notesEngineArchSupported is the architecture half of the engine rule. The
// legacy rows have Arch "": llama.cpp serves Intel, and arm64 only while the
// transition is open. MLX is native Apple Silicon only.
func notesEngineArchSupported(engine, entryArch string, h NotesHost) bool {
	arch := notesNormalizedArch(h.Arch)
	if want := notesNormalizedArch(entryArch); want != "" && arch != want {
		return false
	}
	switch engine {
	case NotesEngineMLX:
		return arch == "arm64" && !h.NoMLX
	case NotesEngineLlamaCpp:
		return arch == "amd64" || (arch == "arm64" && h.Transition)
	default:
		return false
	}
}

// notesMinMacOSFor is the oldest macOS this row runs on for this host: the row's own floor, and on Apple Silicon at least
// macOS 15 whatever the engine — ox-llm is no longer an arm64 notes engine below it, so the transition's installed GGUF
// must not keep notes running there. A macOS version that could not be read raises no floor of its own.
func notesMinMacOSFor(e *NotesModelEntry, h NotesHost) int {
	return max(notesEntryMinMacOS(e), notesHostMinMacOS(h))
}

// notesHostMinMacOS is the host's own floor, whatever the model: macOS 15 on Apple Silicon (when the version is known),
// none elsewhere. The one place the arm64 floor is written; a custom model without a catalog row takes it directly.
func notesHostMinMacOS(h NotesHost) int {
	if notesNormalizedArch(h.Arch) == "arm64" && h.MacOSMajor != 0 {
		return notesMLXMinMacOS
	}
	return 0
}

func notesOSCompatible(minMacOS int, h NotesHost) bool {
	return minMacOS == 0 || (h.MacOSMajor != 0 && h.MacOSMajor >= minMacOS)
}

// notesEngineCompatible is the engine/architecture/OS gate without the memory
// floor. A saved choice that fails it can fall back to the automatic row; a
// choice that merely needs more memory stays the user's choice and blocks.
func notesEngineCompatible(e *NotesModelEntry, h NotesHost) bool {
	return e != nil && len(e.Files) > 0 && notesKnownEngine(e.Engine) &&
		notesEngineArchSupported(e.Engine, e.Arch, h) &&
		notesOSCompatible(notesMinMacOSFor(e, h), h)
}

// NotesOffered reports whether this host can run the entry: engine,
// architecture, macOS floor and memory. It is the row-level gate the catalog
// UI and the automatic resolver share.
func NotesOffered(e *NotesModelEntry, h NotesHost) bool {
	return notesEngineCompatible(e, h) && notesFits(e, h.HostMem)
}

func notesPreferredEngine(h NotesHost) string {
	if notesNormalizedArch(h.Arch) == "arm64" && h.MacOSMajor >= notesMLXMinMacOS {
		return NotesEngineMLX
	}
	return NotesEngineLlamaCpp
}

// notesKindAutomatic: only standard and compact rows are ever the automatic choice.
func notesKindAutomatic(kind string) bool {
	return kind == NotesKindStandard || kind == NotesKindCompact
}

func notesAutomaticKindRank(kind string) int {
	switch kind {
	case NotesKindStandard:
		return 0
	case NotesKindCompact:
		return 1
	default:
		return 2
	}
}

type notesAutomaticCandidate struct {
	entry *NotesModelEntry
	index int
}

// notesAutomaticCandidates is the automatic catalog in priority order:
// standard before compact, and within a kind the host's preferred engine
// first. Catalog order breaks remaining ties. requireOS=false is used only to
// find a row whose sole blocker is an old macOS, so the user-facing gate can
// name that floor instead of reporting a generic missing model.
func notesAutomaticCandidates(catalog []NotesModelEntry, h NotesHost, requireOS bool) []notesAutomaticCandidate {
	out := make([]notesAutomaticCandidate, 0, len(catalog))
	for i := range catalog {
		e := &catalog[i]
		if !notesKindAutomatic(e.Kind) || len(e.Files) == 0 || !notesKnownEngine(e.Engine) {
			continue
		}
		if !notesEngineArchSupported(e.Engine, e.Arch, h) {
			continue
		}
		if requireOS && !notesOSCompatible(notesMinMacOSFor(e, h), h) {
			continue
		}
		out = append(out, notesAutomaticCandidate{entry: e, index: i})
	}
	preferred := notesPreferredEngine(h)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		// The host's preferred engine ranks first, the kind only within an engine: an installed compact MLX row beats an
		// installed standard GGUF on a supported Apple Silicon Mac, and with nothing installed the target is the MLX row.
		if a.entry.Engine != b.entry.Engine {
			return a.entry.Engine == preferred
		}
		if ka, kb := notesAutomaticKindRank(a.entry.Kind), notesAutomaticKindRank(b.entry.Kind); ka != kb {
			return ka < kb
		}
		return a.index < b.index
	})
	return out
}

func notesAutomaticOSBlocked(catalog []NotesModelEntry, h NotesHost) []notesAutomaticCandidate {
	all := notesAutomaticCandidates(catalog, h, false)
	out := all[:0]
	for _, c := range all {
		if !notesOSCompatible(notesMinMacOSFor(c.entry, h), h) {
			out = append(out, c)
		}
	}
	return out
}

// automaticEntry picks the model an install with no id downloads and a
// resolution with nothing installed reports: the first automatic entry that
// fits this Mac, or the compact entry when nothing fits (the lightest file,
// for a sensible -m and size). When every compatible row is excluded only by
// the macOS floor, the first such row is returned so NotesBlock can name the
// required macOS version.
func automaticEntry(catalog []NotesModelEntry, host NotesHost) *NotesModelEntry {
	candidates := notesAutomaticCandidates(catalog, host, true)
	for _, c := range candidates {
		if notesFits(c.entry, host.HostMem) {
			return c.entry
		}
	}
	for _, c := range candidates {
		if c.entry.Kind == NotesKindCompact {
			return c.entry
		}
	}
	if len(candidates) == 0 {
		if blocked := notesAutomaticOSBlocked(catalog, host); len(blocked) > 0 {
			return blocked[0].entry
		}
	}
	return nil
}

// NotesDiskFallback is the model a no-id install drops to when the disk
// cannot hold the target: the first compact row in the resolver's eligible
// automatic set that runs on the target's own engine family. The host gate is
// the resolver's gate — an Intel Mac must not receive an MLX compact row, and
// a post-transition Apple Silicon Mac must not receive a llama.cpp one.
func NotesDiskFallback(catalog []NotesModelEntry, target *NotesModelEntry, host NotesHost) *NotesModelEntry {
	if target == nil || !notesKnownEngine(target.Engine) {
		return nil
	}
	for _, c := range notesAutomaticCandidates(catalog, host, true) {
		e := c.entry
		if e.Kind != NotesKindCompact || e.ID == target.ID || e.Engine != target.Engine {
			continue
		}
		if !notesFits(e, host.HostMem) {
			continue
		}
		return e
	}
	return nil
}

// NotesAutomaticEntry is the resolver's automatic target for a host before
// the disk check runs: the same candidate set and memory floors as a real
// resolution, exported so the install status reports the disk fallback
// against exactly the target the installer would have chosen.
func NotesAutomaticEntry(catalog []NotesModelEntry, host NotesHost) *NotesModelEntry {
	return automaticEntry(catalog, host)
}

// notesAutomaticMLXTarget is the MLX row an automatic choice on this host would download: the first eligible, fitting MLX
// candidate, whatever its kind. nil when the host cannot run MLX or no row fits.
func notesAutomaticMLXTarget(catalog []NotesModelEntry, h NotesHost) *NotesModelEntry {
	for _, c := range notesAutomaticCandidates(catalog, h, true) {
		if c.entry.Engine == NotesEngineMLX && notesFits(c.entry, h.HostMem) {
			return c.entry
		}
	}
	return nil
}

// ResolveNotesModel is the one place the notes model file is chosen, in order:
//
//  1. OX_SAY_NOTES_MODEL set (an operator's pin, written by the installer):
//     it wins over a saved choice. Its path matching a catalog model is that
//     entry; anything else is a custom file.
//  2. A saved choice: a catalog id resolves to its model path when that
//     engine can run here; a custom path resolves to the path itself. A known
//     catalog id whose engine cannot run here falls through to automatic and
//     the substitution is reported in Fallback.
//  3. Automatic: the first of the automatic entries (standard, then compact)
//     that fits this Mac's memory AND is installed; when none is installed,
//     the first that fits. The host's preferred engine wins inside one kind:
//     MLX on Apple Silicon macOS 15+, llama.cpp on Intel and during the
//     transition where an installed GGUF is what the Mac already has.
//
// It runs per notes-engine start and per status read: a model deleted or
// fetched between calls is picked up without a restart.
func ResolveNotesModel(in NotesResolveInput) NotesResolution {
	installed := in.Installed
	if installed == nil {
		installed = func(string) bool { return false }
	}
	if in.EnvPath != "" {
		out := NotesResolution{Source: NotesSourceEnv, Path: in.EnvPath, Host: in.Host}
		if e := NotesEntryForPath(in.Catalog, in.EnvPath); e != nil {
			out.ID, out.Entry = e.ID, e
		} else {
			out.ID = NotesCustomID
		}
		out.Installed = installed(in.EnvPath)
		return out
	}
	var incompatibleSaved *NotesModelEntry
	if in.Choice != nil {
		out := NotesResolution{Source: NotesSourceSaved, Host: in.Host}
		switch {
		case in.Choice.Path != "":
			out.ID, out.Path = NotesCustomID, in.Choice.Path
		default:
			if e := NotesModelByID(in.Catalog, in.Choice.ID); e != nil {
				if notesEngineCompatible(e, in.Host) {
					out.ID, out.Entry = e.ID, e
					out.Path = e.Path(in.ModelsDir)
				} else {
					incompatibleSaved = e
				}
			}
		}
		if out.ID != "" {
			out.Installed = installed(out.Path)
			return out
		}
		// A choice the loader should never have passed (unknown id), or one
		// whose engine this host cannot run: fall through to automatic rather
		// than resolving nothing. The second case is reported in Fallback.
	}
	out := NotesResolution{Source: NotesSourceAutomatic, Host: in.Host}
	// The first fitting model that is already here wins; only when none is
	// installed does the reported model become the first fitting download.
	var firstFit *NotesModelEntry
	for _, c := range notesAutomaticCandidates(in.Catalog, in.Host, true) {
		e := c.entry
		fits := notesFits(e, in.Host.HostMem)
		path := e.Path(in.ModelsDir)
		// A model already on disk keeps serving when the memory could not be read: only a DOWNLOAD target is held to
		// the lowest tier (notesFits). Notes never stop because a sysctl failed.
		if installed(path) && (fits || in.Host.HostMem == 0) {
			out.ID, out.Entry, out.Path, out.Installed = e.ID, e, path, true
			break
		}
		if !fits {
			continue
		}
		if firstFit == nil {
			firstFit = e
		}
	}
	if out.Entry == nil {
		if firstFit == nil {
			firstFit = automaticEntry(in.Catalog, in.Host)
		}
		if firstFit != nil {
			out.ID, out.Entry = firstFit.ID, firstFit
			out.Path = firstFit.Path(in.ModelsDir)
			out.Installed = installed(out.Path)
		}
	}
	if out.Entry != nil && out.Entry.Engine == NotesEngineLlamaCpp {
		switch {
		case incompatibleSaved != nil && incompatibleSaved.Engine == NotesEngineMLX:
			out.Fallback = NotesFallbackLegacyEngine
			if !notesEngineArchSupported(incompatibleSaved.Engine, incompatibleSaved.Arch, in.Host) {
				out.FallbackCause = NotesFallbackCauseUnsupportedArch
			}
		case notesPreferredEngine(in.Host) == NotesEngineMLX && notesAutomaticMLXTarget(in.Catalog, in.Host) != nil:
			out.Fallback = NotesFallbackLegacyEngine
		}
	}
	return out
}

// MissingText is the model_missing sentence for this resolution: the catalog
// names its own size; a custom file that is not there gets no download size.
func (r NotesResolution) MissingText() string {
	if r.Entry != nil {
		return fmt.Sprintf("The notes model is not downloaded yet (about %.1f GB).", float64(r.Entry.TotalBytes())/1e9)
	}
	return "The notes model file the notes engine is configured to use is not there."
}

// NotesMLXPython is the interpreter the MLX notes server runs on, inside the pack.
func (c *Config) NotesMLXPython() string {
	return filepath.Join(c.NotesMLXPackDir, "python", "bin", "python3")
}

// ModelsDir is <home>/models, where ox-say's downloads live.
func (c *Config) ModelsDir() string { return filepath.Join(c.Home, "models") }

// NotesEnvPath is the path OX_SAY_NOTES_MODEL (or --notes-model) names, or ""
// when the operator set nothing. A Config literal that points NotesModel at a
// file other than the built-in default counts as an env path — that is the
// value load itself stores.
func (c *Config) NotesEnvPath() string {
	switch {
	case c.NotesModelEnv:
		return c.NotesModel
	case c.NotesModel == "", c.NotesModel == filepath.Join(c.Home, "models", NotesModelFile):
		return ""
	default:
		return c.NotesModel
	}
}

// notesGOOS is runtime.GOOS; a test replaces it to stand in for a Linux CI runner.
var notesGOOS = runtime.GOOS

// hostMacOSMajor is the running macOS's major version, 0 off macOS or when
// the system version cannot be read. It is a variable so tests can pin the
// host without needing a Darwin build.
var hostMacOSMajor = sync.OnceValue(func() int { major, _ := readHostMacOSVersion(); return major })

// hostMacOSMinor is the running macOS's minor version (26.2 → 2), 0 when unread.
var hostMacOSMinor = sync.OnceValue(func() int { _, minor := readHostMacOSVersion(); return minor })

func readHostMacOSVersion() (major, minor int) {
	if runtime.GOOS != "darwin" {
		return 0, 0
	}
	raw, err := os.ReadFile("/System/Library/CoreServices/SystemVersion.plist")
	if err != nil {
		return 0, 0
	}
	const key = "<key>ProductVersion</key>"
	text := string(raw)
	i := strings.Index(text, key)
	if i < 0 {
		return 0, 0
	}
	rest := text[i+len(key):]
	start := strings.Index(rest, "<string>")
	if start < 0 {
		return 0, 0
	}
	rest = rest[start+len("<string>"):]
	end := strings.Index(rest, "</string>")
	if end < 0 {
		return 0, 0
	}
	majorText, tail, _ := strings.Cut(rest[:end], ".")
	n, err := strconv.Atoi(majorText)
	if err != nil {
		return 0, 0
	}
	minorText, _, _ := strings.Cut(tail, ".")
	m, _ := strconv.Atoi(minorText) // "15" alone (no minor) reads as 15.0
	return n, m
}

// NotesHost is the host view notes resolution uses: the memory load already
// gathered, the process architecture and macOS version, and the release's
// engine-transition state.
func (c *Config) NotesHost() NotesHost {
	arch := c.HostArch
	if arch == "" {
		arch = runtime.GOARCH
	}
	macOS, minor := c.HostMacOSMajor, c.HostMacOSMinor
	if macOS == 0 {
		macOS, minor = hostMacOSMajor(), hostMacOSMinor()
	}
	return NotesHost{
		// A host that reports no macOS version while this process is not on macOS (and no test simulates one through
		// HostMacOSMajor) cannot run oMLX, whatever its architecture says.
		NoMLX:      notesGOOS != "darwin" && c.HostMacOSMajor == 0,
		HostMem:    c.HostMemoryBytes,
		Arch:       arch,
		MacOSMajor: macOS,
		MacOSMinor: minor,
		Transition: isRegularFile(c.NotesPackagedBin),
	}
}

// ResolveNotes resolves the notes model this daemon would load now, against
// the real catalog, this Mac and the stored choice the caller read.
func (c *Config) ResolveNotes(choice *NotesChoice, installed func(string) bool) NotesResolution {
	return ResolveNotesModel(NotesResolveInput{
		EnvPath:   c.NotesEnvPath(),
		Choice:    choice,
		ModelsDir: c.ModelsDir(),
		Host:      c.NotesHost(),
		Catalog:   NotesCatalog,
		Installed: installed,
	})
}

// NotesAutomaticDefault is the model an install with no id downloads and a
// missing-everything resolution reports: the first automatic entry this Mac
// can run.
func (c *Config) NotesAutomaticDefault() *NotesModelEntry {
	return automaticEntry(NotesCatalog, c.NotesHost())
}

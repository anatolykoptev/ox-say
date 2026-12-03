package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/anatolykoptev/ox-say/internal/glossary"
	"github.com/anatolykoptev/ox-say/internal/stt"
	"github.com/anatolykoptev/ox-say/internal/wordlists"
)

// sttBoost is the decoder boost list for ONE request: the owner's active glossary pairs as ox-stt term lines
// (glossary.BoostTerms) followed by the enabled code packs' lines, with the configured strength
// (OX_SAY_STT_BOOST_ALPHA, 0 = off). The list is derived from the glossary file and the embedded packs only —
// there is no second store and no file copy — and cached per CONTENT of the active (meant, heard) set AND the
// enabled packs, so a sighting of an existing pair (which rewrites the file) does not derive again, while a pack
// toggle, or packs that were saved before this process started, do. A glossary change never blocks a request: while a new
// list is being derived, the request goes out with the previous one, or with none before the first; the daemon
// derives once at start.
func (d *Daemon) sttBoost() stt.Boost {
	if d.Cfg.STTBoostAlpha <= 0 || d.Glossary == nil {
		return stt.Boost{}
	}
	pairs, gen := d.glossaryPairsGen()
	packs := d.codePacks()
	packKey := strings.Join(packs, ",")
	d.tbMu.Lock()
	if !d.tbKeyOK || d.tbSeenGen != gen {
		d.tbSeenGen, d.tbGlKey, d.tbKeyOK = gen, boostKey(pairs), true
	}
	key := d.tbGlKey + "|" + packKey
	d.tbCurKey = key
	if d.tbPacks != packKey {
		// The enabled packs changed under the cached list (a PUT still publishing, a settings file edited, packs
		// saved before this process started): never answer with the old packs' lines. Derive now and return the new
		// list; a glossary-only change below stays asynchronous.
		d.tbMu.Unlock()
		d.deriveBoost(pairs, packs, key)
		d.tbMu.Lock()
		defer d.tbMu.Unlock()
		return stt.Boost{Alpha: d.Cfg.STTBoostAlpha, Terms: d.tbTerms}
	}
	defer d.tbMu.Unlock()
	if !(d.tbHave && d.tbKey == key) && !d.tbBuilding {
		d.tbBuilding = true
		go d.deriveBoost(pairs, packs, key)
	}
	return stt.Boost{Alpha: d.Cfg.STTBoostAlpha, Terms: d.tbTerms}
}

// refreshBoost derives the list for the current glossary and packs now, on the caller's goroutine (the
// settings change handler, daemon start with packs saved, tests, the eval).
func (d *Daemon) refreshBoost() {
	pairs, gen := d.glossaryPairsGen()
	packs := d.codePacks()
	d.tbMu.Lock()
	d.tbSeenGen, d.tbGlKey, d.tbKeyOK = gen, boostKey(pairs), true
	d.tbCurKey = d.tbGlKey + "|" + strings.Join(packs, ",")
	key := d.tbCurKey
	d.tbMu.Unlock()
	d.deriveBoost(pairs, packs, key)
}

// boostTermsLen is the current derived list's size for /status (0 before the first derive).
func (d *Daemon) boostTermsLen() int {
	d.tbMu.Lock()
	defer d.tbMu.Unlock()
	return len(d.tbTerms)
}

// boostKey identifies what the boost list depends on: every active pair's meant and heard form. A sighting
// changes a pair's Seen and Sightings, never these, so it never changes the key.
func boostKey(pairs []glossary.Pair) string {
	lines := make([]string, len(pairs))
	for i, p := range pairs {
		lines[i] = p.Meant + "\x00" + p.Heard + "\x00" + p.Added.UTC().Format("20060102150405.000000000")
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// deriveBoost builds the term lines for one key and stores them, unless a newer key has been seen meanwhile.
func (d *Daemon) deriveBoost(pairs []glossary.Pair, packs []string, key string) {
	d.tbDerives.Add(1)
	terms := d.withPackTerms(d.boostTermsFor(pairs), packs)
	// Only the leading terms that fit the wire budget ever reach ox-stt; say how many did not (a count: the
	// terms are the user's glossary text).
	if n := (stt.Boost{Alpha: d.Cfg.STTBoostAlpha, Terms: terms}).Dropped(); n > 0 {
		d.log.Warn("stt boost: the list is over the wire budget; the oldest terms are not boosted", slog.Int("dropped", n), slog.Int("terms", len(terms)))
	}
	d.tbMu.Lock()
	if !d.tbHave || key == d.tbCurKey {
		d.tbHave, d.tbKey, d.tbTerms, d.tbPacks = true, key, terms, strings.Join(packs, ",")
	}
	d.tbBuilding = false
	d.tbMu.Unlock()
}

// boostTermsFor applies the common-word filter to every spoken form and every written form. The dictionaries
// are parsed on the first form that is not already in the verdict memo and dropped right after (the Russian one
// is ~100 MB of heap), so a derivation whose forms were all judged before loads nothing. A dictionary that
// cannot load means no boost list: boosting common words is the failure the filter exists to prevent.
func (d *Daemon) boostTermsFor(pairs []glossary.Pair) []string {
	if len(pairs) == 0 {
		return nil
	}
	var ck wordChecker
	failed := false
	held := false
	release := func() {
		if held {
			held = false
			d.vetMu.Unlock()
		}
	}
	defer release()
	common := func(form string) bool {
		d.tbVMu.Lock()
		v, ok := d.tbVerdicts[form]
		d.tbVMu.Unlock()
		if ok {
			return v
		}
		if failed {
			return true
		}
		if !held {
			d.vetMu.Lock()
			held = true
			d.tbVMu.Lock()
			v, ok = d.tbVerdicts[form]
			d.tbVMu.Unlock()
			if ok {
				release()
				return v
			}
		}
		if ck == nil {
			ck = newWordChecker()
		}
		d.tbChecks.Add(1)
		v = ck.Common(form)
		if ck.Err() != nil {
			failed = true
			d.log.Warn("stt boost: a word list did not load; no glossary terms are boosted", slog.Any("error", ck.Err()))
			return true
		}
		d.tbVMu.Lock()
		if d.tbVerdicts == nil {
			d.tbVerdicts = map[string]bool{}
		}
		d.tbVerdicts[form] = v
		d.tbVMu.Unlock()
		return v
	}
	terms := glossary.BoostTerms(pairs, common)
	if failed {
		return nil
	}
	if ck != nil {
		ck = nil
		release()
		go debug.FreeOSMemory()
	}
	return terms
}

// wordChecker is the dictionary heardIsVetted asks; newWordChecker is the seam a test swaps for a counting fake.
type wordChecker interface {
	Common(string) bool
	Err() error
}

var newWordChecker = func() wordChecker { return wordlists.New() }

// heardIsVetted reports whether a heard form filed by an agent may borrow the evidence of its meant form: a single
// word that the dictionary does not know as an ordinary word («давайте» is one). A phrase is not looked up. It
// shares the verdict memo with the boost list; the dictionary is parsed on the first form not judged before and
// dropped right after. A dictionary that cannot load means "not vetted": no borrowing without the check.
func (d *Daemon) heardIsVetted(heard string) bool {
	form := strings.TrimSpace(heard)
	if form == "" || len(strings.Fields(form)) != 1 {
		return false
	}
	d.tbVMu.Lock()
	v, ok := d.tbVerdicts[form]
	d.tbVMu.Unlock()
	if ok {
		return !v
	}
	d.vetMu.Lock()
	d.tbVMu.Lock()
	v, ok = d.tbVerdicts[form]
	d.tbVMu.Unlock()
	if !ok {
		ck := newWordChecker()
		v = ck.Common(form)
		if err := ck.Err(); err != nil {
			d.vetMu.Unlock()
			d.log.Warn("glossary: a word list did not load; the pair cannot borrow evidence", slog.Any("error", err))
			return false
		}
		go debug.FreeOSMemory()
		d.tbVMu.Lock()
		if d.tbVerdicts == nil {
			d.tbVerdicts = map[string]bool{}
		}
		d.tbVerdicts[form] = v
		d.tbVMu.Unlock()
	}
	d.vetMu.Unlock()
	return !v
}

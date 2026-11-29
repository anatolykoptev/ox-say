package meeting

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Grounding: a number or a date the model reports must occur in the chunk it was written from, or it is dropped.
// Only the writing of one number is forgiven (grouping spaces, leading zeros, the separator of a time); a date is
// one fact, a day and its month together, never two numbers found anywhere in the text.

const (
	groupDigits   = 3 // a thousands group after the first
	minDay        = 1
	maxDay        = 31
	minMonth      = 1
	maxMonth      = 12
	maxHour       = 23
	maxMinute     = 59
	minuteDigits  = 2
	maxHourDigits = 2
	yearDigits    = 4
	shortYear     = 2
	minYear       = 1900
	maxYear       = 2199
	century       = 2000
	maxFillers    = 2 // ordinal endings and "of the" the day and its month may be apart by
	numSeparators = ".,:/"
	clauseEnds    = ".!?;:\n" // a day and a month on two sides of one of these are two statements
)

var (
	digitRun    = regexp.MustCompile(`\d+`)
	groundToken = regexp.MustCompile(`\d+(?:[.,:/]\d+)*|\p{L}+`)
	separator   = regexp.MustCompile(`[.,:/]`)
	monthWords  = map[string]int{
		"january": 1, "jan": 1, "february": 2, "feb": 2, "march": 3, "mar": 3, "april": 4, "apr": 4, "may": 5,
		"june": 6, "jun": 6, "july": 7, "jul": 7, "august": 8, "aug": 8, "september": 9, "sep": 9, "sept": 9,
		"october": 10, "oct": 10, "november": 11, "nov": 11, "december": 12, "dec": 12,
		"май": 5, "мая": 5, "мае": 5, "маю": 5,
	}
	// monthStems are the Russian months that inflect on a stem (май does not and is spelled out above).
	monthStems = []struct {
		stem  string
		month int
	}{
		{"январ", 1}, {"феврал", 2}, {"март", 3}, {"апрел", 4}, {"июн", 6}, {"июл", 7}, {"август", 8},
		{"сентябр", 9}, {"октябр", 10}, {"ноябр", 11}, {"декабр", 12},
	}
	// timeBefore and timeAfter are the words that make two plain numbers one time: "в 9 30", "9 30 вечера".
	timeBefore = map[string]bool{"в": true, "во": true, "at": true, "by": true, "до": true, "с": true, "со": true,
		"к": true, "until": true, "till": true, "from": true, "около": true, "around": true}
	timeAfter = map[string]bool{"ч": true, "час": true, "часа": true, "часов": true, "h": true, "hrs": true,
		"hours": true, "am": true, "pm": true, "утра": true, "вечера": true, "дня": true, "ночи": true}
	// dayFillers sit between a day and its month: the ending of an ordinal and "of the".
	dayFillers = map[string]bool{"го": true, "й": true, "е": true, "rd": true, "th": true, "st": true, "nd": true,
		"of": true, "the": true, "числа": true}
)

// groundTok is one number or word of a text, in order.
type groundTok struct {
	start, end int
	alts       []string // a number's keys: any one of them grounds it
	day        int      // a plain integer 1..31, else 0
	year       int      // a plain four-digit year, else 0
	month      int      // a month word, else 0
	word       string   // a word's text
	filler     bool
	used       bool // taken into a date
	extra      []string
}

// spokenFacts is what a text says as comparable keys. A candidate (a model's line) must find `need` in a chunk's
// `have`; a chunk is read with every key it offers.
type spokenFacts struct {
	need [][]string // per fact, the keys any of which grounds it
	have []string   // every key the text offers
}

// parseFacts reads the numbers and dates of s. NFKC turns NBSP, thin and narrow spaces into plain ones.
func parseFacts(s string) spokenFacts {
	s = collapseGroups(strings.NewReplacer("ё", "е").Replace(strings.ToLower(norm.NFKC.String(s))))
	toks := tokenize(s)
	var f spokenFacts
	for i := range toks {
		if toks[i].month == 0 {
			continue
		}
		if keys, ok := bindDate(s, toks, i); ok {
			f.need = append(f.need, keys[len(keys)-1:])
			f.have = append(f.have, keys...)
		}
	}
	for i, t := range toks {
		if len(t.alts) == 0 {
			continue
		}
		f.have = append(f.have, t.alts...)
		f.have = append(f.have, t.extra...)
		if !t.used {
			f.need = append(f.need, t.alts)
		}
		if k := spacedTime(s, toks, i); k != "" {
			f.have = append(f.have, k)
		}
	}
	return f
}

func tokenize(s string) []groundTok {
	var toks []groundTok
	for _, loc := range groundToken.FindAllStringIndex(s, -1) {
		text := s[loc[0]:loc[1]]
		t := groundTok{start: loc[0], end: loc[1]}
		if text[0] >= '0' && text[0] <= '9' {
			t.alts, t.extra = numberKeys(text)
			if n, err := strconv.Atoi(text); err == nil {
				if n >= minDay && n <= maxDay {
					t.day = n
				}
				if len(text) == yearDigits && n >= minYear && n <= maxYear {
					t.year = n
				}
			}
		} else {
			t.word = text
			t.month = monthOf(text)
			t.filler = dayFillers[text]
		}
		toks = append(toks, t)
	}
	return toks
}

func monthOf(word string) int {
	if m, ok := monthWords[word]; ok {
		return m
	}
	for _, s := range monthStems {
		if strings.HasPrefix(word, s.stem) {
			return s.month
		}
	}
	return 0
}

// bindDate joins the month word at i with the unused day beside it, never across a clause end: the order of the
// month's language first (Russian "3 июня", the day before; English "June 3", the day after), else the other side.
// A year right after the date belongs to it. keys are the date's keys, the strictest last.
func bindDate(s string, toks []groundTok, i int) (keys []string, ok bool) {
	sides := [2]int{-1, 1}
	if toks[i].word != "" && toks[i].word[0] < utf8.RuneSelf { // Latin: "June 3" is the common order
		sides = [2]int{1, -1}
	}
	day := dayNear(s, toks, i, sides[0])
	if day < 0 {
		if day = dayNear(s, toks, i, sides[1]); day < 0 {
			return nil, false
		}
	}
	last := max(i, day)
	toks[day].used = true
	base := "d:" + strconv.Itoa(toks[day].day) + ":" + strconv.Itoa(toks[i].month)
	keys = []string{base}
	if last+1 < len(toks) && toks[last+1].year > 0 && !toks[last+1].used {
		toks[last+1].used = true
		keys = append(keys, base+":"+strconv.Itoa(toks[last+1].year))
	}
	return keys, true
}

// dayNear is the index of the unused day within maxFillers filler words of i in direction step, else -1. The text
// between the month and the day holds no clause end, and a day another month follows ("3 June 10 July") is that
// month's.
func dayNear(s string, toks []groundTok, i, step int) int {
	skipped := 0
	for k := i + step; k >= 0 && k < len(toks); k += step {
		if strings.ContainsAny(gapBetween(s, toks, k, k-step), clauseEnds) {
			return -1
		}
		if toks[k].day > 0 && !toks[k].used {
			if step > 0 && k+1 < len(toks) && toks[k+1].month > 0 && toks[i].word[0] < utf8.RuneSelf {
				return -1
			}
			return k
		}
		if !toks[k].filler || skipped >= maxFillers {
			return -1
		}
		skipped++
	}
	return -1
}

// gapBetween is the text between tokens a and b, in either order.
func gapBetween(s string, toks []groundTok, a, b int) string {
	if a > b {
		a, b = b, a
	}
	return s[toks[a].end:toks[b].start]
}

// spacedTime is the time key of "9 30": two numbers one plain space apart, an hour and two-digit minutes, with a
// time word next to them ("в 9 30", "9 30 вечера"). Two bare numbers ("rooms 3 14") are not a time.
func spacedTime(s string, toks []groundTok, i int) string {
	if i+1 >= len(toks) || s[toks[i].end:toks[i+1].start] != " " {
		return ""
	}
	before := i > 0 && timeBefore[toks[i-1].word] && !strings.ContainsAny(gapBetween(s, toks, i-1, i), clauseEnds)
	after := i+2 < len(toks) && timeAfter[toks[i+2].word] && !strings.ContainsAny(gapBetween(s, toks, i+1, i+2), clauseEnds)
	if !before && !after {
		return ""
	}
	return timeKey(s[toks[i].start:toks[i].end], s[toks[i+1].start:toks[i+1].end])
}

// timeKey is "t:H:MM" when h and m read as an hour and minutes, else "".
func timeKey(h, m string) string {
	hour, errH := strconv.Atoi(h)
	minute, errM := strconv.Atoi(m)
	if errH != nil || errM != nil || len(h) > maxHourDigits || len(m) != minuteDigits || hour > maxHour || minute > maxMinute {
		return ""
	}
	return "t:" + strconv.Itoa(hour) + ":" + m
}

// numberKeys is the keys one digit run with separators offers: the number itself without leading zeros on its
// integer part; a time ("9:30", "9.30"); a numeric date ("3.6", "03.06.2026"), whose extra key is its day and month
// alone. alts ground the number; extra only widens what a chunk offers.
func numberKeys(text string) (alts, extra []string) {
	parts := separator.Split(text, -1)
	seps := separator.FindAllString(text, -1)
	key := trimZeros(parts[0])
	for i, sep := range seps {
		key += sep + parts[i+1]
	}
	alts = []string{"n:" + key}
	if len(parts) < 2 {
		return alts, nil
	}
	if len(parts) == 2 && (seps[0] == ":" || seps[0] == ".") {
		if k := timeKey(parts[0], parts[1]); k != "" {
			alts = append(alts, k)
		}
	}
	if date := numericDate(parts, seps); len(date) > 0 {
		alts = append(alts, date[len(date)-1])
		extra = date[:len(date)-1]
	}
	return alts, extra
}

// numericDate is the keys of "d.m", "d.m.yyyy" or "d/m/yy", the strictest last; nil when it is not a date.
func numericDate(parts, seps []string) []string {
	if len(parts) > 3 {
		return nil
	}
	for _, sep := range seps {
		if sep != "." && sep != "/" {
			return nil
		}
	}
	day, errD := strconv.Atoi(parts[0])
	month, errM := strconv.Atoi(parts[1])
	if errD != nil || errM != nil || day < minDay || day > maxDay || month < minMonth || month > maxMonth {
		return nil
	}
	base := "d:" + strconv.Itoa(day) + ":" + strconv.Itoa(month)
	if len(parts) == 2 {
		return []string{base}
	}
	year, err := strconv.Atoi(parts[2])
	switch {
	case err != nil:
		return nil
	case len(parts[2]) == yearDigits:
		return []string{base, base + ":" + strconv.Itoa(year)}
	case len(parts[2]) == shortYear:
		return []string{base, base + ":" + strconv.Itoa(century+year)}
	}
	return nil
}

func trimZeros(digits string) string {
	if t := strings.TrimLeft(digits, "0"); t != "" {
		return t
	}
	return "0"
}

// collapseGroups removes the spaces inside a thousands-grouped number: a group of one to three digits followed by
// groups of exactly three ("120 000", "1 200 000"). Other digit runs stay apart, so "3 14" is not "314".
func collapseGroups(s string) string {
	runs := digitRun.FindAllStringIndex(s, -1)
	var b strings.Builder
	pos := 0
	for i := 0; i+1 < len(runs); i++ {
		a, n := runs[i], runs[i+1]
		startsLikeGroup := a[1]-a[0] <= groupDigits && (a[0] == 0 || !strings.ContainsRune(numSeparators, rune(s[a[0]-1])))
		if startsLikeGroup && s[a[1]:n[0]] == " " && n[1]-n[0] == groupDigits {
			b.WriteString(s[pos:a[1]])
			pos = n[0]
		}
	}
	b.WriteString(s[pos:])
	return b.String()
}

// groundNumbers keeps only the lines whose numbers and dates all occur in the chunk. A line with none is kept.
func groundNumbers(lines []string, idx textIndex) []string {
	var out []string
	for _, line := range lines {
		if grounded(line, idx) {
			out = append(out, line)
		}
	}
	return out
}

// groundWhen keeps a date or time only when the chunk says it.
func groundWhen(when string, idx textIndex) string {
	if !grounded(when, idx) {
		return ""
	}
	return when
}

func grounded(s string, idx textIndex) bool {
	for _, keys := range parseFacts(s).need {
		found := false
		for _, k := range keys {
			found = found || idx.facts[k]
		}
		if !found {
			return false
		}
	}
	return true
}

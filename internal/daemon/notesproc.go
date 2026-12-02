package daemon

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// parsePSTime reads ps's cumulative CPU time: [[DD-]HH:]MM:SS[.cc].
func parsePSTime(text string) (time.Duration, error) {
	text = strings.TrimSpace(text)
	var days int
	if d, rest, ok := strings.Cut(text, "-"); ok {
		n, err := strconv.Atoi(d)
		if err != nil {
			return 0, fmt.Errorf("unparseable cpu time %q", text)
		}
		days, text = n, rest
	}
	parts := strings.Split(text, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, fmt.Errorf("unparseable cpu time %q", text)
	}
	total := time.Duration(days) * 24 * time.Hour
	for i, p := range parts[:len(parts)-1] {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("unparseable cpu time %q", text)
		}
		unit := time.Minute
		if len(parts) == 3 && i == 0 {
			unit = time.Hour
		}
		total += time.Duration(n) * unit
	}
	sec, err := strconv.ParseFloat(parts[len(parts)-1], 64)
	if err != nil || sec < 0 {
		return 0, fmt.Errorf("unparseable cpu time %q", text)
	}
	return total + time.Duration(sec*float64(time.Second)), nil
}

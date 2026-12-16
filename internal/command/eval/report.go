package eval

import (
	"fmt"
	"io"
	"slices"
	"text/tabwriter"
	"time"
)

// Row is one case's outcome.
type Row struct {
	ID    string
	Fails []string // why the matcher failed; empty is a pass
	Err   error    // the call itself failed
	Res   Result
}

// Pass reports whether the case passed.
func (r Row) Pass() bool { return r.Err == nil && len(r.Fails) == 0 }

func ms(d time.Duration) string { return fmt.Sprintf("%d", d.Milliseconds()) }

func tokens(n int) string {
	if n < 0 {
		return "-"
	}
	return fmt.Sprint(n)
}

// Print writes the result table, the reason and reply of every failure, and the summary.
func Print(w io.Writer, rows []Row) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "case\tresult\tfirst-line ms\ttotal ms\tprompt tok\tout tok\tretries")
	passed := 0
	var firsts, totals []time.Duration
	for _, r := range rows {
		verdict := "PASS"
		switch {
		case r.Err != nil:
			verdict = "ERROR"
		case !r.Pass():
			verdict = "FAIL"
		}
		if r.Pass() {
			passed++
		}
		if r.Err == nil {
			firsts, totals = append(firsts, r.Res.FirstLine), append(totals, r.Res.Total)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%d\n", r.ID, verdict, ms(r.Res.FirstLine), ms(r.Res.Total), tokens(r.Res.PromptTokens), tokens(r.Res.CompletionTokens), r.Res.Retries)
	}
	_ = tw.Flush()
	for _, r := range rows {
		if r.Pass() {
			continue
		}
		fmt.Fprintf(w, "\n%s:\n", r.ID)
		if r.Err != nil {
			fmt.Fprintf(w, "  error: %v\n", r.Err)
			continue
		}
		for _, f := range r.Fails {
			fmt.Fprintf(w, "  - %s\n", f)
		}
		fmt.Fprintf(w, "  reply:\n    %q\n", r.Res.Text)
	}
	fmt.Fprintf(w, "\n%d/%d passed; median first-line %s ms, median total %s ms\n", passed, len(rows), ms(median(firsts)), ms(median(totals)))
}

func median(d []time.Duration) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := slices.Clone(d)
	slices.Sort(s)
	return s[len(s)/2]
}

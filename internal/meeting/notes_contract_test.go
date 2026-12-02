package meeting

import (
	"context"
	"errors"
	"testing"
)

// An unenforced schema is a failed chunk, not malformed JSON worth a second
// identical call: the Composer takes ErrTruncated's no-retry path and the
// generic failure path marks the piece lost.
func TestComposeCountsAnUnenforcedSchemaAsAFailedChunk(t *testing.T) {
	f := &fakeChat{errs: []error{ErrUnenforcedSchema}}
	_, err := Composer{NoGlean: true, Chat: f}.Compose(context.Background(), "[0:01] Me: hello there everyone\n", Labels{}, "en")
	if !errors.Is(err, ErrNoNotes) {
		t.Fatalf("err = %v, want ErrNoNotes", err)
	}
	if len(f.reqs) != 1 {
		t.Fatalf("requests = %d, want one: an unenforced schema must not be retried as malformed JSON", len(f.reqs))
	}
	f = &fakeChat{errs: []error{ErrUnenforcedSchema}}
	restarts := 1
	parts, lost, err := Composer{NoGlean: true, Chat: f}.summarise(context.Background(), Labels{}, "en", 0, 1,
		"[0:01] Me: hello there everyone\n", &restarts, 0)
	if err != nil || len(parts) != 0 || !lost {
		t.Fatalf("summarise = %d parts, lost %v, err %v; want the piece lost", len(parts), lost, err)
	}
}

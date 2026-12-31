package client

import (
	"strings"
	"testing"
)

// The not-found error for a key lookup must name the key's shape — an shk_
// id verbatim, key text as type and length — never the text itself: the
// lookup string can be the full public key.
func TestDescribeKeyLookup(t *testing.T) {
	if got := describeKeyLookup("shk_123"); got != "id shk_123" {
		t.Fatalf("shk id = %q, want it verbatim", got)
	}
	got := describeKeyLookup("ssh-ed25519 AAAAverylongmaterial deploy@host")
	if strings.Contains(got, "AAAAverylongmaterial") {
		t.Fatalf("description echoes the key text: %q", got)
	}
	if !strings.Contains(got, "ssh-ed25519") || !strings.Contains(got, "chars") {
		t.Fatalf("description = %q, want a type-and-length shape", got)
	}
	if got := describeKeyLookup("junk"); !strings.Contains(got, "chars") {
		t.Fatalf("bare text = %q, want a length-only shape", got)
	}
}

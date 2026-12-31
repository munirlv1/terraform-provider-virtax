package provider

import (
	"strings"
	"testing"

	"github.com/munirlv1/terraform-provider-virtax/internal/client"
)

// The parsers sit on the boundary between configuration text and API calls:
// a fuzz run checks they never panic and keep their invariants for arbitrary
// input — parse then format round-trips a port, and every accepted port is
// in range.

func FuzzParsePort(f *testing.F) {
	f.Add("1")
	f.Add("65535")
	f.Add("0")
	f.Add("65536")
	f.Add("-1")
	f.Add("80")
	f.Add("")
	f.Add("80-90")
	f.Add("0x50")
	f.Add(" 80")
	f.Add("99999999999999999999")
	f.Fuzz(func(t *testing.T, s string) {
		p, err := parsePort(s)
		if err != nil {
			return
		}
		if p == 0 || p > 65535 {
			t.Errorf("parsePort(%q) accepted out-of-range %d", s, p)
		}
		// Round-trip through formatting lands on the canonical spelling:
		// "01" parses to 1 and formats to "1" — the same port.
		if got := formatPortOrRange(client.PortOrRange{Port: p}); got != s {
			back, err := parsePort(got)
			if err != nil || back != p {
				t.Errorf("parsePort(%q) = %d, formatted %q does not parse back to %d (err %v)", s, p, got, p, err)
			}
		}
	})
}

func FuzzParsePortOrRange(f *testing.F) {
	f.Add("80")
	f.Add("80-90")
	f.Add("-")
	f.Add("80-")
	f.Add("-90")
	f.Add("0-65535")
	f.Add("65535-65536")
	f.Add("90-80")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		pr, err := parsePortOrRange(s)
		if err != nil {
			return
		}
		if pr.IsSpan {
			if pr.From == 0 || pr.To == 0 || pr.From > 65535 || pr.To > 65535 {
				t.Errorf("parsePortOrRange(%q) accepted out-of-range span %d-%d", s, pr.From, pr.To)
			}
		} else if pr.Port == 0 || pr.Port > 65535 {
			t.Errorf("parsePortOrRange(%q) accepted out-of-range port %d", s, pr.Port)
		}
		// The formatted form is canonical (leading zeros collapse); it must
		// parse back to the same port or span.
		if got := formatPortOrRange(pr); got != s {
			back, err := parsePortOrRange(got)
			if err != nil || back.Port != pr.Port || back.From != pr.From || back.To != pr.To || back.IsSpan != pr.IsSpan {
				t.Errorf("parsePortOrRange(%q) = %+v, formatted %q does not parse back (err %v)", s, pr, got, err)
			}
		}
	})
}

// parseSecretRef must always return both a non-empty store and name or an
// error: a ref it accepts with an empty half would read or write secrets
// outside every store.
func FuzzParseSecretRef(f *testing.F) {
	f.Add("store/name")
	f.Add("/name")
	f.Add("store/")
	f.Add("/")
	f.Add("")
	f.Add("a/b/c")
	f.Add("store/")
	f.Add(strings.Repeat("x", 300) + "/n")
	f.Fuzz(func(t *testing.T, s string) {
		ref, err := parseSecretRef(s)
		if err != nil {
			return
		}
		if ref.Store == "" || ref.Name == "" {
			t.Errorf("parseSecretRef(%q) accepted store=%q name=%q", s, ref.Store, ref.Name)
		}
		if joined := ref.Store + "/" + ref.Name; joined != s {
			t.Errorf("parseSecretRef(%q) split into %q + %q, which does not rejoin", s, ref.Store, ref.Name)
		}
	})
}

// importTargetOf decides id-vs-name import for arbitrary strings: anything
// that is not exactly prefix + 20 hex is a name, and names never lose
// characters on the way through.
func FuzzImportTargetOf(f *testing.F) {
	f.Add("mch_00000000000000000000")
	f.Add("mch_0000000000000000000g")
	f.Add("web")
	f.Add("mch_")
	f.Add("MCH_00000000000000000000")
	f.Add("dsk_00000000000000000000")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		kind := "machine"
		got := importTargetOf(kind, s)
		if got == importAsID {
			suffix := strings.TrimPrefix(s, idPrefixes[kind])
			if suffix == s || len(suffix) != 20 || !isHexString(suffix) {
				t.Errorf("importTargetOf(machine, %q) = importAsID, but the suffix %q is not prefix + 20 hex", s, suffix)
			}
		}
	})
}

package provider

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestLookupMatching(t *testing.T) {
	if _, err := lookupMatching(types.StringNull(), types.StringNull()); err == nil {
		t.Fatal("expected an error when neither id nor name is set")
	}
	if _, err := lookupMatching(types.StringValue("mch_1"), types.StringValue("web")); err == nil {
		t.Fatal("expected an error when both id and name are set")
	}
	if m, err := lookupMatching(types.StringValue("mch_1"), types.StringNull()); err != nil || m != nil {
		t.Fatalf("id lookup = %v, %v; want nil, nil", m, err)
	}
	m, err := lookupMatching(types.StringNull(), types.StringValue("web"))
	if err != nil || m == nil || m.Name != "web" {
		t.Fatalf("name lookup = %v, %v; want name web", m, err)
	}
}

func TestOneMatch(t *testing.T) {
	type item struct{ id, name string }
	idOf := func(v item) string { return v.id }
	nameOf := func(v item) string { return v.name }
	if _, err := oneMatch([]item{}, "machine", `name "web"`, idOf, nameOf); err == nil || !strings.Contains(err.Error(), "no machine") {
		t.Fatalf("empty list error = %v", err)
	}
	got, err := oneMatch([]item{{"mch_1", "web"}}, "machine", `name "web"`, idOf, nameOf)
	if err != nil || got.id != "mch_1" {
		t.Fatalf("one match = %+v, %v", got, err)
	}
	if _, err := oneMatch([]item{{"mch_1", "web"}, {"mch_2", "web"}}, "machine", `name "web"`, idOf, nameOf); err == nil || !strings.Contains(err.Error(), "use id") {
		t.Fatalf("duplicate match error = %v", err)
	}
}

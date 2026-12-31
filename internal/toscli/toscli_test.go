package toscli

import (
	"slices"
	"strings"
	"testing"
)

// The allowlist is the security boundary: every entry must stay a
// read-only query, and nothing free-form may reach argv.
func TestAllowlistIsReadOnly(t *testing.T) {
	for _, c := range allow {
		for _, arg := range c.Args {
			switch arg {
			case "format", "delete", "create", "remove", "clear", "poweroff",
				"reboot", "disable", "enable", "trim", "defrag", "benchmark",
				"erase", "mount", "unmount", "logout", "login":
				t.Errorf("allowlist entry %q carries mutating arg %q", c.Key, arg)
			}
		}
		if strings.HasPrefix(strings.Join(c.Args, " "), "-") {
			t.Errorf("allowlist entry %q starts with a flag", c.Key)
		}
	}
}

func TestLookupAndKeys(t *testing.T) {
	if _, ok := Lookup("disk list"); !ok {
		t.Fatal("disk list must be allowlisted")
	}
	if _, ok := Lookup("disk format"); ok {
		t.Fatal("disk format must not be allowlisted")
	}
	if _, ok := Lookup(""); ok {
		t.Fatal("empty key must not resolve")
	}
	keys := Keys()
	if len(keys) == 0 || !slices.Contains(keys, "volume list") {
		t.Fatalf("Keys() incomplete: %v", keys)
	}
}

func TestFilterInstalledApps(t *testing.T) {
	raw := []byte(`[
		{"id":"a","name":"A","status":"running"},
		{"id":"b","name":"B","status":"stopped"},
		{"id":"c","name":"C","status":"not installed"},
		{"id":"d","name":"D"}
	]`)
	out, err := filterInstalledApps(raw)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, `"C"`) || strings.Contains(s, "not installed") {
		t.Fatalf("catalog entry leaked: %s", s)
	}
	for _, want := range []string{`"A"`, `"B"`, `"D"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %s in %s", want, s)
		}
	}
	// unexpected shape passes through untouched
	passthrough, err := filterInstalledApps([]byte(`{"weird":true}`))
	if err != nil || string(passthrough) != `{"weird":true}` {
		t.Fatalf("non-array passthrough broken: %s %v", passthrough, err)
	}
}

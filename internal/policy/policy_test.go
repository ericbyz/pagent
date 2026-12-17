package policy

import "testing"

func TestBalancedPreset(t *testing.T) {
	e := New(Balanced, nil, nil)

	cases := map[string]Decision{
		"read":  Allow,
		"ls":    Allow,
		"grep":  Allow,
		"find":  Allow,
		"bash":  Confirm,
		"write": Confirm,
		"edit":  Confirm,
	}
	for tool, want := range cases {
		if got := e.Decide(tool, nil).Decision; got != want {
			t.Errorf("Decide(%q) = %v, want %v", tool, got, want)
		}
	}
}

func TestReadOnlyPresetDeniesMutatingTools(t *testing.T) {
	e := New(ReadOnly, nil, nil)
	if got := e.Decide("bash", nil).Decision; got != Deny {
		t.Errorf("Decide(bash) = %v, want deny", got)
	}
	if got := e.Decide("read", nil).Decision; got != Allow {
		t.Errorf("Decide(read) = %v, want allow", got)
	}
}

func TestModeMatrix(t *testing.T) {
	for _, mode := range []Preset{Full, Balanced, ReadOnly} {
		e := New(mode, []string{"edit", "blocked"}, []string{"blocked"})
		for _, name := range readTools {
			if e.Decide(name, nil).Decision != Allow {
				t.Errorf("%s blocked %s", mode, name)
			}
		}
		for _, name := range []string{"write", "bash", "pagent_fs_remove", "pagent_fs_write", "pagent_fs_read_extra", "pagent_tos_update", "unknown", "edit", "blocked"} {
			want := Confirm
			if mode == Full || name == "edit" {
				want = Allow
			}
			if mode == ReadOnly || name == "blocked" {
				want = Deny
			}
			if got := e.Decide(name, map[string]any{"command": "ls"}).Decision; got != want {
				t.Errorf("%s %s: got %s, want %s", mode, name, got, want)
			}
		}
	}
}

func TestUnknownPresetFallsBackToBalanced(t *testing.T) {
	e := New("yolo", nil, nil)
	if e.Preset() != Balanced {
		t.Errorf("Preset() = %v, want balanced fallback", e.Preset())
	}
}

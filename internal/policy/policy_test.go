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

func TestFullPresetAutoConfirmsWrites(t *testing.T) {
	// auto mode: reads run free, writes and deletions ask once
	e := New(Full, nil, []string{"bash"})
	if got := e.Decide("write", nil).Decision; got != Confirm {
		t.Errorf("Decide(write) = %v, want confirm", got)
	}
	if got := e.Decide("pagent_fs_remove", nil).Decision; got != Confirm {
		t.Errorf("Decide(pagent_fs_remove) = %v, want confirm", got)
	}
	if got := e.Decide("pagent_fs_read", nil).Decision; got != Allow {
		t.Errorf("Decide(pagent_fs_read) = %v, want allow", got)
	}
	if got := e.Decide("bash", nil).Decision; got != Deny {
		t.Errorf("Decide(bash) = %v, want deny (deny list wins)", got)
	}
}

func TestAllowListOverridesPreset(t *testing.T) {
	e := New(ReadOnly, []string{"pagent_host_info"}, nil)
	if got := e.Decide("pagent_host_info", nil).Decision; got != Allow {
		t.Errorf("Decide(pagent_host_info) = %v, want allow via overrides", got)
	}
}

func TestUnknownPresetFallsBackToBalanced(t *testing.T) {
	e := New("yolo", nil, nil)
	if e.Preset() != Balanced {
		t.Errorf("Preset() = %v, want balanced fallback", e.Preset())
	}
}

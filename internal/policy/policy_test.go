package policy

import (
	"testing"

	"github.com/ericbyz/pagent/internal/authz"
)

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

// Policy v2 (P1-8): parameter rules with command classes and path scopes.
// The headline scenario: under balanced, `ls` inside an allowed tree runs
// without confirmation while `rm -rf` needs the user — same generic
// tool, different command class.
func TestV2CommandClassRules(t *testing.T) {
	rules := []Rule{
		{Tool: "bash", CmdClass: "read", Decision: Allow, Reason: "read-only shell"},
		{Tool: "bash", CmdClass: "write", Decision: Deny, Reason: "no destructive shell"},
	}
	e := NewV2(Balanced, nil, nil, rules, nil)
	if v := e.Decide("bash", map[string]any{"command": "ls -la /Volume1/docs"}); v.Decision != Allow {
		t.Fatalf("ls: %+v", v)
	}
	if v := e.Decide("bash", map[string]any{"command": "rm -rf /Volume1/docs"}); v.Decision != Deny {
		t.Fatalf("rm -rf: %+v", v)
	}
	// redirect flips read to write
	if v := e.Decide("bash", map[string]any{"command": "cat a.txt > /etc/override"}); v.Decision != Deny {
		t.Fatalf("redirect: %+v", v)
	}
	// unknown command: fail-closed (not read)
	if v := e.Decide("bash", map[string]any{"command": "fancytool --do-things"}); v.Decision != Confirm {
		t.Fatalf("unknown cmd: %+v", v)
	}
}

func TestV2PathPrefixRules(t *testing.T) {
	rules := []Rule{
		{Tool: "pagent_fs_write", PathPrefix: "/Volume1/public/", Decision: Allow},
		{Tool: "pagent_fs_write", PathPrefix: "/Volume1/", Decision: Confirm},
	}
	e := NewV2(Balanced, nil, nil, rules, nil)
	if v := e.Decide("pagent_fs_write", map[string]any{"path": "/Volume1/public/你好.txt"}); v.Decision != Allow {
		t.Fatalf("public write: %+v", v)
	}
	if v := e.Decide("pagent_fs_write", map[string]any{"path": "/Volume1/private/x.txt"}); v.Decision != Confirm {
		t.Fatalf("private write: %+v", v)
	}
	// longest prefix wins comes from rule order: first match wins here
	if v := e.Decide("pagent_fs_write", map[string]any{"path": "/etc/passwd"}); v.Decision != Confirm {
		t.Fatalf("outside rules: %+v", v)
	}
}

// scoped grants: an earlier confirmation can re-allow matching calls
// before rules and presets.
func TestV2GrantsMatch(t *testing.T) {
	grants := authz.NewGrants()
	grants.Add(authz.Grant{Tool: "pagent_fs_write", PathPrefix: "/Volume1/public/", Scope: authz.GrantSession})
	e := NewV2(Balanced, nil, nil, nil, grants)
	in := map[string]any{"path": "/Volume1/public/x.bin"}
	if v := e.Decide("pagent_fs_write", in); v.Decision != Allow || v.Reason == "" {
		t.Fatalf("grant match: %+v", v)
	}
	// a different path is not covered → balanced confirm again
	if v := e.Decide("pagent_fs_write", map[string]any{"path": "/Volume1/private/x.bin"}); v.Decision != Confirm {
		t.Fatalf("outside grant: %+v", v)
	}
	// hard deny still outranks grants
	e2 := NewV2(Balanced, nil, []string{"pagent_fs_write"}, nil, grants)
	if v := e2.Decide("pagent_fs_write", in); v.Decision != Deny {
		t.Fatalf("deny must outrank grants: %+v", v)
	}
}

func TestClassifyCommand(t *testing.T) {
	cases := map[string]authz.CmdClass{
		"ls -la":                  authz.CmdRead,
		"grep -r error /var/log":  authz.CmdRead,
		"cat a | grep b | wc -l":  authz.CmdRead,
		"rm -rf /tmp/x":           authz.CmdWrite,
		"ls > out.txt":            authz.CmdWrite,
		"systemctl restart nginx": authz.CmdWrite,
		"fancytool --stuff":       authz.CmdExec,
		"":                        authz.CmdUnknown,
		"FOO=bar ls -la":          authz.CmdRead,
	}
	for cmd, want := range cases {
		if got := authz.ClassifyCommand(cmd); got != want {
			t.Errorf("ClassifyCommand(%q) = %s, want %s", cmd, got, want)
		}
	}
}

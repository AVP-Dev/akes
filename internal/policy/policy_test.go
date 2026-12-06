package policy

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCanonicalizePathMissingTail(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "a", "b", "newdir")
	got, err := CanonicalizePath(target, PathMayCreate)
	if err != nil {
		t.Fatalf("CanonicalizePath: %v", err)
	}
	want := filepath.Join(evalPath(t, root), "a", "b", "newdir")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestCanonicalizePathSymlinkEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	got, err := CanonicalizePath(filepath.Join(link, "child", "file.txt"), PathMayCreate)
	if err != nil {
		t.Fatalf("CanonicalizePath: %v", err)
	}
	want := filepath.Join(evalPath(t, outside), "child", "file.txt")
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func evalPath(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatalf("eval %s: %v", p, err)
	}
	return r
}

func TestEvaluatorModesAndImpacts(t *testing.T) {
	root := evalPath(t, t.TempDir())
	cfg := Config{Mode: "autonomous", TrustedRoots: []string{root}}
	ev := NewEvaluator(cfg)

	inside := filepath.Join(root, "project", "file.txt")
	if err := os.MkdirAll(filepath.Dir(inside), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inside, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		mode    Mode
		impact  Impact
		path    string
		allowed bool
		code    DecisionCode
	}{
		{"inspect inside autonomous", ModeAutonomous, ImpactInspect, inside, true, CodeAllowed},
		{"additive inside autonomous", ModeAutonomous, ImpactAdditive, filepath.Join(root, "project", "new"), true, CodeAllowed},
		{"modify inside autonomous", ModeAutonomous, ImpactModify, inside, true, CodeAllowed},
		{"destructive inside autonomous needs approval", ModeAutonomous, ImpactDestructive, inside, false, CodeNeedsApproval},
		{"modify inside safe denied", ModeSafe, ImpactModify, inside, false, CodeDeniedMode},
		{"inspect inside safe allowed", ModeSafe, ImpactInspect, inside, true, CodeAllowed},
		{"outside trusted inspect allowed in autonomous (read-only)", ModeAutonomous, ImpactInspect, filepath.Join(evalPath(t, t.TempDir()), "x"), true, CodeAllowed},
		{"outside trusted inspect allowed in safe mode (read-only)", ModeSafe, ImpactInspect, filepath.Join(evalPath(t, t.TempDir()), "x"), true, CodeAllowed},
		{"outside trusted additive needs grant", ModeAutonomous, ImpactAdditive, filepath.Join(evalPath(t, t.TempDir()), "x"), false, CodeNeedsGrant},
		{"outside trusted modify unrestricted needs grant", ModeUnrestricted, ImpactModify, filepath.Join(evalPath(t, t.TempDir()), "x"), false, CodeNeedsGrant},
		{"outside trusted destructive needs grant", ModeAutonomous, ImpactDestructive, filepath.Join(evalPath(t, t.TempDir()), "x"), false, CodeNeedsGrant},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := ev.EvaluatePath(Request{Mode: tc.mode, Impact: tc.impact, Operation: "test", Path: tc.path, PathKind: PathMayCreate})
			if d.Allowed != tc.allowed || d.Code != tc.code {
				t.Fatalf("decision=%+v", d)
			}
		})
	}
}

func TestHardDenySystemPaths(t *testing.T) {
	cfg := Config{Mode: "unrestricted", TrustedRoots: []string{"/"}}
	ev := NewEvaluator(cfg)
	paths := []string{"/etc/passwd", "/bin/sh"}
	if runtime.GOOS == "darwin" {
		paths = []string{"/etc/passwd", "/bin/sh"}
	}
	for _, p := range paths {
		d := ev.EvaluatePath(Request{Mode: ModeUnrestricted, Impact: ImpactInspect, Operation: "read", Path: p, PathKind: PathAny})
		if d.Allowed || d.Code != CodeDeniedHard {
			t.Fatalf("path %s should be hard denied: %+v", p, d)
		}
	}
}

func TestHardDenyEvenWhenTrusted(t *testing.T) {
	ev := NewEvaluator(Config{Mode: "unrestricted", TrustedRoots: []string{"/"}})
	d := ev.EvaluatePath(Request{Mode: ModeUnrestricted, Impact: ImpactDestructive, Operation: "rm", Path: "/etc/hosts", PathKind: PathAny})
	if d.Allowed || d.Code != CodeDeniedHard {
		t.Fatalf("expected hard deny, got %+v", d)
	}
}

func TestDeniedRoots(t *testing.T) {
	root := evalPath(t, t.TempDir())
	denied := filepath.Join(root, "secrets")
	if err := os.MkdirAll(denied, 0o755); err != nil {
		t.Fatal(err)
	}
	ev := NewEvaluator(Config{Mode: "autonomous", TrustedRoots: []string{root}, DeniedRoots: []string{denied}})
	d := ev.EvaluatePath(Request{Mode: ModeAutonomous, Impact: ImpactInspect, Operation: "ls", Path: filepath.Join(denied, "x.txt"), PathKind: PathMayCreate})
	if d.Allowed || d.Code != CodeDeniedRoot {
		t.Fatalf("expected denied root, got %+v", d)
	}
}

func TestImpactAllows(t *testing.T) {
	if !impactAllows(ImpactModify, ImpactAdditive) {
		t.Fatal("modify should allow additive")
	}
	if impactAllows(ImpactAdditive, ImpactModify) {
		t.Fatal("additive should not allow modify")
	}
}

func TestFormatDenial(t *testing.T) {
	d := Decision{Allowed: false, Code: CodeNeedsGrant, Mode: ModeAutonomous, Impact: ImpactAdditive, CanonicalPath: "/tmp/x", Rule: "roots.trusted.outside", Reason: "path is outside trusted_roots/workspace roots", RequiredAction: "request explicit approval and a one-shot ADDITIVE grant for /tmp/x"}
	msg := FormatDenial(d)
	for _, want := range []string{"ACCESS_DENIED", "mode=autonomous", "impact=additive", "/tmp/x", "one-shot ADDITIVE grant"} {
		if !contains(msg, want) {
			t.Fatalf("missing %q in %q", want, msg)
		}
	}
}

func contains(s, sub string) bool { return indexString(s, sub) >= 0 }
func indexString(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestServiceUsesGrantStore(t *testing.T) {
	root := evalPath(t, t.TempDir())
	svc := NewService(Config{Mode: "autonomous", TrustedRoots: []string{root}}, nil)
	outside := filepath.Join(evalPath(t, t.TempDir()), "f")
	d := svc.EvaluatePath(context.Background(), Request{Mode: ModeAutonomous, Impact: ImpactAdditive, Operation: "mkdir", Path: outside, PathKind: PathMayCreate, UserID: "u1"})
	if d.Allowed {
		t.Fatalf("expected denied, got %+v", d)
	}
	_ = svc
}

func TestDiscoverOverrideWithinAllowedRoot(t *testing.T) {
	root := evalPath(t, t.TempDir())
	akesDir := filepath.Join(root, ".akes")
	if err := os.MkdirAll(akesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(akesDir, "policy.yaml"), []byte("mode: safe\ntrusted_roots:\n  - "+root+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ov, path, ok := DiscoverOverride([]string{filepath.Join(root, "subdir")}, []string{root})
	if !ok {
		t.Fatalf("expected override")
	}
	if ov.Mode == nil || *ov.Mode != "safe" {
		t.Fatalf("unexpected override: %+v path=%s", ov, path)
	}

	// Outside allowed root should not be accepted.
	other := evalPath(t, t.TempDir())
	otherAkes := filepath.Join(other, ".akes")
	_ = os.MkdirAll(otherAkes, 0o755)
	_ = os.WriteFile(filepath.Join(otherAkes, "policy.yaml"), []byte("mode: unrestricted\n"), 0o644)
	_, _, ok = DiscoverOverride([]string{other}, []string{root})
	if ok {
		t.Fatalf("override outside allowed root must not be accepted")
	}
}

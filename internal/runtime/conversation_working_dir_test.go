package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConversationWorkingDirRel(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"", ""},
		{".", ""},
		{"frontend", "frontend"},
		{"frontend/packages/api", "frontend/packages/api"},
		{"/abs", ""},
		{"../x", ""},
		{`a\b`, ""},
		{"a/../b", ""},
	} {
		if got := ConversationWorkingDirRel(tc.in); got != tc.want {
			t.Fatalf("%q = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolveConversationWorkingDir(t *testing.T) {
	base := t.TempDir()
	checkout := filepath.Join(base, "frontend")
	if err := os.MkdirAll(filepath.Join(checkout, "existing"), 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := ResolveConversationWorkingDir(base, "frontend/existing")
	if err != nil || got != filepath.Join(checkout, "existing") {
		t.Fatalf("existing subfolder: got %q err=%v", got, err)
	}

	missingSub := filepath.Join(checkout, "packages", "api")
	got, err = ResolveConversationWorkingDir(base, "frontend/packages/api")
	if err != nil || got != missingSub {
		t.Fatalf("mkdir subfolder: got %q err=%v", got, err)
	}
	if st, err := os.Stat(missingSub); err != nil || !st.IsDir() {
		t.Fatalf("expected MkdirAll for missing subfolder: %v", err)
	}

	got, err = ResolveConversationWorkingDir(base, "frontend")
	if err != nil || got != checkout {
		t.Fatalf("checkout only: got %q err=%v", got, err)
	}

	got, err = ResolveConversationWorkingDir(base, "missing-repo/src")
	if got != base || err == nil || !strings.Contains(err.Error(), "missing under the workspace") {
		t.Fatalf("missing checkout fallback: got %q err=%v", got, err)
	}

	got, err = ResolveConversationWorkingDir("", "frontend")
	if got != "" || err == nil {
		t.Fatalf("empty base must fail: got %q err=%v", got, err)
	}

	filePath := filepath.Join(checkout, "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = ResolveConversationWorkingDir(base, "frontend/not-a-dir")
	if got != "" || err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file path must fail: got %q err=%v", got, err)
	}
}

package runtime

import "testing"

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

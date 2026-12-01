package domain

import "testing"

func TestIsAgentCLIKindMatchesCaseInsensitivelyAfterTrim(t *testing.T) {
	cases := map[string]bool{
		"opencode":    true,
		"  Cursor  ":  true,
		"ZCODE":       true,
		"pi":          true,
		"codex":       false,
		"claude-code": false,
		"codebuddy":   false,
		"":            false,
		"open code":   false,
	}
	for kind, want := range cases {
		if got := IsAgentCLIKind(kind); got != want {
			t.Errorf("IsAgentCLIKind(%q) = %v, want %v", kind, got, want)
		}
	}
}

func TestValidateAgentEffortChecksPublishedLevels(t *testing.T) {
	cases := []struct {
		effort, kind, wantErr string
	}{
		{effort: "", kind: "unknown"},
		{effort: "   ", kind: "codex"},
		{effort: "ultra", kind: "codex"},
		{effort: " max ", kind: "claude-code"},
		{effort: "minimal", kind: " pi "},
		{effort: "high", kind: "kimi"},
		{effort: "thinking", kind: "kimi"},
		{effort: "none", kind: "kimi"},
		{effort: "none", kind: "dsh"},
		{effort: "max", kind: "zcode"},
		{effort: "medium", kind: "kimi", wantErr: "Reasoning effort value is not supported by the current CLI"},
		{effort: "medium", kind: "dsh", wantErr: "Reasoning effort value is not supported by the current CLI"},
		{effort: "none", kind: "zcode", wantErr: "Reasoning effort value is not supported by the current CLI"},
		{effort: "high", kind: "unknown", wantErr: "The current CLI does not support setting reasoning effort"},
		{effort: "ultracode", kind: "codex", wantErr: "Reasoning effort value is not supported by the current CLI"},
		{effort: "HIGH", kind: "codex", wantErr: "Reasoning effort value is not supported by the current CLI"},
		{effort: "xhigh", kind: "opencode", wantErr: "Reasoning effort value is not supported by the current CLI"},
	}
	for _, tc := range cases {
		err := ValidateAgentEffort(tc.effort, tc.kind)
		if tc.wantErr == "" {
			if err != nil {
				t.Errorf("ValidateAgentEffort(%q, %q) = %v, want nil", tc.effort, tc.kind, err)
			}
			continue
		}
		if err == nil || err.Error() != tc.wantErr {
			t.Errorf("ValidateAgentEffort(%q, %q) = %v, want %q", tc.effort, tc.kind, err, tc.wantErr)
		}
	}
}

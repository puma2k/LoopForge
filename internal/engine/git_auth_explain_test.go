package engine

import (
	"errors"
	"strings"
	"testing"
)

func TestExplainGitAuthFailure(t *testing.T) {
	raw := errors.New("repository checkout: git clone https://git.example.com/a/b.git: exit status 128 (fatal: could not read Username for 'https://git.example.com': terminal prompts disabled) (exit 0)")
	missing := explainGitAuthFailure(raw, false)
	if !errors.Is(missing, raw) || !strings.HasPrefix(missing.Error(), "Run owner has no Git token configured") {
		t.Fatalf("missing token: %v", missing)
	}
	for _, want := range []string{"Git access tokens", "protocol/host/port", "username", "could not read Username"} {
		if !strings.Contains(missing.Error(), want) {
			t.Fatalf("missing %q in %v", want, missing)
		}
	}
	if rejected := explainGitAuthFailure(raw, true); !strings.HasPrefix(rejected.Error(), "The run owner's Git token is invalid") {
		t.Fatalf("rejected token: %v", rejected)
	}
	for _, other := range []error{
		errors.New("repository checkout: git clone: exit status 128 (fatal: repository not found)"),
		errors.New("CodeBuddy Authentication failed: invalid api key"),
		nil,
	} {
		if got := explainGitAuthFailure(other, false); got != other {
			t.Fatalf("unrelated error rewritten: %v", got)
		}
	}
}

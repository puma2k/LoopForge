package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// extractPreflightSnippet copies the Cursor / Agent CLI preflight helpers from
// bind-cli.sh into a tiny standalone script so detection can be tested without
// downloading a runner binary or talking to a platform.
func extractPreflightSnippet(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("bind-cli.sh")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	start := strings.Index(text, "cli_probe_path() {")
	end := strings.Index(text, "# ---------- 0.5 Agent browser ----------")
	if start < 0 || end < 0 || end <= start {
		t.Fatal("bind-cli.sh preflight helpers not found")
	}
	body := strings.TrimSpace(text[start:end])
	// The extracted fragment already contains the Claude/Codex/CodeBuddy loop
	// and the Cursor probe that ship in bind-cli.sh.
	return "#!/usr/bin/env bash\nset -euo pipefail\ninfo() { echo \"[bind-cli] $*\"; }\n" + body + "\n"
}

func writeExec(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runPreflight(t *testing.T, home, path string) string {
	t.Helper()
	snippet := extractPreflightSnippet(t)
	script := filepath.Join(t.TempDir(), "preflight.sh")
	if err := os.WriteFile(script, []byte(snippet), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", script)
	cmd.Env = []string{"HOME=" + home, "PATH=" + path, "TMPDIR=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		t.Fatalf("preflight failed: %v\n%s", err, text)
	}
	return text
}

func TestBindCLIDetectsCursorAgentOnPATH(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	writeExec(t, filepath.Join(bin, "cursor-agent"), "#!/bin/sh\necho '2026.11.13-eacade1'\n")
	text := runPreflight(t, home, bin+":/usr/bin:/bin")
	if !strings.Contains(text, "Found cursor-agent: "+filepath.Join(bin, "cursor-agent")) {
		t.Fatalf("cursor-agent on PATH not reported:\n%s", text)
	}
	if !strings.Contains(text, "2026.11.13-eacade1") {
		t.Fatalf("cursor-agent version missing:\n%s", text)
	}
}

func TestBindCLIDetectsCursorAgentInLocalBinWithoutPATH(t *testing.T) {
	home := t.TempDir()
	local := filepath.Join(home, ".local", "bin")
	writeExec(t, filepath.Join(local, "cursor-agent"), "#!/bin/sh\necho '2026.12.01-localbin'\n")
	text := runPreflight(t, home, "/usr/bin:/bin")
	want := "Found cursor-agent: " + filepath.Join(local, "cursor-agent")
	if !strings.Contains(text, want) {
		t.Fatalf("cursor-agent under ~/.local/bin not reported:\n%s", text)
	}
	if !strings.Contains(text, "2026.12.01-localbin") {
		t.Fatalf("local-bin version missing:\n%s", text)
	}
}

func TestBindCLIIgnoresUnrelatedAgentBinary(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	writeExec(t, filepath.Join(bin, "agent"), "#!/bin/sh\necho 'generic-agent 9.9.9'\n")
	text := runPreflight(t, home, bin+":/usr/bin:/bin")
	if strings.Contains(text, "Found cursor-agent") {
		t.Fatalf("unrelated agent binary treated as Cursor:\n%s", text)
	}
	if !strings.Contains(text, "cursor-agent not found") {
		t.Fatalf("missing cursor-agent note:\n%s", text)
	}
}

func TestBindCLIAcceptsCursorAgentAlias(t *testing.T) {
	home := t.TempDir()
	hidden := filepath.Join(home, "hidden")
	bin := filepath.Join(home, "bin")
	real := filepath.Join(hidden, "cursor-agent")
	writeExec(t, real, "#!/bin/sh\necho '2026.11.13-alias'\n")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// Only the `agent` alias is on PATH; it must still resolve as Cursor CLI.
	if err := os.Symlink(real, filepath.Join(bin, "agent")); err != nil {
		t.Fatal(err)
	}
	text := runPreflight(t, home, bin+":/usr/bin:/bin")
	if !strings.Contains(text, "Found cursor-agent: "+filepath.Join(bin, "agent")) || !strings.Contains(text, "2026.11.13-alias") {
		t.Fatalf("cursor agent alias not accepted:\n%s", text)
	}
}

func TestBindCLIStillDetectsClaudeCodexCodeBuddy(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	for _, name := range []string{"claude", "codex", "codebuddy"} {
		writeExec(t, filepath.Join(bin, name), "#!/bin/sh\necho '"+name+" 1.0'\n")
	}
	writeExec(t, filepath.Join(bin, "cursor-agent"), "#!/bin/sh\necho 'cursor 1.0'\n")
	text := runPreflight(t, home, bin+":/usr/bin:/bin")
	for _, name := range []string{"claude", "codex", "codebuddy", "cursor-agent"} {
		if !strings.Contains(text, "Found "+name+":") {
			t.Fatalf("%s not reported:\n%s", name, text)
		}
	}
}

func TestBindCLIFindsCodexInLocalBinLikeNVMLayout(t *testing.T) {
	home := t.TempDir()
	local := filepath.Join(home, ".local", "bin")
	writeExec(t, filepath.Join(local, "codex"), "#!/bin/sh\necho 'codex-cli 0.50.0'\n")
	text := runPreflight(t, home, "/usr/bin:/bin")
	if !strings.Contains(text, "Found codex: "+filepath.Join(local, "codex")) {
		t.Fatalf("codex under ~/.local/bin not reported:\n%s", text)
	}
}

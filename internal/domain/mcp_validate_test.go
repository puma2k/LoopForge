package domain

import "testing"

// TestValidateMCPServerErrorOrder locks the message and precedence of every
// ValidateMCPServer branch so the transport/scope/auth helpers stay a pure
// extraction.
func TestValidateMCPServerErrorOrder(t *testing.T) {
	stdio := func(mut func(*MCPServerDefinition)) MCPServerDefinition {
		v := MCPServerDefinition{ID: "x", Name: "X", Command: "npx"}
		mut(&v)
		return v
	}
	cases := []struct {
		name string
		in   MCPServerDefinition
		want string
	}{
		{"valid stdio", stdio(func(*MCPServerDefinition) {}), ""},
		{"missing name wins over transport", MCPServerDefinition{ID: "x", Transport: "bogus"}, "MCP requires id and name"},
		{"blank id", stdio(func(v *MCPServerDefinition) { v.ID = "  " }), "MCP requires id and name"},
		{"http bad url", MCPServerDefinition{ID: "x", Name: "X", Transport: " http ", URL: "ftp://a"}, "HTTP MCP requires a valid url"},
		{"stdio missing command", stdio(func(v *MCPServerDefinition) { v.Command = " " }), "stdio MCP requires command"},
		{"install script nul", stdio(func(v *MCPServerDefinition) { v.InstallScript = "a\x00b" }), "MCP install script cannot contain NUL"},
		{"bad cwd", stdio(func(v *MCPServerDefinition) { v.WorkingDirectory = "../up" }), `workingDirectory: invalid file path "../up"`},
		{"bad path entry", stdio(func(v *MCPServerDefinition) { v.PathEntries = []string{"bin", "/abs"} }), `pathEntries: invalid file path "/abs"`},
		{"bad file ref path", stdio(func(v *MCPServerDefinition) { v.FileRefs = []MCPFileRef{{Path: "../x"}} }), `invalid file path "../x"`},
		{"file ref too large", stdio(func(v *MCPServerDefinition) { v.FileRefs = []MCPFileRef{{Path: "a.js", Size: MCPFileMaxBytes + 1}} }), "MCP file a.js exceeds the 1MB limit"},
		{"file ref negative", stdio(func(v *MCPServerDefinition) { v.FileRefs = []MCPFileRef{{Path: "a.js", Size: -1}} }), "MCP file a.js exceeds the 1MB limit"},
		{"unknown transport", stdio(func(v *MCPServerDefinition) { v.Transport = "sse" }), "transport must be stdio or http"},
		{"transport before timeout", stdio(func(v *MCPServerDefinition) { v.Command = ""; v.TimeoutSec = 601 }), "stdio MCP requires command"},
		{"timeout too large", stdio(func(v *MCPServerDefinition) { v.TimeoutSec = 601 }), "timeoutSec must be between 0 and 600"},
		{"timeout negative", stdio(func(v *MCPServerDefinition) { v.TimeoutSec = -1 }), "timeoutSec must be between 0 and 600"},
		{"timeout before scope", stdio(func(v *MCPServerDefinition) { v.TimeoutSec = 601; v.Scope = "bogus" }), "timeoutSec must be between 0 and 600"},
		{"project missing id", stdio(func(v *MCPServerDefinition) { v.Scope = "project" }), "Project-scoped MCP requires projectId"},
		{"project with owner", stdio(func(v *MCPServerDefinition) { v.Scope = "project"; v.ProjectID = "p"; v.OwnerUserID = 1 }), "Project-scoped MCP cannot set ownerUserId"},
		{"valid project", stdio(func(v *MCPServerDefinition) { v.Scope = " project "; v.ProjectID = "p" }), ""},
		{"personal missing owner", stdio(func(v *MCPServerDefinition) { v.Scope = "personal" }), "Personal MCP requires ownerUserId"},
		{"personal with project", stdio(func(v *MCPServerDefinition) { v.Scope = "personal"; v.OwnerUserID = 1; v.ProjectID = "p" }), "Personal MCP cannot set projectId"},
		{"personal market", stdio(func(v *MCPServerDefinition) { v.Scope = "personal"; v.OwnerUserID = 1; v.MarketID = "m" }), "Marketplace MCP can only be installed to a project; personal MCP must be custom"},
		{"valid personal", stdio(func(v *MCPServerDefinition) { v.Scope = "personal"; v.OwnerUserID = 1 }), ""},
		{"unknown scope", stdio(func(v *MCPServerDefinition) { v.Scope = "global" }), "scope must be empty, project, or personal"},
		{"scope before auth", stdio(func(v *MCPServerDefinition) { v.Scope = "global"; v.AuthType = "basic" }), "scope must be empty, project, or personal"},
		{"unknown auth", stdio(func(v *MCPServerDefinition) { v.AuthType = "basic" }), "authType must be empty, github-token or credential"},
		{"credential on stdio", stdio(func(v *MCPServerDefinition) { v.AuthType = "credential"; v.CredentialKind = "gateway" }), "credential authentication requires an HTTP MCP"},
		{"credential missing kind", MCPServerDefinition{ID: "x", Name: "X", Transport: "http", URL: "https://a", AuthType: "credential"}, "credential authentication requires credentialKind"},
		{"credential stored header", MCPServerDefinition{ID: "x", Name: "X", Transport: "http", URL: "https://a", AuthType: "credential", CredentialKind: "gateway", Headers: map[string]string{"Authorization": "t"}}, "credential authentication must not store an Authorization header on the asset"},
		{"valid credential", MCPServerDefinition{ID: "x", Name: "X", Transport: "http", URL: "https://a", AuthType: "credential", CredentialKind: "gateway", Headers: map[string]string{"X-Other": "v"}}, ""},
		{"github token on stdio", stdio(func(v *MCPServerDefinition) { v.AuthType = "github-token" }), "GitHub token auth supports only HTTP MCP"},
		{"github token header", MCPServerDefinition{ID: "x", Name: "X", Transport: "http", URL: "https://a", AuthType: "github-token", Headers: map[string]string{" Authorization ": "t"}}, "GitHub token auth cannot store Authorization in asset Headers"},
		{"padded github token on http", MCPServerDefinition{ID: "x", Name: "X", Transport: "http", URL: "https://a", AuthType: " github-token ", Headers: map[string]string{"Authorization": "t"}}, ""},
		{"valid github token", MCPServerDefinition{ID: "x", Name: "X", Transport: "http", URL: "https://a", AuthType: "github-token", Headers: map[string]string{"X-Other": "v"}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateMCPServer(tc.in)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("ValidateMCPServer() error = %q, want %q", got, tc.want)
			}
		})
	}
}

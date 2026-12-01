package knowledge

import (
	"path"
	"regexp"
	"strings"

	"agentflow/internal/domain"
)

const usageRuleContent = `# Knowledge base usage

This role is connected to the team knowledge base (MCP: ` + domain.KnowledgeMCPServerID + `, read-only).

## Search before acting
- Before you start, use kb_search for task-related knowledge: runbooks, business norms, prior designs, API conventions.
- On a hit, use kb_fetch with source + path + line numbers to read the original; do not conclude from a summary alone.
- kb_list_sources lists knowledge sources available to this project; search covers all authorized sources by default.
- degraded=true means semantic search fell back to lexical search; try different or shorter keywords.

## Cite sources
- When you use knowledge-base content, attach the result's citation (e.g. source@commit:path#L10-L20) in the artifact.
- If the knowledge base does not cover something, say clearly "not in knowledge base"; do not invent citations.

## Distill new knowledge
- The knowledge base is read-only for you; do not try to write to it.
- Reusable knowledge from this task (pitfalls, troubleshooting steps, team conventions) goes in knowledge.md at the workspace root;
  the platform writes it back after human review. Format:

` + "```markdown" + `
---
title: one-line title
source: suggested knowledge source id (optional)
path: suggested path, e.g. guides/xxx.md (optional)
---
body (Markdown)
` + "```" + `
`

// UsageRule is the built-in rule injected with the knowledge MCP.
func UsageRule() domain.RuleDefinition {
	return domain.RuleDefinition{
		ID:          domain.KnowledgeUsageRuleID,
		Name:        "Knowledge base usage",
		Description: "Search the team knowledge base before acting, cite sources, and write new knowledge to knowledge.md for review",
		Content:     usageRuleContent,
		Priority:    50,
	}
}

// MCPServerDefinition describes the reserved read-only proxy for one role
// invocation. Authorization carries a project-scoped proxy token, never the
// upstream credential.
func MCPServerDefinition(baseURL, proxyToken string) domain.MCPServerDefinition {
	return domain.MCPServerDefinition{
		ID:          domain.KnowledgeMCPServerID,
		Name:        "Team knowledge base",
		Scope:       "project",
		Description: "Read-only team knowledge search: kb_search / kb_fetch / kb_list_sources / kb_get_source",
		Transport:   "http",
		URL:         strings.TrimRight(baseURL, "/") + ProxyPath,
		Headers:     map[string]string{"Authorization": "Bearer " + proxyToken},
		TimeoutSec:  60,
	}
}

// ProxyPath lives under the /runners machine plane because gateways exempt
// only that prefix from interactive login, and remote execution machines must
// reach it without a browser session.
const ProxyPath = "/runners/knowledge/mcp"

// Distilled is the parsed form of a knowledge.md deliverable.
type Distilled struct {
	Title  string
	Source string
	Path   string
	Body   string
}

var frontMatterLine = regexp.MustCompile(`^([A-Za-z_]+)\s*:\s*(.*)$`)

// ParseDistilled reads the optional YAML-ish front matter (title/source/path)
// and falls back to the first Markdown heading for the title.
func ParseDistilled(content string) Distilled {
	text := strings.ReplaceAll(content, "\r\n", "\n")
	out := Distilled{Body: text}
	if header, body, ok := splitDistilledFrontMatter(text); ok {
		out.Body = body
		applyDistilledHeader(&out, header)
	}
	if out.Title == "" {
		out.Title = firstMarkdownHeading(out.Body)
	}
	return out
}

// splitDistilledFrontMatter separates a leading "---" front matter block from
// the body. ok is false when text has no closed front matter.
func splitDistilledFrontMatter(text string) (header, body string, ok bool) {
	if !strings.HasPrefix(text, "---\n") {
		return "", text, false
	}
	end := strings.Index(text[4:], "\n---")
	if end < 0 {
		return "", text, false
	}
	rest := text[4+end+4:]
	return text[4 : 4+end], strings.TrimLeft(strings.TrimPrefix(rest, "\n"), "\n"), true
}

// applyDistilledHeader copies the recognised title/source/path keys of a
// front matter header into out; other lines are ignored.
func applyDistilledHeader(out *Distilled, header string) {
	for _, line := range strings.Split(header, "\n") {
		m := frontMatterLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		value := strings.Trim(strings.TrimSpace(m[2]), `"'`)
		switch strings.ToLower(m[1]) {
		case "title":
			out.Title = value
		case "source":
			out.Source = value
		case "path":
			out.Path = value
		}
	}
}

// firstMarkdownHeading returns the text of the first "#" heading in body, or
// "" when there is none.
func firstMarkdownHeading(body string) string {
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			return strings.TrimSpace(strings.TrimLeft(line, "#"))
		}
	}
	return ""
}

var unsafePathChars = regexp.MustCompile(`[^\p{L}\p{N}._/-]+`)

// NormalizeDocPath keeps upstream write paths repository-relative Markdown.
func NormalizeDocPath(p string) (string, bool) {
	p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	p = unsafePathChars.ReplaceAllString(p, "-")
	p = strings.TrimLeft(path.Clean("/"+p), "/")
	if p == "" || p == "." || strings.HasPrefix(p, "../") || !strings.HasSuffix(strings.ToLower(p), ".md") {
		return "", false
	}
	return p, true
}

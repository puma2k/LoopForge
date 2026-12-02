package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// FilterGitLabMergeRequestEvent accepts only MR events that should start a run:
// object_kind=merge_request, state=opened, and action open/reopen or update with
// a non-empty oldrev (new commits pushed). Draft/WIP MRs are not skipped.
// reason is a stable machine token for logs/events (never a secret).
func FilterGitLabMergeRequestEvent(payload map[string]any) (ok bool, reason string) {
	if payload == nil {
		return false, "empty_payload"
	}
	kind := webhookScalarString(payload["object_kind"])
	if !strings.EqualFold(kind, "merge_request") {
		if kind == "" {
			return false, "not_merge_request"
		}
		return false, "not_merge_request"
	}
	attrs, _ := payload["object_attributes"].(map[string]any)
	if attrs == nil {
		return false, "missing_object_attributes"
	}
	state := strings.ToLower(webhookScalarString(attrs["state"]))
	if state != "opened" {
		return false, "mr_not_opened"
	}
	action := strings.ToLower(webhookScalarString(attrs["action"]))
	switch action {
	case "open", "reopen":
		return true, ""
	case "update":
		if strings.TrimSpace(webhookScalarString(attrs["oldrev"])) != "" {
			return true, ""
		}
		return false, "mr_update_without_oldrev"
	default:
		return false, "mr_action_ignored"
	}
}

// DeriveGitLabMRIdempotencyKey hashes project.id + MR iid + last_commit.id so
// the same commit on the same MR does not start two runs.
func DeriveGitLabMRIdempotencyKey(payload map[string]any) string {
	project, _ := payload["project"].(map[string]any)
	attrs, _ := payload["object_attributes"].(map[string]any)
	var lastCommit map[string]any
	if attrs != nil {
		lastCommit, _ = attrs["last_commit"].(map[string]any)
	}
	projectID := ""
	iid := ""
	sha := ""
	if project != nil {
		projectID = webhookScalarString(project["id"])
	}
	if attrs != nil {
		iid = webhookScalarString(attrs["iid"])
	}
	if lastCommit != nil {
		sha = webhookScalarString(lastCommit["id"])
	}
	sum := sha256.Sum256([]byte(projectID + "\x00" + iid + "\x00" + sha))
	return "gitlab-mr:" + hex.EncodeToString(sum[:])
}

// DefaultGitLabMRTitle builds: MR !<iid> <title> (<project.path_with_namespace>).
func DefaultGitLabMRTitle(payload map[string]any) string {
	attrs, _ := payload["object_attributes"].(map[string]any)
	project, _ := payload["project"].(map[string]any)
	iid := ""
	title := ""
	path := ""
	if attrs != nil {
		iid = webhookScalarString(attrs["iid"])
		title = strings.TrimSpace(webhookScalarString(attrs["title"]))
	}
	if project != nil {
		path = strings.TrimSpace(webhookScalarString(project["path_with_namespace"]))
	}
	if iid == "" && title == "" && path == "" {
		return ""
	}
	if path == "" {
		return strings.TrimSpace(fmt.Sprintf("MR !%s %s", iid, title))
	}
	return strings.TrimSpace(fmt.Sprintf("MR !%s %s (%s)", iid, title, path))
}

// DefaultGitLabMRDescription builds the structured MR summary + description body.
func DefaultGitLabMRDescription(payload map[string]any) string {
	attrs, _ := payload["object_attributes"].(map[string]any)
	project, _ := payload["project"].(map[string]any)
	user, _ := payload["user"].(map[string]any)
	if attrs == nil {
		attrs = map[string]any{}
	}
	var lastCommit map[string]any
	lastCommit, _ = attrs["last_commit"].(map[string]any)
	if lastCommit == nil {
		lastCommit = map[string]any{}
	}
	path := ""
	if project != nil {
		path = webhookScalarString(project["path_with_namespace"])
	}
	author := ""
	if user != nil {
		author = webhookScalarString(user["username"])
	}
	lines := []string{
		"MR_URL: " + webhookScalarString(attrs["url"]),
		"REPO: " + path,
		"IID: " + webhookScalarString(attrs["iid"]),
		"SOURCE: " + webhookScalarString(attrs["source_branch"]),
		"TARGET: " + webhookScalarString(attrs["target_branch"]),
		"HEAD: " + webhookScalarString(lastCommit["id"]),
		"AUTHOR: " + author,
	}
	body := strings.TrimSpace(webhookScalarString(attrs["description"]))
	out := strings.Join(lines, "\n")
	if body != "" {
		out += "\n" + body
	}
	return out
}

func isGitLabMergeRequestPayload(payload map[string]any) bool {
	if payload == nil {
		return false
	}
	return strings.EqualFold(webhookScalarString(payload["object_kind"]), "merge_request")
}

func webhookScalarString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case float32:
		return webhookScalarString(float64(t))
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case int32:
		return strconv.FormatInt(int64(t), 10)
	case bool:
		return strconv.FormatBool(t)
	default:
		return strings.TrimSpace(fmt.Sprint(t))
	}
}

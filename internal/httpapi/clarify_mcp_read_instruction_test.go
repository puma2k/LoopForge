package httpapi

import (
	"testing"

	"agentflow/internal/domain"
)

func TestClarifyTAPDReadInstruction(t *testing.T) {
	project := domain.Project{TAPDWorkspaceID: "20000000"}
	cases := []struct {
		name         string
		externalType string
		want         string
	}{
		{
			name:         "story",
			externalType: "story",
			want:         "This is a TAPD story. First silently read the original ticket and comments. Call tapd__proxy_execute_tool with tool_name=stories_get, tool_args.workspace_id=20000000, tool_args.id=1010 (string), tool_args.limit=1. For comments call the same tool with tool_name=comments_get, tool_args.workspace_id=20000000, tool_args.entry_type=story, tool_args.entry_id=1010. Do not use params; you must use tool_args.\n",
		},
		{
			name:         "bug",
			externalType: " BUG ",
			want:         "This is a TAPD bug. First silently read the original ticket and comments. Call tapd__proxy_execute_tool with tool_name=bugs_get, tool_args.workspace_id=20000000, tool_args.id=1010 (string), tool_args.limit=1. For comments call the same tool with tool_name=comments_get, tool_args.workspace_id=20000000, tool_args.entry_type=bug, tool_args.entry_id=1010. Do not use params; you must use tool_args.\n",
		},
		{
			name:         "task",
			externalType: "task",
			want:         "This is a TAPD task. First silently read the original ticket and comments. Call tapd__proxy_execute_tool with tool_name=tasks_get, tool_args.workspace_id=20000000, tool_args.id=1010 (string), tool_args.limit=1. For comments call the same tool with tool_name=comments_get, tool_args.workspace_id=20000000, tool_args.entry_type=task, tool_args.entry_id=1010. Do not use params; you must use tool_args.\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issue := domain.Issue{Source: "tapd", ExternalRef: &domain.ExternalRef{ExternalID: " 1010 ", ExternalType: tc.externalType}}
			if got := clarifyTAPDReadInstruction(issue, project, false); got != tc.want {
				t.Fatalf("instruction mismatch\n got: %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestClarifyTAPDReadInstructionResumed(t *testing.T) {
	issue := domain.Issue{Source: "tapd", ExternalRef: &domain.ExternalRef{ExternalID: "1010", ExternalType: "bug"}}
	want := "This is a TAPD bug. Prior analysis is already in the conversation; do not re-fetch the original ticket and comments. Only use MCP when a new unread document link appears.\n"
	if got := clarifyTAPDReadInstruction(issue, domain.Project{TAPDWorkspaceID: "20000000"}, true); got != want {
		t.Fatalf("resumed instruction mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestClarifyTAPDReadInstructionPrefersURLWorkspace(t *testing.T) {
	issue := domain.Issue{Source: "tapd", ExternalRef: &domain.ExternalRef{
		ExternalID:   "1010000000100000555",
		ExternalType: "story",
		ExternalURL:  "https://tapd.example.com/tapd_fe/10000000/story/detail/1010000000100000555",
	}}
	want := "This is a TAPD story. First silently read the original ticket and comments. Call tapd__proxy_execute_tool with tool_name=stories_get, tool_args.workspace_id=10000000, tool_args.id=1010000000100000555 (string), tool_args.limit=1. For comments call the same tool with tool_name=comments_get, tool_args.workspace_id=10000000, tool_args.entry_type=story, tool_args.entry_id=1010000000100000555. Do not use params; you must use tool_args.\n"
	if got := clarifyTAPDReadInstruction(issue, domain.Project{TAPDWorkspaceID: "fallback"}, false); got != want {
		t.Fatalf("instruction mismatch\n got: %q\nwant: %q", got, want)
	}
}

func TestClarifyGongfengReadInstruction(t *testing.T) {
	issue := domain.Issue{Source: "gongfeng", ExternalRef: &domain.ExternalRef{ExternalID: " 9001 ", ExternalIID: 12}}
	want := "This is a Gongfeng Issue. You must read the original ticket: call gongfeng__get_issue_detail (project_id=group/repo, issue_iid=12), and also gongfeng__get_issue_notes (project_id=group/repo, issue_id=9001) for comments.\n"
	if got := clarifyGongfengReadInstruction(issue, "group/repo", false); got != want {
		t.Fatalf("instruction mismatch\n got: %q\nwant: %q", got, want)
	}

	noRef := "This is a Gongfeng Issue. You must read the original ticket: call gongfeng__get_issue_detail (project_id=group/repo, issue_iid=0), and also gongfeng__get_issue_notes (project_id=group/repo, issue_id=) for comments.\n"
	if got := clarifyGongfengReadInstruction(domain.Issue{Source: "gongfeng"}, "group/repo", false); got != noRef {
		t.Fatalf("instruction without external ref mismatch\n got: %q\nwant: %q", got, noRef)
	}

	resumed := "This is a Gongfeng Issue. Prior analysis is already in the conversation; do not re-fetch the original ticket and comments.\n"
	if got := clarifyGongfengReadInstruction(issue, "group/repo", true); got != resumed {
		t.Fatalf("resumed instruction mismatch\n got: %q\nwant: %q", got, resumed)
	}
}

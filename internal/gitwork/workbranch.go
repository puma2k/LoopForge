package gitwork

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"agentflow/internal/procwatch"
)

var ErrWorkBranchExists = errors.New("Remote branch already exists")

// RequireNewRemoteWorkBranch prevents checkout from attaching a new run to
// work already published under the requested name.
func RequireNewRemoteWorkBranch(ctx context.Context, workspace, branch string) error {
	out, err := C(ctx, workspace, "ls-remote", "--heads", "origin", "refs/heads/"+branch)
	return verifyNewRemoteWorkBranch(branch, out, err)
}

// RequireNewWorkBranchOnRemote checks an explicit remote without a checkout.
func RequireNewWorkBranchOnRemote(ctx context.Context, remote, branch string) error {
	if err := ValidateRemoteURL(remote, true); err != nil {
		return err
	}
	workspace, err := os.MkdirTemp("", "loopforge-branch-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workspace)
	out, err := Watch(ctx, workspace, procwatch.Options{Label: "Check remote work branch"}, "ls-remote", "--heads", "--", remote, "refs/heads/"+branch)
	return verifyNewRemoteWorkBranch(branch, out, err)
}

func verifyNewRemoteWorkBranch(branch, out string, err error) error {
	if err != nil {
		return fmt.Errorf("Could not confirm whether remote branch %s exists: %w", branch, err)
	}
	ref := "refs/heads/" + branch
	for _, line := range strings.Split(out, "\n") {
		_, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && name == ref {
			return fmt.Errorf("%w %s; choose continue existing branch or adjust naming settings", ErrWorkBranchExists, branch)
		}
	}
	return nil
}

// PushWorkBranch makes the remote work branch the durable state of a
// checkout: whatever changed is committed and pushed, so any machine can
// continue from a fresh clone of that branch. It returns the pushed commit,
// or "" when there was nothing to push or the checkout is not on branch.
// Callers must only pass branches that may receive intermediate commits.
func PushWorkBranch(ctx context.Context, workspace, branch, message string) (string, error) {
	return pushWorkBranch(ctx, workspace, branch, message, false)
}

// PushExistingWorkBranch only advances an existing remote branch. A fresh
// remote SHA and fast-forward check are combined with an explicit lease, so
// deleting or changing the remote between fetch and push cannot recreate it
// or overwrite somebody else's history.
func PushExistingWorkBranch(ctx context.Context, workspace, branch, message string) (string, error) {
	return pushWorkBranch(ctx, workspace, branch, message, true)
}

func pushWorkBranch(ctx context.Context, workspace, branch, message string, requireExisting bool) (string, error) {
	branch = strings.TrimSpace(branch)
	if !onWorkBranch(ctx, workspace, branch) {
		// A merge/rebase in progress is left for its repair node, just as
		// for generated branches. Strict mode still validates the remote.
		return "", verifyOffWorkBranch(ctx, workspace, branch, requireExisting)
	}
	var expectedRemote string
	if requireExisting {
		var err error
		expectedRemote, err = fetchExistingWorkBranch(ctx, workspace, branch)
		if err != nil {
			return "", err
		}
	}
	if err := StageChanges(workspace); err != nil {
		return "", err
	}
	if exec.Command("git", "-C", workspace, "diff", "--cached", "--quiet").Run() != nil {
		args := withFallbackIdentity(ctx, workspace, []string{"commit", "--no-verify", "-q", "-m", message})
		if _, err := C(ctx, workspace, args...); err != nil {
			return "", fmt.Errorf("commit work branch: %w", err)
		}
	}
	head, ok := RevParse(ctx, workspace, "HEAD")
	if !ok {
		return "", fmt.Errorf("resolve HEAD")
	}
	trackingRef := "refs/remotes/origin/" + branch
	if remote, ok := RevParse(ctx, workspace, trackingRef); ok && remote == head {
		return "", nil
	}
	pushArgs := []string{"push", "origin", "HEAD:refs/heads/" + branch}
	if requireExisting {
		if _, err := C(ctx, workspace, "merge-base", "--is-ancestor", expectedRemote, head); err != nil {
			return "", fmt.Errorf("Remote work branch %s has commits not present locally; refusing to overwrite", branch)
		}
		// The ancestry check above makes this a fast-forward-only update.
		// The exact lease additionally rejects a deleted or moved head.
		pushArgs = []string{"push", "--force-with-lease=refs/heads/" + branch + ":" + expectedRemote, "origin", "HEAD:refs/heads/" + branch}
	}
	var pushErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		if _, pushErr = C(ctx, workspace, pushArgs...); pushErr == nil {
			break
		}
		message := strings.ToLower(pushErr.Error())
		if IsNonFastForward(pushErr) || (requireExisting && (strings.Contains(message, "stale info") || strings.Contains(message, "remote rejected"))) {
			if requireExisting {
				return "", fmt.Errorf("Remote work branch %s changed or was deleted; refusing to overwrite: %w", branch, pushErr)
			}
			return "", fmt.Errorf("Remote work branch %s has commits not present locally; refusing to overwrite (check whether someone pushed this branch manually): %w", branch, pushErr)
		}
	}
	if pushErr != nil {
		return "", fmt.Errorf("push work branch %s: %w", branch, pushErr)
	}
	_, _ = C(ctx, workspace, "update-ref", trackingRef, head)
	return head, nil
}

// HasWork reports whether a checkout differs from its base branch: uncommitted
// changes outside the excluded paths, or commits the base does not have. An
// unresolvable base counts as work so callers never drop changes they cannot
// compare.
func HasWork(ctx context.Context, workspace, base string) bool {
	args := append([]string{"status", "--porcelain", "--", "."}, ExcludePathspecs...)
	if out, err := C(ctx, workspace, args...); err != nil || strings.TrimSpace(out) != "" {
		return true
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return true
	}
	for _, ref := range []string{"refs/remotes/origin/" + base, base} {
		if _, ok := RevParse(ctx, workspace, ref); ok {
			out, err := C(ctx, workspace, "rev-list", "--count", ref+"..HEAD")
			return err != nil || strings.TrimSpace(out) != "0"
		}
	}
	return true
}

// PullWorkBranch brings a reused checkout up to the remote work branch.
// Another run may have pushed to the same branch since this checkout was
// made, e.g. a child LOOP. Local-only commits (a rejected push) are rebased
// onto the remote. It returns the new HEAD, or "" when nothing moved.
func PullWorkBranch(ctx context.Context, workspace, branch string) (string, error) {
	return pullWorkBranch(ctx, workspace, branch, false)
}

// PullExistingWorkBranch refreshes an explicitly chosen remote branch and
// reports missing/deleted heads instead of allowing a later push to create it.
func PullExistingWorkBranch(ctx context.Context, workspace, branch string) (string, error) {
	return pullWorkBranch(ctx, workspace, branch, true)
}

func pullWorkBranch(ctx context.Context, workspace, branch string, requireExisting bool) (string, error) {
	branch = strings.TrimSpace(branch)
	if !onWorkBranch(ctx, workspace, branch) {
		return "", verifyOffWorkBranch(ctx, workspace, branch, requireExisting)
	}
	trackingRef := "refs/remotes/origin/" + branch
	if _, err := fetchExistingWorkBranch(ctx, workspace, branch); err != nil {
		if !requireExisting && strings.Contains(strings.ToLower(err.Error()), "couldn't find remote ref") {
			return "", nil
		}
		return "", err
	}
	head, ok := RevParse(ctx, workspace, "HEAD")
	if !ok {
		return "", fmt.Errorf("resolve HEAD")
	}
	remote, ok := RevParse(ctx, workspace, trackingRef)
	if !ok || remote == head {
		return "", nil
	}
	if exec.Command("git", "-C", workspace, "merge-base", "--is-ancestor", remote, head).Run() == nil {
		return "", nil
	}
	if exec.Command("git", "-C", workspace, "merge-base", "--is-ancestor", head, remote).Run() == nil {
		if _, err := C(ctx, workspace, "merge", "--ff-only", "-q", trackingRef); err != nil {
			return "", fmt.Errorf("fast-forward work branch %s: %w", branch, err)
		}
		return remote, nil
	}
	args := withFallbackIdentity(ctx, workspace, []string{"rebase", "-q", "--autostash", trackingRef})
	if _, err := C(ctx, workspace, args...); err != nil {
		_, _ = C(ctx, workspace, "rebase", "--abort")
		return "", fmt.Errorf("Remote work branch %s has diverged from the local workspace and cannot be rebased automatically; refusing to overwrite (check whether someone pushed this branch manually): %w", branch, err)
	}
	head, ok = RevParse(ctx, workspace, "HEAD")
	if !ok {
		return "", fmt.Errorf("resolve HEAD")
	}
	return head, nil
}

// verifyOffWorkBranch handles a workspace that is not on the work branch
// (or has a merge/rebase in progress). Generated branches are skipped; an
// explicitly chosen existing branch must still exist remotely and be the
// checked-out branch.
func verifyOffWorkBranch(ctx context.Context, workspace, branch string, requireExisting bool) error {
	if !requireExisting {
		return nil
	}
	if _, err := fetchExistingWorkBranch(ctx, workspace, branch); err != nil {
		return err
	}
	if current, _ := C(ctx, workspace, "branch", "--show-current"); strings.TrimSpace(current) != branch {
		return fmt.Errorf("Workspace has not checked out existing work branch %s", branch)
	}
	return nil
}

// withFallbackIdentity prefixes args with the LoopForge commit identity when
// the checkout has no user.email configured, so commits and rebases made on
// the work branch never fail for a missing author.
func withFallbackIdentity(ctx context.Context, workspace string, args []string) []string {
	if email, _ := C(ctx, workspace, "config", "user.email"); strings.TrimSpace(email) == "" {
		return append([]string{"-c", "user.name=LoopForge", "-c", "user.email=loopforge@local"}, args...)
	}
	return args
}

// fetchExistingWorkBranch fetches only refs/heads, never a same-named tag.
// It validates the current remote even if a stale tracking ref already exists.
func fetchExistingWorkBranch(ctx context.Context, workspace, branch string) (string, error) {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return "", fmt.Errorf("Continuing an existing branch requires a work branch")
	}
	trackingRef := "refs/remotes/origin/" + branch
	if _, err := C(ctx, workspace, "fetch", "--no-tags", "origin", "+refs/heads/"+branch+":"+trackingRef); err != nil {
		return "", fmt.Errorf("Could not read existing remote branch %s; confirm the branch exists and is accessible: %w", branch, err)
	}
	sha, ok := RevParse(ctx, workspace, trackingRef)
	if !ok {
		return "", fmt.Errorf("Existing remote branch %s was not found", branch)
	}
	return sha, nil
}

// onWorkBranch reports whether workspace is a clean-state checkout of branch
// with an origin remote. A merge/rebase in progress is left for a later node
// to finish; committing it would record conflict markers.
func onWorkBranch(ctx context.Context, workspace, branch string) bool {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return false
	}
	if _, err := os.Stat(filepath.Join(workspace, ".git")); err != nil {
		return false
	}
	for _, marker := range []string{"MERGE_HEAD", "REBASE_HEAD", "CHERRY_PICK_HEAD"} {
		if _, err := os.Stat(filepath.Join(workspace, ".git", marker)); err == nil {
			return false
		}
	}
	if current, _ := C(ctx, workspace, "branch", "--show-current"); strings.TrimSpace(current) != branch {
		return false
	}
	_, err := C(ctx, workspace, "remote", "get-url", "origin")
	return err == nil
}

// RequireOnWorkBranch refuses to deliver a checkout that is not plainly on
// branch. PushWorkBranch treats another checked-out branch as nothing to push,
// so a delivery that must not silently skip work checks this first: a manual
// `git checkout` would otherwise report the recorded branch as pushed.
func RequireOnWorkBranch(ctx context.Context, workspace, branch string) error {
	branch = strings.TrimSpace(branch)
	for marker, operation := range map[string]string{"MERGE_HEAD": "merge", "REBASE_HEAD": "rebase", "CHERRY_PICK_HEAD": "cherry-pick"} {
		if _, err := os.Stat(filepath.Join(workspace, ".git", marker)); err == nil {
			return fmt.Errorf("An unfinished %s is in progress; resolve conflicts and finish (or abort) before committing", operation)
		}
	}
	for _, dir := range []string{"rebase-merge", "rebase-apply"} {
		if _, err := os.Stat(filepath.Join(workspace, ".git", dir)); err == nil {
			return fmt.Errorf("An unfinished rebase is in progress; finish it or run git rebase --abort before committing")
		}
	}
	current, err := C(ctx, workspace, "branch", "--show-current")
	if err != nil {
		return fmt.Errorf("Could not determine the current branch: %w", err)
	}
	if current = strings.TrimSpace(current); current != branch {
		if current == "" {
			current = "detached HEAD"
		}
		return fmt.Errorf("Checked out %s, not the workspace work branch %s; changes were neither committed nor pushed. Switch back to %s (git checkout %s) before committing, or open a new workspace for another branch", current, branch, branch, branch)
	}
	return nil
}

// StageChanges stages tracked changes and untracked sources, minus Excluded
// paths: secrets, AgentFlow control files, LOOP deliverables and
// dependency/cache trees.
func StageChanges(workspace string) error {
	if err := StageUntracked(workspace); err != nil {
		return err
	}
	// Git 2.55 rejects add -u with pathspecs that match no index entries.
	// An empty checkout (or one containing only excluded files) has nothing
	// eligible to update. Keep exclusions intact instead of ignoring add errors.
	trackedArgs := append([]string{"-C", workspace, "ls-files", "--cached", "-z", "--", "."}, ExcludePathspecs...)
	tracked, err := exec.Command("git", trackedArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("list work branch tracked files: %w: %s", err, strings.TrimSpace(string(tracked)))
	}
	if len(tracked) == 0 {
		return nil
	}
	args := append([]string{"-C", workspace, "add", "-u", "--", "."}, ExcludePathspecs...)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("stage work branch changes: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// IsNonFastForward reports a push rejected because the remote moved on.
func IsNonFastForward(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "non-fast-forward") || strings.Contains(msg, "fetch first") || strings.Contains(msg, "[rejected]")
}

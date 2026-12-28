package github

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// ResolveRef returns the commit that a branch, tag or commit SHA stands for,
// and the name to show for it.
func (c *Client) ResolveRef(ctx context.Context, ref string) (sha, name string, err error) {
	if fullSHA.MatchString(ref) {
		return ref, "", c.checkOwnCommit(ctx, ref)
	}
	branch, onlyBranch := strings.CutPrefix(ref, "refs/heads/")
	tag, onlyTag := strings.CutPrefix(ref, "refs/tags/")
	var head, tagged string
	if !onlyTag {
		if head, err = c.BranchHead(ctx, branch); err != nil {
			return "", "", err
		}
	}
	if !onlyBranch {
		if tagged, err = c.TagCommit(ctx, tag); err != nil {
			return "", "", err
		}
	}
	switch {
	case head != "" && tagged != "" && head != tagged:
		return "", "", fmt.Errorf("%q is both a branch and a tag; use refs/heads/%s or refs/tags/%s", ref, ref, ref)
	case head != "":
		return head, branch, nil
	case tagged != "":
		return tagged, tag, nil
	}
	return "", "", fmt.Errorf("branch or tag %q does not exist (commits need their full SHA)", ref)
}

// checkOwnCommit fails unless the commit is on the default branch or the head
// of a branch. GitHub serves the commits of forks under the parent repository
// too, so a SHA alone doesn't say that somebody here ever accepted it.
func (c *Client) checkOwnCommit(ctx context.Context, sha string) error {
	heads, _, err := c.client.Repositories.ListBranchesHeadCommit(ctx, c.owner, c.repo, sha)
	if err != nil {
		return fmt.Errorf("failed to look up commit %s: %w", sha, err)
	}
	if len(heads) > 0 {
		return nil
	}
	repo, _, err := c.client.Repositories.Get(ctx, c.owner, c.repo)
	if err != nil {
		return fmt.Errorf("failed to look up the default branch: %w", err)
	}
	comparison, _, err := c.client.Repositories.CompareCommits(ctx, c.owner, c.repo, repo.GetDefaultBranch(), sha, nil)
	if err != nil {
		return fmt.Errorf("failed to look up commit %s: %w", sha, err)
	}
	if s := comparison.GetStatus(); s != "behind" && s != "identical" {
		return fmt.Errorf("commit %s is neither on the default branch nor the head of a branch; use the name of a branch or tag that has it", sha)
	}
	return nil
}

// BranchHead returns the commit a branch points to, or "" if it doesn't exist.
func (c *Client) BranchHead(ctx context.Context, name string) (string, error) {
	ref, _, err := c.client.Git.GetRef(ctx, c.owner, c.repo, "heads/"+name)
	if IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to get branch %q: %w", name, err)
	}
	return ref.GetObject().GetSHA(), nil
}

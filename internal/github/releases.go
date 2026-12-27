package github

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"

	"github.com/google/go-github/v94/github"
)

// CreateMilestone creates a new open milestone.
func (c *Client) CreateMilestone(ctx context.Context, title, description string) error {
	if _, _, err := c.client.Issues.CreateMilestone(ctx, c.owner, c.repo, github.CreateMilestoneRequest{
		Title:       title,
		Description: &description,
	}); err != nil {
		return fmt.Errorf("failed to create milestone %q: %w", title, err)
	}
	return nil
}

// FindMilestone returns the number of the milestone with the given title, or 0.
func (c *Client) FindMilestone(ctx context.Context, title string) (int, error) {
	opts := &github.MilestoneListOptions{State: "all", ListOptions: github.ListOptions{PerPage: 100}}
	for {
		milestones, resp, err := c.client.Issues.ListMilestones(ctx, c.owner, c.repo, opts)
		if err != nil {
			return 0, fmt.Errorf("failed to list milestones: %w", err)
		}
		for _, m := range milestones {
			if m.GetTitle() == title {
				return m.GetNumber(), nil
			}
		}
		if resp.NextPage == 0 {
			return 0, nil
		}
		opts.Page = resp.NextPage
	}
}

// CloseMilestone closes a milestone.
func (c *Client) CloseMilestone(ctx context.Context, number int) error {
	if _, _, err := c.client.Issues.UpdateMilestone(ctx, c.owner, c.repo, number, github.UpdateMilestoneRequest{State: new("closed")}); err != nil {
		return fmt.Errorf("failed to close milestone %d: %w", number, err)
	}
	return nil
}

// GetPRsByMilestone returns all PRs assigned to a milestone.
func (c *Client) GetPRsByMilestone(ctx context.Context, milestoneNumber int) ([]PullRequest, error) {
	return c.pullRequestsFromIssues(ctx, &github.IssueListByRepoOptions{
		Milestone: strconv.Itoa(milestoneNumber),
		State:     "all",
	}, false)
}

// GetPRsByLabel returns all merged PRs with a specific label, newest first.
func (c *Client) GetPRsByLabel(ctx context.Context, label string) ([]PullRequest, error) {
	return c.pullRequestsFromIssues(ctx, &github.IssueListByRepoOptions{
		Labels: []string{label},
		State:  "closed",
	}, true)
}

func (c *Client) pullRequestsFromIssues(ctx context.Context, opts *github.IssueListByRepoOptions, mergedOnly bool) ([]PullRequest, error) {
	opts.ListOptions.PerPage = 100
	var prs []PullRequest
	for {
		issues, resp, err := c.client.Issues.ListByRepo(ctx, c.owner, c.repo, opts)
		if err != nil {
			return nil, fmt.Errorf("failed to list pull requests: %w", err)
		}
		for _, issue := range issues {
			if issue.PullRequestLinks == nil {
				continue
			}
			pr, _, err := c.client.PullRequests.Get(ctx, c.owner, c.repo, issue.GetNumber())
			if err != nil {
				return nil, fmt.Errorf("failed to get pull request #%d: %w", issue.GetNumber(), err)
			}
			if mergedOnly && pr.MergedAt == nil {
				continue
			}
			prs = append(prs, pullRequestFromGitHub(pr))
		}
		if resp.NextPage == 0 {
			break
		}
		opts.ListOptions.Page = resp.NextPage
	}
	sortNewestFirst(prs)
	return prs, nil
}

func sortNewestFirst(prs []PullRequest) {
	sort.SliceStable(prs, func(i, j int) bool { return prs[i].MergedAt > prs[j].MergedAt })
}

// CreateLabel creates a label if it doesn't exist.
func (c *Client) CreateLabel(ctx context.Context, name, color, description string) error {
	_, _, err := c.client.Issues.CreateLabel(ctx, c.owner, c.repo, github.CreateIssueLabelRequest{
		Name:        name,
		Color:       &color,
		Description: &description,
	})
	if err == nil {
		return nil
	}
	if hasStatus(err, http.StatusUnprocessableEntity) {
		if _, _, getErr := c.client.Issues.GetLabel(ctx, c.owner, c.repo, name); getErr == nil {
			return nil // already exists
		}
	}
	return fmt.Errorf("failed to create label %q: %w", name, err)
}

// RemoveLabelFromPR removes a label from a PR.
func (c *Client) RemoveLabelFromPR(ctx context.Context, prNumber int, label string) error {
	if _, err := c.client.Issues.RemoveLabelForIssue(ctx, c.owner, c.repo, prNumber, label); err != nil && !IsNotFound(err) {
		return fmt.Errorf("failed to remove label %q from PR #%d: %w", label, prNumber, err)
	}
	return nil
}

// CreateBranch creates a new branch from another branch.
func (c *Client) CreateBranch(ctx context.Context, branchName, sourceBranch string) error {
	ref, _, err := c.client.Git.GetRef(ctx, c.owner, c.repo, "heads/"+sourceBranch)
	if err != nil {
		return fmt.Errorf("failed to get source branch %q: %w", sourceBranch, err)
	}
	if _, _, err := c.client.Git.CreateRef(ctx, c.owner, c.repo, github.CreateRef{
		Ref: "refs/heads/" + branchName,
		SHA: ref.GetObject().GetSHA(),
	}); err != nil {
		return fmt.Errorf("failed to create branch %q: %w", branchName, err)
	}
	return nil
}

// BranchExists reports whether a branch exists.
func (c *Client) BranchExists(ctx context.Context, branchName string) (bool, error) {
	if _, _, err := c.client.Git.GetRef(ctx, c.owner, c.repo, "heads/"+branchName); err != nil {
		if IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to get branch %q: %w", branchName, err)
	}
	return true, nil
}

// DeleteBranch deletes a branch. A branch that is already gone is not an error.
func (c *Client) DeleteBranch(ctx context.Context, branchName string) error {
	if _, err := c.client.Git.DeleteRef(ctx, c.owner, c.repo, "heads/"+branchName); err != nil && !IsNotFound(err) {
		return fmt.Errorf("failed to delete branch %q: %w", branchName, err)
	}
	return nil
}

// GetPRsMergedToBranch returns PRs merged to a specific branch, newest first.
func (c *Client) GetPRsMergedToBranch(ctx context.Context, branchName string) ([]PullRequest, error) {
	opts := &github.PullRequestListOptions{
		State:       "closed",
		Base:        branchName,
		ListOptions: github.ListOptions{PerPage: 100},
	}
	var prs []PullRequest
	for {
		page, resp, err := c.client.PullRequests.List(ctx, c.owner, c.repo, opts)
		if err != nil {
			return nil, fmt.Errorf("failed to list PRs for branch %q: %w", branchName, err)
		}
		for _, pr := range page {
			// The list endpoint reports merged_at but not merged.
			if pr.MergedAt != nil {
				prs = append(prs, pullRequestFromGitHub(pr))
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	sortNewestFirst(prs)
	return prs, nil
}

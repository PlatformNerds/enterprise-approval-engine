package github

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/go-github/v94/github"
)

// AddSubIssue links an existing issue as a sub-issue of a parent issue.
func (c *Client) AddSubIssue(ctx context.Context, parentIssueNumber int, subIssueID int64) error {
	_, _, err := c.client.SubIssue.Add(ctx, c.owner, c.repo, int64(parentIssueNumber), github.SubIssueRequest{SubIssueID: subIssueID})
	if err != nil {
		return fmt.Errorf("failed to link sub-issue to issue #%d: %w", parentIssueNumber, err)
	}
	return nil
}

// GetParentIssue retrieves the parent of a sub-issue, or nil if it has none.
// A parent in a different repository is an error: only its number would match a
// local issue, and the two must not be confused.
func (c *Client) GetParentIssue(ctx context.Context, subIssueNumber int) (*Issue, error) {
	parent, _, err := c.client.SubIssue.GetParentIssue(ctx, c.owner, c.repo, int64(subIssueNumber))
	if err != nil {
		if IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get parent of issue #%d: %w", subIssueNumber, err)
	}
	issue := issueFromGitHub(parent)
	if local := c.owner + "/" + c.repo; issue.Repository != "" && !strings.EqualFold(issue.Repository, local) {
		return nil, fmt.Errorf("parent of issue #%d is in %s, not %s", subIssueNumber, issue.Repository, local)
	}
	return issue, nil
}

// CreateApprovalSubIssue creates a new issue and links it as a sub-issue of a parent.
func (c *Client) CreateApprovalSubIssue(ctx context.Context, parentIssueNumber int, opts CreateIssueOptions) (*Issue, error) {
	issue, err := c.CreateIssue(ctx, opts)
	if err != nil {
		return nil, err
	}
	if err := c.AddSubIssue(ctx, parentIssueNumber, issue.ID); err != nil {
		if closeErr := c.CloseIssue(ctx, issue.Number); closeErr != nil {
			return nil, fmt.Errorf("%w (and the orphaned issue could not be closed: %v)", err, closeErr)
		}
		return nil, err
	}
	return issue, nil
}

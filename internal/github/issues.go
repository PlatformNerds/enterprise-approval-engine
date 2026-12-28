package github

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v94/github"
)

// maxAssignees is GitHub's limit on assignees per issue.
const maxAssignees = 10

// Issue represents a GitHub issue.
type Issue struct {
	ID       int64
	Number   int
	Title    string
	Body     string
	State    string
	HTMLURL  string
	Labels   []string
	ClosedBy string
	// ClosedByID is the account ID of ClosedBy.
	ClosedByID int64
	ClosedAt   time.Time
	// Repository is the "owner/repo" the issue lives in, when GitHub reports it.
	Repository string
}

// IsOpen reports whether the issue is open.
func (i *Issue) IsOpen() bool { return i.State == "open" }

// IssueComment represents a comment on a GitHub issue.
type IssueComment struct {
	ID        int64
	NodeID    string // ID in the GraphQL API
	User      string
	UserID    int64
	Body      string
	CreatedAt time.Time
	UpdatedAt time.Time
	// Edited reports whether the text changed after it was posted. Anyone with
	// write access can edit other people's comments, so edited text proves
	// nothing about its author. Only CheckEdits fills it in.
	Edited bool
}

// CreateIssueOptions contains options for creating an issue.
type CreateIssueOptions struct {
	Title     string
	Body      string
	Labels    []string
	Assignees []string
}

// CreateIssue creates a new issue in the repository.
func (c *Client) CreateIssue(ctx context.Context, opts CreateIssueOptions) (*Issue, error) {
	assignees := opts.Assignees
	if len(assignees) > maxAssignees {
		assignees = assignees[:maxAssignees]
	}
	issue, _, err := c.client.Issues.Create(ctx, c.owner, c.repo, github.CreateIssueRequest{
		Title:     opts.Title,
		Body:      &opts.Body,
		Labels:    opts.Labels,
		Assignees: assignees,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create issue: %w", err)
	}
	return issueFromGitHub(issue), nil
}

// GetIssue retrieves an issue by number.
func (c *Client) GetIssue(ctx context.Context, number int) (*Issue, error) {
	issue, _, err := c.client.Issues.Get(ctx, c.owner, c.repo, number)
	if err != nil {
		return nil, fmt.Errorf("failed to get issue #%d: %w", number, err)
	}
	return issueFromGitHub(issue), nil
}

func (c *Client) updateIssue(ctx context.Context, number int, what string, req github.UpdateIssueRequest) error {
	if _, _, err := c.client.Issues.Update(ctx, c.owner, c.repo, number, req); err != nil {
		return fmt.Errorf("failed to %s issue #%d: %w", what, number, err)
	}
	return nil
}

// UpdateIssueBody updates the body of an issue.
func (c *Client) UpdateIssueBody(ctx context.Context, number int, body string) error {
	return c.updateIssue(ctx, number, "update body of", github.UpdateIssueRequest{Body: &body})
}

// UpdateIssueTitle updates the title of an issue.
func (c *Client) UpdateIssueTitle(ctx context.Context, number int, title string) error {
	return c.updateIssue(ctx, number, "update title of", github.UpdateIssueRequest{Title: &title})
}

// CloseIssue closes an issue.
func (c *Client) CloseIssue(ctx context.Context, number int) error {
	return c.updateIssue(ctx, number, "close", github.UpdateIssueRequest{State: new("closed")})
}

// ReopenIssue reopens a closed issue.
func (c *Client) ReopenIssue(ctx context.Context, number int) error {
	return c.updateIssue(ctx, number, "reopen", github.UpdateIssueRequest{State: new("open")})
}

// CreateComment adds a comment to an issue and returns it.
func (c *Client) CreateComment(ctx context.Context, number int, body string) (*IssueComment, error) {
	comment, _, err := c.client.Issues.CreateComment(ctx, c.owner, c.repo, number, github.IssueCommentRequest{Body: body})
	if err != nil {
		return nil, fmt.Errorf("failed to create comment on issue #%d: %w", number, err)
	}
	return new(commentFromGitHub(comment)), nil
}

// ListComments retrieves all comments on an issue, oldest first.
func (c *Client) ListComments(ctx context.Context, number int) ([]IssueComment, error) {
	var all []IssueComment
	opts := &github.IssueListCommentsOptions{ListOptions: github.ListOptions{PerPage: 100}}
	for {
		comments, resp, err := c.client.Issues.ListComments(ctx, c.owner, c.repo, number, opts)
		if err != nil {
			return nil, fmt.Errorf("failed to list comments for issue #%d: %w", number, err)
		}
		for _, comment := range comments {
			all = append(all, commentFromGitHub(comment))
		}
		if resp.NextPage == 0 {
			return all, nil
		}
		opts.Page = resp.NextPage
	}
}

// maxNodes is GitHub's limit on the nodes looked up in one GraphQL query.
const maxNodes = 100

// CheckEdits fills in which comments were edited. The REST API can't tell: its
// timestamps have a resolution of a second, so an edit in the second a comment
// was posted leaves no trace there. A comment whose history can't be read is an
// error, never a comment that was not edited.
func (c *Client) CheckEdits(ctx context.Context, comments []IssueComment) error {
	for batch := range slices.Chunk(comments, maxNodes) {
		if err := c.checkEdits(ctx, batch); err != nil {
			return fmt.Errorf("could not check whether comments were edited: %w", err)
		}
	}
	return nil
}

func (c *Client) checkEdits(ctx context.Context, comments []IssueComment) error {
	ids := make([]string, len(comments))
	for i := range comments {
		if ids[i] = comments[i].NodeID; ids[i] == "" {
			return fmt.Errorf("comment %d has no node ID", comments[i].ID)
		}
	}
	var data struct {
		Nodes []*struct {
			ID                  string     `json:"id"`
			LastEditedAt        *time.Time `json:"lastEditedAt"`
			IncludesCreatedEdit *bool      `json:"includesCreatedEdit"`
		} `json:"nodes"`
	}
	const query = `query($ids: [ID!]!) { nodes(ids: $ids) { ... on IssueComment { id lastEditedAt includesCreatedEdit } } }`
	if err := c.graphQL(ctx, query, map[string]any{"ids": ids}, &data); err != nil {
		return err
	}
	if len(data.Nodes) != len(comments) {
		return fmt.Errorf("asked for %d comments, got %d", len(comments), len(data.Nodes))
	}
	for i, node := range data.Nodes {
		if node == nil || node.ID != ids[i] || node.IncludesCreatedEdit == nil {
			return fmt.Errorf("no history for comment %d; it may have just been deleted", comments[i].ID)
		}
		comments[i].Edited = node.LastEditedAt != nil || *node.IncludesCreatedEdit ||
			!comments[i].UpdatedAt.Equal(comments[i].CreatedAt)
	}
	return nil
}

// AddReaction adds a reaction to an issue comment.
func (c *Client) AddReaction(ctx context.Context, commentID int64, reaction string) error {
	if _, _, err := c.client.Reactions.CreateIssueCommentReaction(ctx, c.owner, c.repo, commentID, reaction); err != nil {
		return fmt.Errorf("failed to add reaction to comment %d: %w", commentID, err)
	}
	return nil
}

func commentFromGitHub(c *github.IssueComment) IssueComment {
	return IssueComment{
		ID:        c.GetID(),
		NodeID:    c.GetNodeID(),
		User:      c.GetUser().GetLogin(),
		UserID:    c.GetUser().GetID(),
		Body:      c.GetBody(),
		CreatedAt: c.GetCreatedAt().Time,
		UpdatedAt: c.GetUpdatedAt().Time,
	}
}

func issueFromGitHub(issue *github.Issue) *Issue {
	labels := make([]string, 0, len(issue.Labels))
	for _, label := range issue.Labels {
		labels = append(labels, label.GetName())
	}
	repo := ""
	if _, after, ok := strings.Cut(issue.GetRepositoryURL(), "/repos/"); ok {
		repo = after
	}
	return &Issue{
		ID:         issue.GetID(),
		Number:     issue.GetNumber(),
		Title:      issue.GetTitle(),
		Body:       issue.GetBody(),
		State:      issue.GetState(),
		HTMLURL:    issue.GetHTMLURL(),
		Labels:     labels,
		ClosedBy:   issue.GetClosedBy().GetLogin(),
		ClosedByID: issue.GetClosedBy().GetID(),
		ClosedAt:   issue.GetClosedAt().Time,
		Repository: repo,
	}
}

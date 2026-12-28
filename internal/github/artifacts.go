package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/go-github/v94/github"
)

// Artifact is a document attached to an issue.
type Artifact struct {
	ID      int64
	Number  int // Within the issue
	Name    string
	Body    string
	Version int // Grows with every edit
	HTMLURL string
}

// CreateArtifact attaches a document to an issue and reads it back.
func (c *Client) CreateArtifact(ctx context.Context, issue int, kind, name, body string) (*Artifact, error) {
	created, _, err := c.client.Issues.CreateArtifact(ctx, c.owner, c.repo, issue, github.CreateIssueArtifactRequest{
		Type: &kind, Name: name, Body: body,
	})
	if err != nil {
		if IsNotFound(err) {
			return nil, fmt.Errorf("failed to attach %q: this GitHub server may not support issue artifacts yet: %w", name, err)
		}
		return nil, fmt.Errorf("failed to attach %q to issue #%d as an issue artifact: %w", name, issue, err)
	}
	a, err := c.GetArtifact(ctx, issue, created.Number)
	if err != nil {
		return nil, err
	}
	if a == nil || a.ID != created.ID {
		return nil, fmt.Errorf("artifact %q of issue #%d disappeared after it was created", name, issue)
	}
	return a, nil
}

// GetArtifact returns the current version of an artifact, or nil if it was deleted.
func (c *Client) GetArtifact(ctx context.Context, issue, number int) (*Artifact, error) {
	got, _, err := c.client.Issues.GetArtifact(ctx, c.owner, c.repo, issue, number)
	if err != nil {
		if IsNotFound(err) || hasStatus(err, http.StatusGone) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read artifact %d of issue #%d: %w", number, issue, err)
	}
	if got == nil || got.Artifact == nil {
		return nil, fmt.Errorf("artifact %d of issue #%d has no content", number, issue)
	}
	a := &Artifact{
		ID: got.Artifact.ID, Number: got.Artifact.Number, Name: got.Artifact.Name, Body: got.Artifact.Body,
		HTMLURL: got.Artifact.GetHTMLURL(),
	}
	for _, v := range got.Versions {
		a.Version = max(a.Version, v.Version)
	}
	if a.Version == 0 {
		// Without versions, an edit that was undone again would go unnoticed.
		return nil, errors.New("GitHub did not report a version for the artifact, so changes could not be detected")
	}
	return a, nil
}

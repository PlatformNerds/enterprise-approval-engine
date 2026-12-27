package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	mmsemver "github.com/Masterminds/semver/v3"
	"github.com/google/go-github/v94/github"
)

// CreateTagOptions contains options for creating a tag.
type CreateTagOptions struct {
	Name    string // Tag name (e.g., "v1.2.3")
	SHA     string // Commit SHA to tag (required)
	Message string // Tag message
}

// CreateTag creates a new annotated tag on an explicit commit. There is no
// fallback to a branch head: that would tag code nobody approved.
func (c *Client) CreateTag(ctx context.Context, opts CreateTagOptions) error {
	if opts.SHA == "" {
		return fmt.Errorf("refusing to create tag %s without a commit SHA", opts.Name)
	}
	message := opts.Message
	if message == "" {
		message = "Release " + opts.Name
	}

	tag, _, err := c.client.Git.CreateTag(ctx, c.owner, c.repo, github.CreateTag{
		Tag:     opts.Name,
		Message: message,
		Object:  opts.SHA,
		Type:    "commit",
		Tagger: &github.CommitAuthor{
			Name:  new("github-actions[bot]"),
			Email: new("41898282+github-actions[bot]@users.noreply.github.com"),
			Date:  &github.Timestamp{Time: time.Now()},
		},
	})
	if err != nil {
		return fmt.Errorf("failed to create tag object %s: %w", opts.Name, err)
	}

	if _, _, err := c.client.Git.CreateRef(ctx, c.owner, c.repo, github.CreateRef{
		Ref: "refs/tags/" + opts.Name,
		SHA: tag.GetSHA(),
	}); err != nil {
		return fmt.Errorf("failed to create tag reference %s: %w", opts.Name, err)
	}
	return nil
}

// TagCommit returns the commit a tag points to, or "" if the tag doesn't exist.
func (c *Client) TagCommit(ctx context.Context, name string) (string, error) {
	ref, _, err := c.client.Git.GetRef(ctx, c.owner, c.repo, "tags/"+name)
	if err != nil {
		if IsNotFound(err) {
			return "", nil
		}
		return "", fmt.Errorf("failed to look up tag %s: %w", name, err)
	}
	obj := ref.GetObject()
	if obj.GetType() != "tag" {
		return obj.GetSHA(), nil
	}
	tag, _, err := c.client.Git.GetTag(ctx, c.owner, c.repo, obj.GetSHA())
	if err != nil {
		return "", fmt.Errorf("failed to read tag %s: %w", name, err)
	}
	return tag.GetObject().GetSHA(), nil
}

// listTagNames returns every tag name in the repository.
func (c *Client) listTagNames(ctx context.Context) ([]string, error) {
	var names []string
	opts := &github.ListOptions{PerPage: 100}
	for {
		tags, resp, err := c.client.Repositories.ListTags(ctx, c.owner, c.repo, opts)
		if err != nil {
			return nil, fmt.Errorf("failed to list tags: %w", err)
		}
		for _, tag := range tags {
			names = append(names, tag.GetName())
		}
		if resp.NextPage == 0 {
			return names, nil
		}
		opts.Page = resp.NextPage
	}
}

// GetLatestTagWithPrefix returns the highest semver tag of the form
// prefix+X.Y.Z, or "" if there is none. The API's own order isn't semver order.
func (c *Client) GetLatestTagWithPrefix(ctx context.Context, prefix string) (string, error) {
	names, err := c.listTagNames(ctx)
	if err != nil {
		return "", err
	}
	return highestTag(names, prefix, nil), nil
}

// GetPreviousTag returns the highest semver tag below the given version number,
// among tags with any of the prefixes. If the version isn't semver, it returns
// the highest one.
func (c *Client) GetPreviousTag(ctx context.Context, version string, prefixes ...string) (string, error) {
	names, err := c.listTagNames(ctx)
	if err != nil {
		return "", err
	}
	below, err := mmsemver.StrictNewVersion(version)
	if err != nil {
		below = nil
	}
	var best *mmsemver.Version
	var bestName string
	for _, prefix := range prefixes {
		name := highestTag(names, prefix, below)
		if name == "" {
			continue
		}
		v := mmsemver.MustParse(strings.TrimPrefix(name, prefix))
		if best == nil || v.GreaterThan(best) {
			best, bestName = v, name
		}
	}
	return bestName, nil
}

func highestTag(names []string, prefix string, below *mmsemver.Version) string {
	var best *mmsemver.Version
	var bestName string
	for _, name := range names {
		rest, ok := strings.CutPrefix(name, prefix)
		if !ok {
			continue
		}
		v, err := mmsemver.StrictNewVersion(rest)
		if err != nil || (below != nil && !v.LessThan(below)) {
			continue
		}
		if best == nil || v.GreaterThan(best) {
			best, bestName = v, name
		}
	}
	return bestName
}

// DeleteTag deletes a tag by name. A tag that is already gone is not an error.
func (c *Client) DeleteTag(ctx context.Context, name string) error {
	if _, err := c.client.Git.DeleteRef(ctx, c.owner, c.repo, "tags/"+name); err != nil && !IsNotFound(err) {
		return fmt.Errorf("failed to delete tag %s: %w", name, err)
	}
	return nil
}

package github

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/go-github/v94/github"
)

// GetTeamMembers returns the logins of all members of a team.
// The team can be specified as "team-slug" or "org/team-slug".
func (c *Client) GetTeamMembers(ctx context.Context, team string) ([]string, error) {
	org, slug, ok := strings.Cut(team, "/")
	if !ok {
		org, slug = c.owner, team
	}
	// GitHub replaces periods in team names with hyphens
	slug = strings.ReplaceAll(slug, ".", "-")

	var members []string
	opts := &github.TeamListTeamMembersOptions{ListOptions: github.ListOptions{PerPage: 100}}
	for {
		page, resp, err := c.client.Teams.ListTeamMembersBySlug(ctx, org, slug, opts)
		if err != nil {
			switch {
			case IsNotFound(err):
				return nil, fmt.Errorf("team %s/%s not found, or the token cannot read it (GITHUB_TOKEN never can; use a GitHub App token with Organization Members: read): %w", org, slug, err)
			case IsForbidden(err):
				return nil, fmt.Errorf("the token cannot list members of team %s/%s (requires Organization Members: read): %w", org, slug, err)
			}
			return nil, fmt.Errorf("failed to list members of team %s/%s: %w", org, slug, err)
		}
		for _, m := range page {
			members = append(members, m.GetLogin())
		}
		if resp.NextPage == 0 {
			return members, nil
		}
		opts.Page = resp.NextPage
	}
}

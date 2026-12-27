package github

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/go-github/v94/github"
)

// Protection says what stands between write access and the default branch.
type Protection struct {
	Branch string
	// Unavailable means that the plan has no protected branches for this
	// repository. GitHub says that it has no environment secrets then either,
	// though they have been seen to work.
	Unavailable bool
	// Protected means there is a protection rule, or a ruleset that restricts
	// updates. It doesn't say how good it is.
	Protected bool
}

// DefaultBranchProtection looks up the protection of the default branch.
func (c *Client) DefaultBranchProtection(ctx context.Context) (Protection, error) {
	repo, _, err := c.client.Repositories.Get(ctx, c.owner, c.repo)
	if err != nil {
		return Protection{}, err
	}
	p := Protection{Branch: repo.GetDefaultBranch()}
	rules, _, err := c.client.Repositories.ListRulesForBranch(ctx, c.owner, c.repo, p.Branch, nil)
	if err != nil {
		// GitHub names the plan as the reason. Any other 403 is something else.
		var answer *github.ErrorResponse
		if repo.GetPrivate() && errors.As(err, &answer) && answer.Response.StatusCode == http.StatusForbidden && strings.Contains(answer.Message, "Upgrade to GitHub") {
			p.Unavailable = true
			return p, nil
		}
		return Protection{}, err
	}
	if len(rules.PullRequest) > 0 || len(rules.Update) > 0 {
		p.Protected = true
		return p, nil
	}
	branch, _, err := c.client.Repositories.GetBranch(ctx, c.owner, c.repo, p.Branch, 1)
	if err != nil {
		return Protection{}, err
	}
	p.Protected = branch.GetProtected()
	return p, nil
}

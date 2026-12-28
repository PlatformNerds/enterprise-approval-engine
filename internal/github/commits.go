package github

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"

	"github.com/google/go-github/v94/github"
)

// Commit represents a Git commit.
type Commit struct {
	SHA     string
	Message string
	Author  string
	URL     string
}

// PullRequest represents a GitHub pull request.
type PullRequest struct {
	Number   int
	Title    string
	Author   string
	URL      string
	MergedAt string
}

// CompareCommits returns the commits reachable from head but not from base.
func (c *Client) CompareCommits(ctx context.Context, base, head string) ([]Commit, error) {
	var commits []Commit
	opts := &github.ListOptions{PerPage: 100}
	for {
		comparison, resp, err := c.client.Repositories.CompareCommits(ctx, c.owner, c.repo, base, head, opts)
		if err != nil {
			return nil, fmt.Errorf("failed to compare commits between %s and %s: %w", base, head, err)
		}
		for _, rc := range comparison.Commits {
			author := rc.GetAuthor().GetLogin()
			if author == "" {
				author = rc.GetCommit().GetAuthor().GetName()
			}
			commits = append(commits, Commit{
				SHA:     rc.GetSHA(),
				Message: rc.GetCommit().GetMessage(),
				Author:  author,
				URL:     rc.GetHTMLURL(),
			})
		}
		if resp.NextPage == 0 {
			return commits, nil
		}
		opts.Page = resp.NextPage
	}
}

// PullRequestsFromCommits returns the pull requests that the commit messages
// say were merged. Requires pull-requests: read.
func (c *Client) PullRequestsFromCommits(ctx context.Context, commits []Commit) ([]PullRequest, error) {
	seen := map[int]bool{}
	var numbers []int
	for _, commit := range commits {
		if n := extractPRNumber(commit.Message); n > 0 && !seen[n] {
			seen[n] = true
			numbers = append(numbers, n)
		}
	}
	slices.Sort(numbers)

	var prs []PullRequest
	for _, n := range numbers {
		pr, _, err := c.client.PullRequests.Get(ctx, c.owner, c.repo, n)
		if err != nil {
			if IsNotFound(err) {
				continue // "(#12)" in a message can refer to an issue
			}
			return nil, fmt.Errorf("failed to get pull request #%d: %w", n, err)
		}
		prs = append(prs, pullRequestFromGitHub(pr))
	}
	return prs, nil
}

var prNumberPatterns = []*regexp.Regexp{
	regexp.MustCompile(`Merge pull request #(\d+)`),
	regexp.MustCompile(`\(#(\d+)\)`),
}

// extractPRNumber extracts a PR number from a commit message.
func extractPRNumber(message string) int {
	for _, re := range prNumberPatterns {
		if m := re.FindStringSubmatch(message); m != nil {
			if n, err := strconv.Atoi(m[1]); err == nil {
				return n
			}
		}
	}
	return 0
}

func pullRequestFromGitHub(pr *github.PullRequest) PullRequest {
	mergedAt := ""
	if pr.MergedAt != nil {
		mergedAt = pr.GetMergedAt().UTC().Format("2006-01-02T15:04:05Z")
	}
	return PullRequest{
		Number:   pr.GetNumber(),
		Title:    pr.GetTitle(),
		Author:   pr.GetUser().GetLogin(),
		URL:      pr.GetHTMLURL(),
		MergedAt: mergedAt,
	}
}

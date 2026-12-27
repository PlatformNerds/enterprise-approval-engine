// Package github provides a wrapper around the GitHub API for IssueOps operations.
package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/go-github/v94/github"
)

// Client wraps the GitHub API client with IssueOps-specific operations.
type Client struct {
	client *github.Client
	owner  string
	repo   string
}

// NewClient creates a new GitHub client from environment variables.
// The action's explicit `token` input wins over an ambient GITHUB_TOKEN.
func NewClient() (*Client, error) {
	token := os.Getenv("INPUT_TOKEN")
	if token == "" {
		token = os.Getenv("GITHUB_TOKEN")
	}
	if token == "" {
		return nil, fmt.Errorf("the token input (or GITHUB_TOKEN environment variable) is required")
	}

	repoFullName := os.Getenv("GITHUB_REPOSITORY")
	if repoFullName == "" {
		return nil, fmt.Errorf("GITHUB_REPOSITORY environment variable is required")
	}

	owner, repo, err := splitRepo(repoFullName)
	if err != nil {
		return nil, fmt.Errorf("invalid GITHUB_REPOSITORY: %w", err)
	}
	return NewClientWithToken(token, owner, repo)
}

// NewClientWithToken creates a new GitHub client with explicit parameters.
func NewClientWithToken(token, owner, repo string) (*Client, error) {
	return NewClientWithTokenAndRetry(token, owner, repo, DefaultRetryConfig())
}

// NewClientWithTokenAndRetry creates a new GitHub client with explicit parameters and retry config.
func NewClientWithTokenAndRetry(token, owner, repo string, retryConfig RetryConfig) (*Client, error) {
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.ResponseHeaderTimeout = 30 * time.Second

	opts := []github.ClientOptionsFunc{
		github.WithTransport(newRetryTransport(base, retryConfig)),
		github.WithAuthToken(token),
		github.WithUserAgent("enterprise-approval-engine"),
	}

	apiURL, serverURL, enterprise, err := enterpriseURLs(os.Getenv("GITHUB_SERVER_URL"), os.Getenv("GITHUB_API_URL"))
	if err != nil {
		return nil, err
	}
	if enterprise {
		opts = append(opts, github.WithEnterpriseURLs(apiURL, serverURL))
	}

	gh, err := github.NewClient(opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create GitHub client: %w", err)
	}
	return &Client{client: gh, owner: owner, repo: repo}, nil
}

// enterpriseURLs decides whether the runner belongs to a non-github.com server.
// The host is compared exactly: github.company.com must never be treated as
// github.com, or the enterprise token would be sent to the public API.
func enterpriseURLs(serverURL, apiURL string) (api, server string, enterprise bool, err error) {
	if serverURL == "" {
		return "", "", false, nil
	}
	u, err := url.Parse(serverURL)
	if err != nil || u.Hostname() == "" {
		return "", "", false, fmt.Errorf("invalid GITHUB_SERVER_URL %q", serverURL)
	}
	if strings.EqualFold(u.Hostname(), "github.com") {
		return "", "", false, nil
	}
	if apiURL == "" {
		apiURL = strings.TrimSuffix(serverURL, "/") + "/api/v3"
	}
	return apiURL, serverURL, true, nil
}

// Owner returns the repository owner.
func (c *Client) Owner() string { return c.owner }

// Repo returns the repository name.
func (c *Client) Repo() string { return c.repo }

// BaseURL returns the REST API base URL requests are sent to.
func (c *Client) BaseURL() string { return c.client.BaseURL() }

func hasStatus(err error, status int) bool {
	var ghErr *github.ErrorResponse
	return errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == status
}

// IsNotFound returns true if the error is, or wraps, a 404 Not Found error.
func IsNotFound(err error) bool { return hasStatus(err, http.StatusNotFound) }

// IsForbidden returns true if the error is, or wraps, a 403 Forbidden error.
func IsForbidden(err error) bool { return hasStatus(err, http.StatusForbidden) }

// IsTransient reports whether an error may go away by itself: an outage, a
// network problem or a rate limit, as opposed to a refusal.
func IsTransient(err error) bool {
	var answer *github.ErrorResponse
	if errors.As(err, &answer) && answer.Response != nil {
		return answer.Response.StatusCode >= 500 || answer.Response.StatusCode == http.StatusTooManyRequests
	}
	var limit *github.RateLimitError
	var secondary *github.AbuseRateLimitError
	var network *url.Error
	return errors.As(err, &limit) || errors.As(err, &secondary) || errors.As(err, &network) || errors.Is(err, io.ErrUnexpectedEOF)
}

// IsUnauthorized reports whether the token was not accepted at all.
func IsUnauthorized(err error) bool { return hasStatus(err, http.StatusUnauthorized) }

// GetFileContentsFromRepo fetches a file from the default branch of any
// repository given as "owner/repo" (used for external config).
func (c *Client) GetFileContentsFromRepo(ctx context.Context, repoFullName, path string) ([]byte, error) {
	owner, repo, err := splitRepo(repoFullName)
	if err != nil {
		return nil, err
	}
	content, _, _, err := c.client.Repositories.GetContents(ctx, owner, repo, path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get file %s from %s: %w", path, repoFullName, err)
	}
	if content == nil {
		return nil, fmt.Errorf("%s in %s is a directory, not a file", path, repoFullName)
	}
	decoded, err := content.GetContent()
	if err != nil {
		return nil, fmt.Errorf("failed to decode %s from %s: %w", path, repoFullName, err)
	}
	return []byte(decoded), nil
}

// CheckRepoReadable returns an error unless the token can see the repository.
// GitHub answers 404 both for "file missing" and "no access", so this is what
// tells the two apart.
func (c *Client) CheckRepoReadable(ctx context.Context, repoFullName string) error {
	owner, repo, err := splitRepo(repoFullName)
	if err != nil {
		return err
	}
	if _, _, err := c.client.Repositories.Get(ctx, owner, repo); err != nil {
		return fmt.Errorf("cannot read repository %s: %w", repoFullName, err)
	}
	return nil
}

func splitRepo(fullName string) (owner, repo string, err error) {
	owner, repo, ok := strings.Cut(fullName, "/")
	if !ok || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return "", "", fmt.Errorf("invalid repository %q (expected owner/repo)", fullName)
	}
	return owner, repo, nil
}

package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testClient returns a client whose requests go to the given handler.
func testClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.StripPrefix("/api/v3", h))
	t.Cleanup(srv.Close)
	t.Setenv("GITHUB_SERVER_URL", srv.URL)
	t.Setenv("GITHUB_API_URL", srv.URL+"/api/v3")
	c, err := NewClientWithToken("test-token", "owner", "repo")
	require.NoError(t, err)
	return c
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func TestClientHost(t *testing.T) {
	for name, tc := range map[string]struct{ server, api, want, graphql string }{
		"unset":                 {"", "", "https://api.github.com/", "https://api.github.com/graphql"},
		"public":                {"https://github.com", "https://api.github.com", "https://api.github.com/", "https://api.github.com/graphql"},
		"ghes named github.*":   {"https://github.company.com", "https://github.company.com/api/v3", "https://github.company.com/api/v3/", "https://github.company.com/api/graphql"},
		"ghes without api url":  {"https://github.company.com", "", "https://github.company.com/api/v3/", "https://github.company.com/api/graphql"},
		"ghes suffix lookalike": {"https://notgithub.com", "", "https://notgithub.com/api/v3/", "https://notgithub.com/api/graphql"},
		"data residency":        {"https://acme.ghe.com", "https://api.acme.ghe.com", "https://api.acme.ghe.com/", "https://api.acme.ghe.com/graphql"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GITHUB_SERVER_URL", tc.server)
			t.Setenv("GITHUB_API_URL", tc.api)
			c, err := NewClientWithToken("x", "o", "r")
			require.NoError(t, err)
			assert.Equal(t, tc.want, c.BaseURL())
			assert.Equal(t, tc.graphql, c.graphQLURL())
		})
	}
}

func TestNewClient_InputTokenWins(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		respond(w, 200, map[string]any{"number": 1})
	}))
	defer srv.Close()
	t.Setenv("GITHUB_SERVER_URL", srv.URL)
	t.Setenv("GITHUB_API_URL", "")
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	t.Setenv("GITHUB_TOKEN", "ambient")
	t.Setenv("INPUT_TOKEN", "explicit")
	c, err := NewClient()
	require.NoError(t, err)
	_, err = c.GetIssue(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, "Bearer explicit", auth)
}

func TestCheckEdits(t *testing.T) {
	at := time.Now()
	for name, tc := range map[string]struct {
		answer string
		edited bool
		err    string
	}{
		"untouched":           {`{"data":{"nodes":[{"id":"a","lastEditedAt":null,"includesCreatedEdit":false}]}}`, false, ""},
		"edited":              {`{"data":{"nodes":[{"id":"a","lastEditedAt":"2026-01-02T03:04:05Z","includesCreatedEdit":false}]}}`, true, ""},
		"creation was edited": {`{"data":{"nodes":[{"id":"a","lastEditedAt":null,"includesCreatedEdit":true}]}}`, true, ""},
		"error":               {`{"data":{"nodes":[{"id":"a","lastEditedAt":null,"includesCreatedEdit":false}]},"errors":[{"message":"no access"}]}`, false, "no access"},
		"gone":                {`{"data":{"nodes":[null]}}`, false, "no history"},
		"not a comment":       {`{"data":{"nodes":[{}]}}`, false, "no history"},
		"other comment":       {`{"data":{"nodes":[{"id":"b","includesCreatedEdit":false}]}}`, false, "no history"},
		"unknown field":       {`{"data":{"nodes":[{"id":"a"}]}}`, false, "no history"},
		"nothing":             {`{}`, false, "got 0"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api/graphql", r.URL.Path)
				_, _ = w.Write([]byte(tc.answer))
			}))
			defer srv.Close()
			t.Setenv("GITHUB_SERVER_URL", srv.URL)
			t.Setenv("GITHUB_API_URL", srv.URL+"/api/v3")
			c, err := NewClientWithToken("x", "o", "r")
			require.NoError(t, err)
			comments := []IssueComment{{ID: 1, NodeID: "a", CreatedAt: at, UpdatedAt: at}}
			err = c.CheckEdits(context.Background(), comments)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.edited, comments[0].Edited)
		})
	}
	later := `{"data":{"nodes":[{"id":"a","lastEditedAt":null,"includesCreatedEdit":false}]}}`
	c := testClient(t, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(later)) }))
	defer srv.Close()
	t.Setenv("GITHUB_SERVER_URL", srv.URL)
	t.Setenv("GITHUB_API_URL", srv.URL+"/api/v3")
	moved, err := NewClientWithToken("x", "o", "r")
	require.NoError(t, err)
	comments := []IssueComment{{ID: 1, NodeID: "a", CreatedAt: at, UpdatedAt: at.Add(time.Second)}}
	require.NoError(t, moved.CheckEdits(context.Background(), comments))
	assert.True(t, comments[0].Edited, "timestamps that differ are still a sign of an edit")

	require.ErrorContains(t, c.CheckEdits(context.Background(), []IssueComment{{ID: 1}}), "node ID")
}

func TestIsNotFound_Wrapped(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		respond(w, 404, map[string]string{"message": "Not Found"})
	})
	_, err := c.GetFileContentsFromRepo(context.Background(), "org/.github", "approvals.yml")
	require.Error(t, err)
	assert.True(t, IsNotFound(fmt.Errorf("outer: %w", err)))
	assert.False(t, IsForbidden(err))
}

func tagServer(tags ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		out := []map[string]string{}
		for _, t := range tags {
			out = append(out, map[string]string{"name": t})
		}
		respond(w, 200, out)
	}
}

func TestGetLatestTagWithPrefix_UsesSemverOrder(t *testing.T) {
	c := testClient(t, tagServer("v1.9.0", "v1.10.0", "dev-v9.0.0", "vnext", "v1", "2.0.0"))
	for prefix, want := range map[string]string{"v": "v1.10.0", "dev-v": "dev-v9.0.0", "": "2.0.0", "qa-": ""} {
		got, err := c.GetLatestTagWithPrefix(context.Background(), prefix)
		require.NoError(t, err)
		assert.Equal(t, want, got, "prefix %q", prefix)
	}
}

func TestGetPreviousTag(t *testing.T) {
	c := testClient(t, tagServer("v1.9.0", "v1.10.0", "v2.0.0", "1.9.5"))
	for version, want := range map[string]string{"2.0.0": "v1.10.0", "1.10.0": "1.9.5", "9.0.0": "v2.0.0", "": "v2.0.0", "0.1.0": ""} {
		got, err := c.GetPreviousTag(context.Background(), version, "v", "")
		require.NoError(t, err)
		assert.Equal(t, want, got, "version %q", version)
	}
}

func TestCreateTag_RequiresSHA(t *testing.T) {
	c := testClient(t, func(http.ResponseWriter, *http.Request) { t.Error("no request expected") })
	require.ErrorContains(t, c.CreateTag(context.Background(), CreateTagOptions{Name: "v1.0.0"}), "without a commit SHA")
}

func TestTagCommit_PeelsAnnotatedTags(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/git/ref/tags/v1.0.0":
			respond(w, 200, map[string]any{"object": map[string]string{"type": "tag", "sha": "TAGOBJ"}})
		case "/repos/owner/repo/git/tags/TAGOBJ":
			respond(w, 200, map[string]any{"object": map[string]string{"type": "commit", "sha": "COMMIT"}})
		default:
			respond(w, 404, map[string]string{})
		}
	})
	sha, err := c.TagCommit(context.Background(), "v1.0.0")
	require.NoError(t, err)
	assert.Equal(t, "COMMIT", sha)
	sha, err = c.TagCommit(context.Background(), "v2.0.0")
	require.NoError(t, err)
	assert.Empty(t, sha)
}

func TestListComments_Paginates(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") != "2" {
			w.Header().Set("Link", `<http://`+r.Host+`/api/v3/repos/owner/repo/issues/1/comments?page=2>; rel="next"`)
			respond(w, 200, []map[string]any{{"id": 1, "body": "a", "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z"}})
			return
		}
		respond(w, 200, []map[string]any{{"id": 2, "body": "b", "created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:01Z"}})
	})
	got, err := c.ListComments(context.Background(), 1)
	require.NoError(t, err)
	require.Len(t, got, 2)
}

func TestGetParentIssue(t *testing.T) {
	repo := ""
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if repo == "" {
			respond(w, 404, map[string]string{})
			return
		}
		respond(w, 200, map[string]any{"number": 7, "repository_url": "https://api.github.com/repos/" + repo})
	})
	parent, err := c.GetParentIssue(context.Background(), 2)
	require.NoError(t, err)
	assert.Nil(t, parent)

	repo = "Owner/Repo"
	parent, err = c.GetParentIssue(context.Background(), 2)
	require.NoError(t, err)
	assert.Equal(t, 7, parent.Number)

	repo = "elsewhere/repo"
	_, err = c.GetParentIssue(context.Background(), 2)
	require.ErrorContains(t, err, "elsewhere/repo")
}

func TestApproveEnvironmentDeployment_OnlyNamedEnvironment(t *testing.T) {
	var approved []any
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			approved = in["environment_ids"].([]any)
			respond(w, 200, []any{})
			return
		}
		respond(w, 200, []map[string]any{
			{"environment": map[string]any{"id": 1, "name": "staging"}},
			{"environment": map[string]any{"id": 2, "name": "production"}},
		})
	})
	ok, err := c.ApproveEnvironmentDeployment(context.Background(), 5, "staging", "ok")
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, []any{float64(1)}, approved)

	ok, err = c.ApproveEnvironmentDeployment(context.Background(), 5, "dev", "ok")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestGetPRsMergedToBranch_UsesMergedAt(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		respond(w, 200, []map[string]any{ // the list API has no "merged" field
			{"number": 1, "merged_at": "2026-01-01T00:00:00Z"},
			{"number": 2, "merged_at": nil},
		})
	})
	prs, err := c.GetPRsMergedToBranch(context.Background(), "release/1")
	require.NoError(t, err)
	require.Len(t, prs, 1)
	assert.Equal(t, 1, prs[0].Number)
}

func TestExtractPRNumber(t *testing.T) {
	for msg, want := range map[string]int{
		"Merge pull request #12 from a/b": 12,
		"feat: x (#34)":                   34,
		"fix #5":                          0,
		"(#99999999999999999999999)":      0,
	} {
		assert.Equal(t, want, extractPRNumber(msg), msg)
	}
}

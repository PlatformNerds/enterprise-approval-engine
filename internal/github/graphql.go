package github

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// graphQLURL returns the GraphQL endpoint next to the REST API. GitHub
// Enterprise Server has them at /api/v3 and /api/graphql.
func (c *Client) graphQLURL() string {
	base := c.client.BaseURL()
	if root, ok := strings.CutSuffix(base, "/api/v3/"); ok {
		return root + "/api/graphql"
	}
	return base + "graphql"
}

// graphQL runs a query and decodes its data. Any error in the answer is an
// error, even if it also has data.
func (c *Client) graphQL(ctx context.Context, query string, variables map[string]any, data any) error {
	req, err := c.client.NewRequest(ctx, http.MethodPost, c.graphQLURL(), map[string]any{"query": query, "variables": variables})
	if err != nil {
		return err
	}
	answer := struct {
		Data   any `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}{Data: data}
	if _, err := c.client.Do(req, &answer); err != nil {
		return err
	}
	if len(answer.Errors) > 0 {
		return errors.New(answer.Errors[0].Message)
	}
	return nil
}

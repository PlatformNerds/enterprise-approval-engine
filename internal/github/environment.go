package github

import (
	"context"
	"fmt"

	"github.com/google/go-github/v94/github"
)

// ApproveEnvironmentDeployment approves the pending deployment of one named
// environment for a workflow run. Other environments the run may be waiting on
// are left alone. It returns false if that environment isn't waiting.
//
// The token's user must be a required reviewer of the environment.
func (c *Client) ApproveEnvironmentDeployment(ctx context.Context, runID int64, environment, comment string) (bool, error) {
	pending, _, err := c.client.Actions.GetPendingDeployments(ctx, c.owner, c.repo, runID)
	if err != nil {
		return false, fmt.Errorf("failed to get pending deployments for run %d: %w", runID, err)
	}

	var ids []int64
	for _, p := range pending {
		if p.GetEnvironment().GetName() == environment {
			ids = append(ids, p.GetEnvironment().GetID())
		}
	}
	if len(ids) == 0 {
		return false, nil
	}

	_, _, err = c.client.Actions.PendingDeployments(ctx, c.owner, c.repo, runID, github.PendingDeploymentsRequest{
		EnvironmentIDs: ids,
		State:          "approved",
		Comment:        comment,
	})
	if err != nil {
		return false, fmt.Errorf("failed to approve environment %s for run %d: %w", environment, runID, err)
	}
	return true, nil
}

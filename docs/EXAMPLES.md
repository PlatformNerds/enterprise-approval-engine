# Examples

Each example is a complete file. Copy it to `.github/workflows/`, and set up the [signing key](../README.md#1-add-a-signing-key) first. Workflows that react to comments and issues only run from the default branch.

| File | Purpose |
|------|---------|
| [approvals-minimal.yml](../examples/approvals-minimal.yml) | The smallest useful config |
| [approvals.yml](../examples/approvals.yml) | A config that uses most settings |
| [approvals-with-templates.yml](../examples/approvals-with-templates.yml) | Tags and issue templates per environment |
| [request-approval.yml](../examples/workflows/request-approval.yml) | Opens a request |
| [handle-approvals.yml](../examples/workflows/handle-approvals.yml) | Processes votes, [sub-issues](PIPELINES.md#sub-issues), and requests that are closed |
| [check-environment.yml](../examples/workflows/check-environment.yml) | Tests that the signing key is [out of reach of other branches](PRIVATE_REPOSITORIES.md#check-the-environment) |

**Use one handler per repository.** `handle-approvals.yml`, `flow-a-handle-approvals.yml` and `flow-b-handle-approvals.yml` all answer the same events.

Two settings of the handlers are worth keeping:

- **`concurrency`** makes them take turns, for all requests of the repository. A request and its sub-issues share one state, and the event of a sub-issue does not say which request it belongs to. Without sub-issues, `group: approval-${{ github.event.issue.number }}` lets votes on different requests run at the same time. `queue: max` lets up to 100 runs wait; by default, GitHub cancels all but the newest one.
- **`if`** skips comments that can't be votes, so that they cost nothing. It lets some others through, such as "not now", which the action then ignores.

## Flow B: deploy once approved

Use this if approval issues are your only gate. It works on every plan, in public and private repositories, and is the best choice for private repositories without GitHub Enterprise. On GitHub Free, read about [its limits](PRIVATE_REPOSITORIES.md#github-free) first.

```text
flow-b-request-deployment.yml → issue → /approve
  → flow-b-handle-approvals.yml → flow-b-deploy.yml
```

1. Copy [flow-b-request-deployment.yml](../examples/workflows/flow-b-request-deployment.yml), [flow-b-handle-approvals.yml](../examples/workflows/flow-b-handle-approvals.yml) and [flow-b-deploy.yml](../examples/workflows/flow-b-deploy.yml).
2. Create `staging` and `production` environments without required reviewers. **Limit their deployment branches to the default branch**, or a workflow on another branch can use their secrets without any approval.
3. Bind the workflows in `approvals.yml` to them:

```yaml
workflows:
  staging-deploy:
    environment: staging
    require:
      - policy: dev-team
  production-deploy:
    environment: production
    require:
      - policy: production-gate
    on_approved:
      create_tag: true
```

The deploy workflow only takes the issue number. It reads the version, environment and commit from the signed approval, so starting it by hand cannot deploy anything that was not approved. It can deploy an approved request again.

The handler starts it when the last vote or sub-issue completes a request, so it works for pipelines too. A pipeline deploys once, at the end, and needs `environment` on its workflow.

## Flow A: required reviewers

> **Plan:** in a private repository, required reviewers need **GitHub Enterprise**. On Free, Pro and Team they only work in public repositories, so use [Flow B](#flow-b-deploy-once-approved).

Use this if your environments already have required reviewers. The deploy job waits at the environment, and approving the issue also approves the environment. If the request is denied, cancelled or expired, the environment is rejected, which ends the waiting run. An expired request is noticed at the next event on its issue.

1. Copy [flow-a-deploy-with-env-approval.yml](../examples/workflows/flow-a-deploy-with-env-approval.yml) and [flow-a-handle-approvals.yml](../examples/workflows/flow-a-handle-approvals.yml).
2. Create `staging` and `production` environments with required reviewers, and limit their deployment branches to the default branch.
3. Add `APPROVAL_SIGNING_KEY` to both, with the same value as in `approval-engine`.
4. Create a fine-grained token of one of the required reviewers, with access to this repository only and the permissions **Actions: read** and **Deployments: write**. Add it as `REVIEWER_PAT` to `approval-engine`. Whoever can read this token can approve deployments.

If an environment has **Prevent self-review** on, the token's owner cannot have started the deployment.

The deploy job checks the signed approval first, because reviewers can also approve the environment directly. GitHub cancels jobs that wait for more than 30 days.

## Blocking

[blocking-approval.yml](../examples/workflows/blocking-approval.yml) requests approval and waits in the same job. It is the simplest to set up, but has limits:

- **It costs money while it waits**: 240 minutes for 4 hours, in a private repository.
- **It ends after 6 hours**, GitHub's limit for a job on its runners. The default `timeout` of 72 hours is only of use on self-hosted runners.
- **Teams don't work for long.** `GITHUB_TOKEN` can't read them, and the token of a GitHub App expires after an hour. The wait then ends with an error. `GITHUB_TOKEN` lasts as long as the job, up to 24 hours.
- **It needs no handler, but then nothing follows the decision.** The job sees the votes itself, but only a handler closes the issue, posts comments or creates tags. Without one, the issue stays open and says pending. Pipelines and workflows with tags need a handler.
- **It uses the rate limit.** It looks once a minute, with several API calls. `GITHUB_TOKEN` has 1,000 calls an hour for the whole repository, so only a few jobs can wait at the same time. Outages of GitHub don't end the wait.

## Check before a deployment

Any job can verify an approval. This fails unless the request is approved, and is for this version and environment:

```yaml
- uses: PlatformNerds/enterprise-approval-engine@v1
  id: approval
  with:
    action: check
    issue_number: ${{ inputs.approval_issue }}
    version: ${{ inputs.version }}
    environment: production
    require_approved: true
    token: ${{ github.token }}
    state_signing_key: ${{ secrets.APPROVAL_SIGNING_KEY }}
```

Then check out `steps.approval.outputs.commit_sha`, so that you deploy the approved commit and not a newer one.

# Examples

Each example is a complete file. Copy it to `.github/workflows/`, and set up the [signing key](../README.md#1-add-a-signing-key) first. Workflows that react to comments and issues only run from the default branch.

| File | Purpose |
|------|---------|
| [approvals-minimal.yml](../examples/approvals-minimal.yml) | The smallest useful config |
| [approvals.yml](../examples/approvals.yml) | A config that uses most settings |
| [approvals-with-templates.yml](../examples/approvals-with-templates.yml) | Tags and issue templates per environment |
| [request-approval.yml](../examples/workflows/request-approval.yml) | Opens a request |
| [handle-approval-comment.yml](../examples/workflows/handle-approval-comment.yml) | Processes votes |
| [handle-sub-issue.yml](../examples/workflows/handle-sub-issue.yml) | Needed for [sub-issues](PIPELINES.md#sub-issues) |
| [handle-issue-close.yml](../examples/workflows/handle-issue-close.yml) | Cancels requests; needed for `on_closed` and `prevent_parent_close` |

**Use one comment handler per repository.** `handle-approval-comment.yml`, `flow-a-handle-approval-env.yml` and `flow-b-handle-approval.yml` all answer the same comments.

Every handler has a `concurrency` group with `queue: max`, so votes on a request are processed one at a time. Keep that setting: by default GitHub cancels all but the newest waiting run, which would drop votes.

## Flow B: deploy once approved

Use this if approval issues are your only gate. It works on every GitHub plan that has environments.

```text
flow-b-request-deployment.yml → issue → /approve
  → flow-b-handle-approval.yml → flow-b-deploy.yml
```

1. Copy [flow-b-request-deployment.yml](../examples/workflows/flow-b-request-deployment.yml), [flow-b-handle-approval.yml](../examples/workflows/flow-b-handle-approval.yml) and [flow-b-deploy.yml](../examples/workflows/flow-b-deploy.yml).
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

## Flow A: required reviewers

Use this if your environments already have required reviewers. The deploy job waits at the environment, and approving the issue also approves the environment.

1. Copy [flow-a-deploy-with-env-approval.yml](../examples/workflows/flow-a-deploy-with-env-approval.yml) and [flow-a-handle-approval-env.yml](../examples/workflows/flow-a-handle-approval-env.yml).
2. Create `staging` and `production` environments with required reviewers, and limit their deployment branches to the default branch.
3. Add `APPROVAL_SIGNING_KEY` to both, with the same value as in `approval-engine`.
4. Create a fine-grained token of one of the required reviewers, with access to this repository only and the permissions **Actions: read** and **Deployments: write**. Add it as `REVIEWER_PAT` to `approval-engine`. Whoever can read this token can approve deployments.

If an environment has **Prevent self-review** on, the token's owner cannot have started the deployment.

The deploy job checks the signed approval first, because reviewers can also approve the environment directly. GitHub cancels jobs that wait for more than 30 days.

## Blocking

[blocking-approval.yml](../examples/workflows/blocking-approval.yml) requests approval and waits in the same job. It is the simplest to set up and needs no comment handler, as long as the workflow is not a pipeline and creates no tag. The job uses runner minutes while it waits, and GitHub stops it after 6 hours.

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

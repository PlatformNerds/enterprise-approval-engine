# Pipelines

A pipeline takes one version through several stages, each with its own approvers, in one issue.

```yaml
version: 1

policies:
  developers:
    approvers: [dev1, dev2, dev3]
    min_approvals: 1
  qa-team:
    approvers: [qa1, qa2]
    min_approvals: 1
  sre:
    approvers: [sre1, sre2, security-lead]
    min_approvals: 2

workflows:
  deploy:
    description: Deploy to every environment
    pipeline:
      track_prs: true
      track_commits: true
      stages:
        - name: dev
          auto_approve: true
          on_approved: "DEV is ready."
        - name: qa
          policy: qa-team
          on_approved: "QA approved."
        - name: production
          policy: sre
          create_tag: true
          is_final: true
    on_approved:
      comment: "{{version}} is approved for every environment."
```

A pipeline has no `require`. Each stage is approved by its own policy.

## How stages work

- Stages are approved in order. When one is approved, the action posts a comment that starts the next.
- **An approval counts for one stage only.** Somebody who is in the policies of two stages has to approve twice, and approvals posted before a stage began do not count for it.
- A denial from anyone in the policy of the current stage, or of a later one, stops the whole pipeline.
- Each stage has the workflow's `timeout`.
- `status` becomes `approved` only after the last stage. Until then it is `pending`. When a stage is approved, `next_stage` is set and `stage_name` is the stage that was approved.

## Stage settings

| Key | Description |
|-----|-------------|
| `name` | Required and unique: letters, digits, `-` and `_` |
| `policy` | Who approves |
| `approvers` | Instead of a policy, a list of approvers who must all approve |
| `auto_approve` | Skip approval. Not allowed with `policy` or `approvers`, and at least one stage must need approval. |
| `create_tag` | [Tag](CONFIGURATION.md#tags) the commit when this stage is approved |
| `is_final` | Close the issue after this stage. Only for the last one. |
| `on_approved` | Comment to post. Supports the [same variables](CONFIGURATION.md#workflows) as other comments. |
| `environment` | Shown in sub-issues |
| `approval_mode` | Overrides the workflow's mode for this stage |

## Sub-issues

`approval_mode` sets where people approve:

| Mode | Description |
|------|-------------|
| `comments` | Comments on the request (default) |
| `sub_issues` | One sub-issue per stage |
| `hybrid` | Sub-issues, except for stages with `approval_mode: comments` |

```yaml
workflows:
  deploy:
    approval_mode: sub_issues
    sub_issue_settings:
      title_template: "Approve {{stage}} for {{version}}"
      labels: [approval-stage]
      auto_close_remaining: true
      protection:
        require_approval_comment: true
        prevent_parent_close: true
    pipeline:
      stages:
        - name: qa
          policy: qa-team
        - name: production
          policy: sre
          create_tag: true
          is_final: true
```

Approvers comment `/approve` on the sub-issue. Closing it then completes the stage. If the stage's policy is not met, or an earlier stage is still open, the action reopens the sub-issue and says why. Reopening the sub-issue of an approved stage takes the pipeline back to that stage; a tag that was created stays.

| Key | Default | Description |
|-----|---------|-------------|
| `title_template`, `body_template` | | Support `{{stage}}`, `{{version}}`, `{{workflow}}`, `{{environment}}` and `{{parent_issue}}` |
| `labels` | | Labels besides `approval-sub-issue` |
| `auto_close_remaining` | `false` | Close the other sub-issues when a stage is denied |
| `protection.require_approval_comment` | `true` | Count only comments. With `false`, an approver who closes the sub-issue approves it. **That includes merging a pull request that says "closes #12".** |
| `protection.prevent_parent_close` | `false` | Reopen the request if it is closed while pending. It can still be denied. |

This needs two more workflows: [handle-sub-issue.yml](../examples/workflows/handle-sub-issue.yml), and [handle-issue-close.yml](../examples/workflows/handle-issue-close.yml) for `prevent_parent_close`.

## Release contents

`track_prs` and `track_commits` list what is in the release, up to 50 of each. `release_strategy` says how to find it:

| Type | Contents |
|------|----------|
| `tag` | Everything since the previous version's tag (default) |
| `branch` | Commits on the release branch that are not on `base_branch`, and pull requests merged into the release branch |
| `label` | Merged pull requests with the release's label |
| `milestone` | Pull requests in the release's milestone, merged or not |

```yaml
workflows:
  deploy:
    pipeline:
      track_prs: true
      show_mermaid_diagram: false
      release_strategy:
        type: milestone
        milestone:
          pattern: "v{{version}}"
          close_after_release: true
        auto_create:
          enabled: true
          next_version: minor
      stages:
        - name: production
          policy: sre
          is_final: true
```

| Key | Default |
|-----|---------|
| `branch.pattern`, `branch.base_branch`, `branch.delete_after_release` | `release/{{version}}`, `main`, `false` |
| `label.pattern`, `label.remove_after_release` | `release:{{version}}`, `false` |
| `milestone.pattern`, `milestone.close_after_release` | `v{{version}}`, `false` |
| `auto_create.enabled`, `auto_create.next_version`, `auto_create.comment` | `false`, `patch` |

`auto_create` creates the next branch, label or milestone once the pipeline is approved. It does not open the next request, because an approval covers one commit and the next release does not have one yet.

The lists are only information for approvers. **What is approved is the commit shown in the issue**, whatever the strategy, so run the request workflow from the branch or tag you want to release.

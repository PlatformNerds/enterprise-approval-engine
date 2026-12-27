# Changelog

## v1.0.0

This release fixes ways to get approvals that nobody gave. **v0 is not safe to gate deployments with; please upgrade.** It is a breaking release, so read [Migrating from v0](#migrating-from-v0).

### Security

- Approval state is signed with `state_signing_key` and bound to the repository and issue. Pull request titles, commit messages, versions and edits to an issue can no longer forge it.
- Only an unedited vote from an eligible approver, on an open and undecided request, does anything. Before, any comment could finish or repeat an approval.
- An approval counts for one pipeline stage. Before, one approval could pass every later stage.
- Groups without eligible approvers are never satisfied. Before, zero of zero approvals was enough.
- Closing a sub-issue must meet the stage's policy, in order. Before, anyone who could close an issue could approve.
- Editing a comment within the second it was posted no longer goes unnoticed. The edit history is read through GraphQL.
- The policy is always read from the default branch as it is now. Before, re-running an old job used the policy in its checkout.
- Requests that a bot, an app or a schedule makes are refused, because the person behind them could approve them. `allow_bot_requestor` accepts them.
- The requestor and voters are also compared by account ID, so renaming an account doesn't get around the rules.
- An approval that is saved at the same moment as a denial is withdrawn.
- The action warns if people with write access can get around approvals, for example in private repositories on GitHub Free.
- A denial from any eligible approver stops the request, also for policies that use `from`, and in pipelines.
- Tags point to the commit that was requested. Before, they pointed to the head of the default branch at the time of approval.
- `check` follows pipeline stages, and no longer reports a pipeline as approved too early.
- A shared config that cannot be read is an error. Before, the local file was used.
- Only the requested environment is approved, not every environment the run waits for.
- Whoever re-runs a request job cannot approve that request.
- Closing an approved request no longer deletes its tag.
- Outputs cannot be used to inject other outputs, and versions are limited to safe characters.
- GitHub Enterprise Server hosts are compared exactly. Before, tokens for hosts such as `github.company.com` were sent to github.com.
- The example workflows verify the signed approval before deploying, pin actions to commits, and pass values to scripts through `env`.

### Added

- Inputs: `state_signing_key`, `allow_unsigned_state`, `require_approved`, `ref`, `environment`, `evidence` and `config_local_fallback`. `environment` was used before, but not declared.
- Outputs: `workflow`, `version`, `environment`, `commit_sha` and `evidence`, taken from the signed approval.
- `check` with `wait: true` really waits.
- Requests expire (`timeout`, 72 hours by default).
- `environment` in a workflow limits it to that environment.
- `/deny <reason>`.
- `ref` requests approval for another branch, tag or commit, so release branches work without giving them the signing key.
- One example handler for votes, sub-issues and closed requests. It works for pipelines with sub-issues in Flow A and Flow B too.
- A guide for [private repositories](docs/PRIVATE_REPOSITORIES.md): what each plan protects, and costs.
- Evidence: the `evidence` input attaches files to a request, and `required_evidence` demands them. If they change before approval, the request is cancelled.
- `require_slash_prefix`, `show_quick_actions` and `prevent_parent_close` now work.
- Teams work in pipelines.
- The issue shows approval progress as votes come in.
- Re-running a failed job finishes the steps that failed.
- Denying or closing a request rejects the waiting environment in Flow A, instead of leaving the run waiting for up to 30 days.

### Changed

- The action uses a prebuilt image for amd64 and arm64, instead of building one in every job.
- Go 1.27, go-github v94 and Alpine 3.25.

### Fixed

- Requests always have the `approval-required` label that the handlers look for.
- `auto_increment` starts from the highest version, not from the first tag in the list.
- Sub-issue mode no longer crashes without `sub_issue_settings`.
- Errors that were ignored are now reported.
- Tag prefixes other than `v` work with `start_version` and `auto_increment`.
- If the version from `auto_increment` was taken in the meantime, the next one is used.
- Release branches, labels and milestones are kept until the release is tagged.
- `check` with `wait: true` survives outages of GitHub, and looks once a minute.
- Pull requests merged into a release branch are found.
- `v{{version}}` in a pattern no longer becomes `vv1.2.3`.

### Removed

- Jira, deployment tracking and release notes. They were documented but never connected.
- `ES/README.md`, which described an older version, and old planning documents.

### Migrating from v0

Requests made with v0 cannot be finished with v1. Finish or close them first.

1. **Create the signing key** and add `state_signing_key` to every step that uses the action. See the [quick start](README.md#1-add-a-signing-key).
2. **Replace your workflows** with the [examples](docs/EXAMPLES.md). If you keep your own, add the `environment`, `concurrency` and `permissions` settings. All jobs that handle votes and sub-issues need the same `concurrency` group.
   Remove `actions/checkout` unless you need it for something else: the action reads the config through the API, which needs `contents: read`.
3. **Update `approvals.yml`.** Unknown keys are now errors:

   | v0 | v1 |
   |----|----|
   | `trigger.environment` | `environment` on the workflow. It is now enforced. |
   | `require` on a pipeline | Remove it. Each stage has its own policy. |
   | `only_assignee_can_close` | Remove it. It is always on. |
   | `semver.prefix`, `tag_prefix` | `on_approved.tagging.prefix` |
   | `semver.strategy`, `semver.auto` | `on_approved.tagging.auto_increment` |
   | `compare_from_tag`, `label.pending_label`, `auto_create.create_issue` | Remove them |
   | `auto_approve` together with `policy` | Keep one of them |
   | A policy name that is not defined | Fix it. It used to approve on any comment. |

4. **Check these inputs and outputs:**

   | v0 | v1 |
   |----|----|
   | `issue_action`, `closed_by`, `event_action` | Remove them. The action reads the issue from GitHub. |
   | `app_id`, `app_private_key` | Create a [token](docs/TEAM_SUPPORT.md) first. They never had an effect. |
   | `jira_*`, `include_jira_issues`, `create_deployment`, `deployment_environment*`, `previous_tag` | Remove them |
   | Output `parent_issue_number` | `issue_number` |
   | Outputs `jira_*`, `deployment_id`, `deployment_url`, `release_notes`, `commits_count` | Removed |

5. **Check these changes in behavior:**
   - Changes to `approvals.yml` only count once they are on the default branch.
   - Requests made by bots, apps or schedules fail. Set [`allow_bot_requestor`](docs/CONFIGURATION.md#requests-from-bots) on workflows that need them.
   - `start_version` must be a semantic version. Move other prefixes to `prefix`.
   - Requests expire after 72 hours. Set `defaults.timeout: 0` to turn that off.
   - Closing a sub-issue is not a vote unless `require_approval_comment: false` is set. Approvers comment `/approve` first.
   - Closing a pending request cancels it for good. Reopening the issue does not bring it back.
   - `status` can also be `ignored`, `cancelled`, `reopened` or `timeout`. It is `approved` only for the event that finished the request, so "if approved, deploy" runs once.
   - `config_repo` without a config file is an error. Set `config_local_fallback: true` for the old behavior.
   - Pipeline tags follow `on_approved.tagging`, so `1.2.3` is tagged `v1.2.3` by default.
   - Custom templates no longer have `.State`, `.Vars`, `.CommitsCount`, or the Jira and pipeline variables.

## v0.2.1 and earlier

See the [commit history](https://github.com/PlatformNerds/enterprise-approval-engine/commits/v0.2.1).

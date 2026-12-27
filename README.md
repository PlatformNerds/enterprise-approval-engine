# Enterprise Approval Engine

A GitHub Action that gates deployments through GitHub issues. A workflow requests approval, the action opens an issue, and approvers comment `/approve` or `/deny` on it. When the policy is met, the action tags the approved commit and tells your workflow to continue.

- **Policies**: 2 of 5 people, everyone, one team, or combinations such as "2 from platform and 1 from security"
- **Pipelines**: dev → qa → production, each stage with its own approvers
- **Sub-issues**: optionally one issue per stage
- **Tamper-evident**: the approval state in the issue is signed, and tags always point to the commit that was requested
- **Evidence**: attach a plan or test report; if it changes, the approval is void
- **Shared policies**: keep one config for many repositories
- **Private repositories**: works on every plan, but [what it can protect](#which-plan-do-you-need) depends on the plan

<table>
<tr>
<td width="50%"><img src="docs/images/issueops-list.png" alt="Issue list with approval requests"></td>
<td width="50%"><img src="docs/images/issueops-detail.jpeg" alt="Approval issue with stages and a pipeline diagram"></td>
</tr>
</table>

> Coming from v0? Read the [migration guide](CHANGELOG.md#migrating-from-v0) first. v1 needs a signing key and rejects config keys that v0 ignored.

## Which plan do you need?

Requests, votes, policies, pipelines and tags work on every plan. What differs is how well they hold against **your own colleagues with write access**:

| Repository | [Flow B](docs/EXAMPLES.md#flow-b-deploy-once-approved), pipelines, blocking | Signing key out of reach of other branches | Default branch can be protected | [Flow A](docs/EXAMPLES.md#flow-a-required-reviewers) |
|------------|:---:|:---:|:---:|:---:|
| Private, GitHub Free | Yes | Not promised, [check it](docs/PRIVATE_REPOSITORIES.md#check-the-environment) | **No** | No |
| Private, Pro or Team | Yes | Yes | Yes | No |
| Private, Enterprise | Yes | Yes | Yes | Yes |
| Public, any plan | Yes | Yes | Yes | Yes |

**In a private repository on GitHub Free, anyone with write access can forge an approval**, because nothing stops them from changing the workflows on the default branch. Approvals prevent mistakes there, but not a colleague who wants to get around them. The action warns about this. [Private repositories](docs/PRIVATE_REPOSITORIES.md) explains the options and what it costs to run.

## Quick start

### 1. Add a signing key

The action signs the approval state it keeps in each issue. Without that, anyone who can edit issues could forge an approval.

1. In **Settings → Environments**, create an environment named `approval-engine`. Under **Deployment branches and tags**, choose **Selected branches and tags** and add your default branch. Leave required reviewers off.
2. Add a generated key as its secret:

   ```bash
   openssl rand -hex 32 | gh secret set APPROVAL_SIGNING_KEY --env approval-engine
   ```

3. [Protect the default branch](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/about-rulesets) and require a pull request with a review. Private repositories on GitHub Free can't do this.

**In a private repository on GitHub Free**, GitHub's documentation says that environments are not available, but they have been seen to work. Do the steps above, then [check that the environment refuses other branches](docs/PRIVATE_REPOSITORIES.md#check-the-environment). If you can't create it, or the check fails, use a repository secret, which everyone with write access can read:

```bash
openssl rand -hex 32 | gh secret set APPROVAL_SIGNING_KEY
```

The example workflows work with both. On every other plan, never use a repository secret for this. See [SECURITY.md](SECURITY.md).

### 2. Say who approves

Create `.github/approvals.yml`:

```yaml
version: 1

policies:
  dev-team:
    approvers: [alice, bob, charlie]
    min_approvals: 2

workflows:
  production-deploy:
    environment: production
    require:
      - policy: dev-team
    on_approved:
      create_tag: true
      close_issue: true
```

### 3. Add the workflows

Copy these into `.github/workflows/`. They must be on the default branch to work.

| File | What it does |
|------|--------------|
| [request-approval.yml](examples/workflows/request-approval.yml) | Opens a request |
| [handle-approvals.yml](examples/workflows/handle-approvals.yml) | Processes votes, sub-issues, and requests that are closed |

If your repository or organization only allows selected actions, allow `PlatformNerds/enterprise-approval-engine@*`.

Run **Request Approval** from the Actions tab, then have two approvers comment `/approve` on the issue.

### 4. Deploy

| You want to | Use |
|-------------|-----|
| Start a deployment once approved. **Start here.** | [Flow B](docs/EXAMPLES.md#flow-b-deploy-once-approved) |
| Also use GitHub's required reviewers. Private repositories need Enterprise. | [Flow A](docs/EXAMPLES.md#flow-a-required-reviewers) |
| Keep one job waiting for approval, and pay for the time | [Blocking](docs/EXAMPLES.md#blocking) |
| Approve several environments in order | [Pipelines](docs/PIPELINES.md) |

A tag that is created with `GITHUB_TOKEN` does not start workflows that run on tag pushes. GitHub prevents that to avoid loops. Use Flow B, or a [GitHub App token](docs/TEAM_SUPPORT.md).

## Voting

| Vote | Comments that count |
|------|---------------------|
| Approve | `/approve`, `approve`, `approved`, `lgtm`, `yes` |
| Deny | `/deny`, `/deny <reason>`, `deny`, `denied`, `reject`, `rejected`, `no` |

- The vote must be the whole comment. Only `/deny` may be followed by a reason.
- An edited comment does not count. Post a new one.
- Whoever made the request cannot approve it, unless `allow_self_approval` is on.
- A person has to make the request. Runs started by a bot, an app or a schedule are [refused](docs/CONFIGURATION.md#requests-from-bots) by default.
- One denial from anyone in the policy stops the request, even if it has enough approvals.
- Requests expire after 72 hours by default.

## Inputs

| Input | Description | Default |
|-------|-------------|---------|
| `action` | **Required.** `request`, `check`, `process-comment`, `process-sub-issue-close` or `close-issue` | |
| `token` | **Required.** GitHub token. [Teams](docs/TEAM_SUPPORT.md) need a GitHub App token. | |
| `state_signing_key` | **Required**, unless `allow_unsigned_state` is on. At least 32 characters. | |
| `allow_unsigned_state` | Discouraged. Work without a key; anyone who can edit issues can then forge an approval. | `false` |
| `config_path` | Config file. It is read from the default branch, not from the checkout. | `.github/approvals.yml` |
| `config_repo` | Repository with a [shared config](docs/CONFIGURATION.md#shared-config) | |
| `config_local_fallback` | Use this repository's `config_path` if `config_repo` has no config file | `false` |
| `workflow` | `request`: workflow from the config (required). `check`: fail unless it matches. | |
| `version` | `request`: version to approve. `check`: fail unless it matches. | |
| `environment` | `request`: target environment. `check`: fail unless it matches. | |
| `ref` | `request`: branch, tag or full commit SHA to approve | [commit of the run](docs/PIPELINES.md#which-commit-is-approved) |
| `evidence` | `request`: [files for approvers](docs/CONFIGURATION.md#evidence), one `name=path` per line | |
| `track_pending_run` | `request`: remember this run, to approve its environment later | `false` |
| `issue_number` | `check`: the request (required). Closing actions use the issue in the event. | |
| `wait` | `check`: wait for a decision | `false` |
| `timeout` | `check`: how long to wait | `72h` |
| `require_approved` | `check`: fail unless approved | `false` |
| `approve_environment_deployment` | Also approve the environment a tracked run waits for, or reject it if the request is stopped | `false` |
| `environment_approval_token` | Token of a required reviewer of that environment | `token` |

## Outputs

| Output | Description |
|--------|-------------|
| `status` | `pending`, `approved`, `denied`, `timeout`, `cancelled`, `reopened`, or `ignored` if the event changed nothing |
| `message` | The reason, in one sentence |
| `issue_number`, `issue_url` | The request |
| `workflow`, `version`, `environment` | What was requested |
| `commit_sha` | The commit that was submitted for approval. Deploy this one. |
| `evidence` | SHA-256 of each evidence file, as a JSON object |
| `approvers`, `satisfied_group` | Who approved, and which policy they met |
| `denier` | Who denied |
| `tag`, `tag_deleted` | Tag that was created or deleted |
| `stage_name`, `next_stage`, `pipeline_complete` | Pipeline progress |
| `pending_run_id`, `environment_deployment_approved` | Flow A |

## Permissions

| Permission | Needed for |
|------------|------------|
| `issues: write` | Everything except `check`, which needs `read` |
| `contents: read` | Everything: the config is read from the default branch |
| `contents: write` | Creating and deleting tags and branches |
| `pull-requests: read` | `track_prs` |
| `pull-requests: write` | Removing release labels |

The action runs in a container, so it needs a Linux runner that can pull from `ghcr.io`. The image is public, so private repositories need no login for it.

### GitHub Enterprise Server

The action uses the API of the server it runs on. That is tested only against an imitation of such a server, **never against a real one**. The example workflows need changes, because the workflow syntax of GitHub Enterprise Server 3.23 has neither `queue` nor `deployment`:

```yaml
jobs:
  process:
    environment: approval-engine
    concurrency:
      group: approval-engine
      cancel-in-progress: false
```

Without `queue: max`, GitHub cancels all but the newest waiting run. Every run counts all votes, so usually nothing is lost. But if a request stays pending although it has enough votes, re-run the cancelled job.

## Documentation

- [Private repositories](docs/PRIVATE_REPOSITORIES.md): plans, limits and costs
- [Configuration](docs/CONFIGURATION.md): every setting
- [Pipelines](docs/PIPELINES.md): stages, sub-issues and release contents
- [Examples](docs/EXAMPLES.md): complete workflows
- [Teams](docs/TEAM_SUPPORT.md): GitHub App setup
- [Troubleshooting](docs/TROUBLESHOOTING.md)
- [Security](SECURITY.md): what is protected, and what is not
- [Architecture](ARCHITECTURE.md) and [releasing](ARCHITECTURE.md#releasing)
- [Changelog](CHANGELOG.md)

## License

[MIT](LICENSE)

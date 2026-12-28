# Configuration

The config lives in `.github/approvals.yml`. **The action always reads it from the default branch**, through the API, and never from the checkout. So changes only take effect once they are merged, also for requests that are already open, and the job needs `contents: read`. Unknown keys, undefined policies and settings that contradict each other are errors, so a typo cannot quietly weaken a policy.

For completion and checks in your editor, put this on the first line:

```text
# yaml-language-server: $schema=https://raw.githubusercontent.com/PlatformNerds/enterprise-approval-engine/main/schema.json
```

- [Defaults](#defaults)
- [Policies](#policies)
- [Workflows](#workflows)
- [Requests from bots](#requests-from-bots)
- [Evidence](#evidence)
- [Tags](#tags)
- [Issue templates](#issue-templates)
- [Versions](#versions)
- [Shared config](#shared-config)

The settings of `pipeline`, `approval_mode` and `sub_issue_settings` are in [Pipelines](PIPELINES.md).

## Defaults

```yaml
defaults:
  timeout: 72h
  allow_self_approval: false
  issue_labels: [deployment]
```

| Key | Default | Description |
|-----|---------|-------------|
| `timeout` | `72h` | How long a request can be approved. In a pipeline, each stage has this long. `0` means forever. |
| `allow_self_approval` | `false` | Let people approve their own requests. It also covers whoever re-ran the request job. |
| `issue_labels` | | Labels besides `approval-required`, which every request has |

## Policies

A policy is a reusable group of approvers. At least one is required. User names are not case-sensitive.

```yaml
policies:
  # Any 2 of 3
  dev-team:
    approvers: [alice, bob, charlie]
    min_approvals: 2

  # Everybody: all members of the team, and security-lead
  security-review:
    approvers: [team:security, security-lead]
    require_all: true
```

| Key | Default | Description |
|-----|---------|-------------|
| `approvers` | | Users, and teams as `team:slug` or `team:org/slug` ([setup](TEAM_SUPPORT.md)) |
| `min_approvals` | all | How many approvals are needed |
| `require_all` | `false` | Everyone must approve |

**If you set neither `min_approvals` nor `require_all`, everyone must approve.**

### Several sources

With `from`, each team or user has its own threshold:

```yaml
policies:
  production-gate:
    from:
      - team: platform-engineers
        min_approvals: 2
      - team: security
        min_approvals: 1
      - user: alice
    logic: and

  leads:
    from:
      - users: [tech-lead, product-lead, design-lead]
        min_approvals: 2
```

| Key | Default | Description |
|-----|---------|-------------|
| `team`, `user` or `users` | | Exactly one per source |
| `min_approvals` | `1` | Approvals needed from this source |
| `require_all` | `false` | Everyone in this source must approve |
| `logic` | | How this source combines with the next: `and` or `or` |

The policy's own `logic` combines all sources: `and` (default) or `or`. To mix them, set `logic` on the sources instead. `and` binds more tightly than `or`:

```yaml
policies:
  # (2 from security and 2 from platform) or alice
  complex-gate:
    from:
      - team: security
        min_approvals: 2
        logic: and
      - team: platform-engineers
        min_approvals: 2
        logic: or
      - user: alice
```

## Workflows

```yaml
workflows:
  production-deploy:
    description: Production deployment
    environment: production
    timeout: 24h
    require:
      - policy: dev-team
      - policy: security-review
      - approvers: [cto]
    issue:
      title: "Deploy {{version}} to {{environment}}"
      labels: [production]
      assignees_from_policy: true
    comment_settings:
      require_slash_prefix: true
    on_approved:
      create_tag: true
      close_issue: true
      comment: "{{version}} approved by {{approvers}}."
    on_denied:
      close_issue: true
      comment: "Denied by @{{denier}}."
    on_closed:
      delete_tag: true
      comment: "Cancelled."
```

| Key | Description |
|-----|-------------|
| `require` | Ways to approve. **Any one of them is enough.** Every workflow needs either this or `pipeline`. |
| `pipeline` | Stages that are approved in order. See [Pipelines](PIPELINES.md). |
| `environment` | The only environment that can be requested with this workflow. Set it: it stops an approval under a lenient workflow from being used for production. |
| `timeout` | Overrides `defaults.timeout` |
| `description` | Shown in the issue |
| `allow_bot_requestor` | Accept [requests from bots](#requests-from-bots). Default `false`. |
| `required_evidence` | Names of [evidence](#evidence) that every request must attach |

Each entry in `require` has either a `policy` or a list of `approvers`. `min_approvals` and `require_all` override the policy, unless it uses `from`.

**`issue`**

| Key | Default | Description |
|-----|---------|-------------|
| `title` | `Approval Required: <workflow> <version>` | Supports `{{version}}`, `{{environment}}` and `{{workflow}}` |
| `body`, `body_file` | | [Template](#issue-templates). Not for pipelines. |
| `labels` | | Extra labels |
| `assignees_from_policy` | `false` | Assign the users named in the policies. Teams are left out. |

**`comment_settings`**

| Key | Default | Description |
|-----|---------|-------------|
| `require_slash_prefix` | `false` | Count only `/approve` and `/deny` |
| `react_to_comments` | `true` | React to votes with 👍, 👎 or, if they do not count, 😕 |
| `show_quick_actions` | `true` | Show the commands in pipeline issues |

**`on_approved`, `on_denied` and `on_closed`**

| Key | In | Description |
|-----|----|-------------|
| `create_tag` | `on_approved` | [Tag](#tags) the approved commit |
| `tagging` | `on_approved` | How the tag is named |
| `close_issue` | `on_approved`, `on_denied` | Close the issue |
| `comment` | all | Supports `{{version}}`, `{{environment}}`, `{{workflow}}`, `{{approvers}}`, `{{satisfied_group}}`, `{{denier}}` and `{{tag}}` |
| `delete_tag` | `on_closed` | Delete the tag of a pipeline that is closed before every stage is approved. Tags of approved requests are never deleted. |

## Requests from bots

People can't approve what they requested. That only works if the action knows who made the request. So it refuses runs that hide the person:

- runs started by a bot or an app, for example with `gh workflow run` and `GITHUB_TOKEN`, through `repository_dispatch`, or re-run by a bot
- runs on a `schedule`
- runs after such a run, or after a chain of them (`workflow_run`)

If an automated release has to make requests, set `allow_bot_requestor: true` on that workflow. **Everyone who can start the automation can then approve the result**, so ask for at least two approvals. People who are known are still left out: whoever re-ran the job, for example.

The check is off with `allow_self_approval: true`. It can't recognize an ordinary user account that is used for automation.

## Evidence

A request can show approvers what they are deciding about, such as a plan or a test report. The action attaches each file to the issue as an [issue artifact](https://docs.github.com/en/rest/issues/artifacts).

```yaml
- uses: PlatformNerds/enterprise-approval-engine@v1
  with:
    action: request
    workflow: production-deploy
    version: ${{ inputs.version }}
    evidence: |
      plan=plan.txt
      test report=reports/tests.html
    token: ${{ github.token }}
    state_signing_key: ${{ secrets.APPROVAL_SIGNING_KEY }}
```

To refuse requests without it:

```yaml
workflows:
  production-deploy:
    required_evidence: [plan]
    require:
      - policy: dev-team
```

- **If evidence is edited or deleted before the request is approved, the request is cancelled**, even if the edit was undone. The action checks this at every vote, and at every stage of a pipeline. It does not check again after the request is approved.
- Files must be text, inside the workspace, and at most 1 MiB. GitHub does not document its own limit, which may be lower.
- `.md` files are shown as Markdown and `.html` files as HTML pages. Everything else is shown as plain text, so nothing in it can be hidden.
- Links are not supported, because what is behind a link can change without notice. For large files, such as an SBOM, attach a text file with the link and the digest.
- Whoever can read the issue can read the evidence. Plans can contain secrets, so check them first, above all in a public repository.
- To check that you deploy what was approved, compare the file with the `evidence` output of `check`: `{"plan":"<SHA-256>"}`.
- GitHub Enterprise Server needs a version with issue artifacts. On others, requests with evidence fail.

## Tags

Tags are annotated and always point to the commit the request was made for. The action never moves a tag: if it exists, the request fails.

```yaml
workflows:
  dev-deploy:
    require:
      - policy: dev-team
    on_approved:
      tagging:
        start_version: "0.1.0"
        auto_increment: patch
        env_prefix: "dev-"
```

| Key | Default | Description |
|-----|---------|-------------|
| `enabled` | `false` | Create a tag. Same as `create_tag`. |
| `start_version` | | First version, which also enables tagging. `v1.0.0` gives tags with a `v`, `1.0.0` without. |
| `prefix` | from `start_version`, else `v` | Put before the version, for example `release-` or `v`. Leave it out of `start_version`, which must be a semantic version, with or without a `v`. |
| `auto_increment` | | If a request has no version, use the latest tag and increase its `major`, `minor` or `patch` part |
| `env_prefix` | | Put before the version. The example creates `dev-0.1.0`, `dev-0.1.1` and so on. |

A workflow that creates tags needs a semantic version, unless it sets `start_version` or `auto_increment`.

With `auto_increment`, the version in the issue is a plan. If somebody else creates that tag before the request is approved, the action takes the next free version, tags the approved commit with it and says so in the issue. A version that was given in the request never changes.

## Issue templates

`issue.body`, or a file named in `issue.body_file` relative to `.github`, is a [Go template](https://pkg.go.dev/text/template). There is an [example](../examples/templates/deployment-promotion.md).

| Variable | Description |
|----------|-------------|
| `.Title`, `.Description`, `.Workflow` | From the config |
| `.Version`, `.PreviousVersion`, `.Environment` | Can be empty |
| `.Requestor` | User name, without `@` |
| `.CommitSHA`, `.CommitURL`, `.Branch` | The commit being approved |
| `.RepoURL`, `.RunURL` | Links |
| `.GroupsTable` | Policies and progress, as a Markdown table |
| `.Groups` | The same as a list, with `Name`, `Approvers`, `Required`, `Current`, `Satisfied`, `StatusEmoji` and `StatusText` |
| `.EvidenceTable` | Attached [evidence](#evidence), as a Markdown table. Can be empty. |
| `.ApprovalStatus` | `pending`, `approved`, `denied`, `expired` or `cancelled` |
| `.SlashOnly` | Whether only slash commands count |
| `.CreatedAt` | When the request was made |

Besides Go's own functions there are `upper`, `lower`, `title`, `slice`, `contains`, `replace`, `split`, `join` and `default`, for example `{{slice .CommitSHA 0 7}}` and `{{default "none" .Environment}}`.

The issue is rendered again as votes come in, so don't edit it by hand: edits are lost.

## Versions

```yaml
semver:
  validate: true
  allow_prerelease: true
```

| Key | Default | Description |
|-----|---------|-------------|
| `validate` | `false` | Reject versions that are not semantic versions |
| `allow_prerelease` | `false` | When validating, accept versions such as `1.0.0-rc.1` |

Without `validate`, a version can also be a date or a commit, using letters, digits and `. _ + / -`.

## Shared config

To keep policies out of reach of the repositories they apply to, put them in a central repository:

```yaml
- uses: PlatformNerds/enterprise-approval-engine@v1
  with:
    action: process-comment
    config_repo: my-org/.github
    token: ${{ steps.app-token.outputs.token }}
    state_signing_key: ${{ secrets.APPROVAL_SIGNING_KEY }}
```

The action reads `<repository>_approvals.yml` from the root of the central repository's default branch, and then `approvals.yml`. Use the same `config_repo` in every workflow.

`GITHUB_TOKEN` can only read other repositories if they are public, so a private config needs a [GitHub App token](TEAM_SUPPORT.md) with access to both repositories.

If there is no config, or the token cannot read it, the action fails. With `config_local_fallback: true` it uses `config_path` from the default branch of this repository when the central repository is readable but has no config file. The repository can then set its own policy, so only use that while migrating.

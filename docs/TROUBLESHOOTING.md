# Troubleshooting

The `message` output and the job log give the reason for every result. To see more, re-run the job with debug logging.

## Nothing happens after a comment

**No workflow run, or a skipped one?** Handlers only run from the default branch, and the examples only react to open issues with the `approval-required` label, and to comments that contain a word used for voting.

**Status `ignored`?** The `message` output says why. The action reacts with 😕 to a vote that does not count:

- The vote must be the [whole comment](../README.md#voting). "Approve once tests pass" is not a vote.
- Edited comments do not count. Post a new one.
- Whoever made the request, or re-ran its job, cannot approve it.
- In a pipeline, approvals posted before the stage began do not count.
- With sub-issues, approve on the stage's sub-issue.

**Status `pending`?** The policy needs more approvals. A policy with neither `min_approvals` nor `require_all` needs everyone.

## Errors

**`this run was started by ..., which hides the person behind it`**
A bot, an app or a schedule started the request. Start the workflow yourself, or read about [requests from bots](CONFIGURATION.md#requests-from-bots).

**Warning: `anyone with write access can ...`**
The plan or the settings of the repository let people with write access get around approvals. See [Private repositories](PRIVATE_REPOSITORIES.md).

**The run fails with "not allowed to deploy to approval-engine due to environment protection rules"**
That is the protection of the signing key at work. Run the workflow from the default branch. To request approval for another branch, use the [`ref` input](PIPELINES.md#which-commit-is-approved).

**The config is not found, although it is there**
It is read from the default branch, so merge it first. The job needs `contents: read`.

**`could not check whether comments were edited`**
The action could not read the edit history through GitHub's GraphQL API. It doesn't count votes without it. Re-run the job.

**`state_signing_key is required`**
The secret is missing or empty. If it is in the `approval-engine` environment, the job needs `environment: approval-engine`, and must run on a branch that the environment allows.

**`the approval state has an invalid signature`**
The state was edited, copied from another issue or signed with another key, or the repository was renamed or transferred. If the edit was not yours, treat it as an attempt to forge an approval. Close the issue and make a new request.

**`the approval state is not signed`**
The request was made with v0, or with `allow_unsigned_state`. Make a new one.

**`field ... not found in type`**
The config has an unknown key. Settings that were removed in v1 are explained in the message, and in the [migration guide](../CHANGELOG.md#migrating-from-v0).

**`team ... not found, or the token cannot read it`**
`GITHUB_TOKEN` cannot read teams. Use a [GitHub App token](TEAM_SUPPORT.md), and check the slug.

**`tag ... already exists`**
The action never moves a tag. Request another version. Versions from `auto_increment` are replaced by the next free one instead.

**`the decision (approved) is recorded, but follow-up steps failed`**
For example, the tag could not be created because `contents: write` is missing. Fix the cause and re-run the job. It continues with the steps that failed.

**`issue #... changed while it was being processed`**
Two jobs worked on the same request. Re-run the job, and check that your handlers have the `concurrency` settings of the [examples](EXAMPLES.md).

**`not deleting tag ...`**
Somebody moved the tag after it was created. Check it, and delete it by hand.

**The image cannot be pulled**
The runner needs access to `ghcr.io`, and must run Linux.

## The environment is not approved (Flow A)

- The request needs `track_pending_run: true` and an `environment`.
- `environment_approval_token` must belong to a required reviewer of that environment. `GITHUB_TOKEN` never works.
- With **Prevent self-review** on, that reviewer cannot be the one who started the deployment.
- In a private repository, required reviewers need GitHub Enterprise.
- The deploy job must already be waiting. If it is not, the log has a warning. Approve the environment on GitHub, or re-run the handler.

## A tag does not start a workflow

GitHub does not start workflows for tags created with `GITHUB_TOKEN`. Use [Flow B](EXAMPLES.md#flow-b-deploy-once-approved) or a [GitHub App token](TEAM_SUPPORT.md).

## Rate limits

The action waits and retries up to 5 times when GitHub limits it. If that is not enough, use a GitHub App token, which has its own limit. `GITHUB_TOKEN` has 1,000 calls an hour for the whole repository, and each job in [blocking mode](EXAMPLES.md#blocking) uses some every minute.

## Get help

[Open an issue](https://github.com/PlatformNerds/enterprise-approval-engine/issues) with your config, workflow and the error. Report security problems [privately](../SECURITY.md#report-a-vulnerability).

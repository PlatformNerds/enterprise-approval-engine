# Security

## Report a vulnerability

Use [private vulnerability reporting](https://github.com/PlatformNerds/enterprise-approval-engine/security/advisories/new). Please don't open a public issue. Only the latest major version gets security fixes.

## Set it up safely

1. **Keep `APPROVAL_SIGNING_KEY` in an environment** that only accepts the default branch. Do the same with `REVIEWER_PAT` and app private keys. Anyone who can push a branch can write a workflow that reads repository secrets.
2. **Protect the default branch** and require review for `.github/`. Whoever can change `approvals.yml` or a workflow there can change who approves. A [shared config](docs/CONFIGURATION.md#shared-config) moves the policy out of the repository.
3. **Limit the deployment branches** of every environment with production secrets to the default branch. Otherwise a workflow on another branch can deploy without asking the action.
4. **Verify before deploying**: `check` with `require_approved: true`, and deploy the `commit_sha` it returns.
5. **Protect release tags** with a ruleset, so that only the action can create them. If you use `delete_tag`, let it delete them too.
6. **Set `environment`** on each workflow in `approvals.yml`.
7. Keep the `concurrency` settings and `permissions` of the [examples](docs/EXAMPLES.md).

If the key leaks, replace it and make open requests again. State signed with the old key is then rejected.

`allow_unsigned_state: true` turns signatures off. Everyone with write access can then approve anything, by editing an issue. Only use it to try the action out.

## What is protected

| Attempt | Result |
|---------|--------|
| Edit the state in an issue, or copy it from another issue | Rejected: the signature does not match |
| Put a second state in the issue through a title or branch name | Escaped. More than one state is rejected. |
| Approve your own request, or re-run somebody else's and approve that | Not counted |
| Edit a comment into an approval | Not counted |
| Use an approval from an earlier stage | Not counted |
| Change evidence before approval, even for a moment | The request is cancelled |
| Close a sub-issue without being an approver | Reopened |
| Push new commits after approval | The tag and `commit_sha` stay on the requested commit |
| Remove a team's members so that nobody is left to approve | Never satisfied |
| Hide the shared config so that a local one is used | Fails, unless `config_local_fallback` is on |

## What is not protected

- **Administrators, and anyone who can change the default branch**, can change the policy, the workflows or the environments.
- **Restoring an old state.** Somebody with write access can put back an earlier state of the *same* issue, because its signature is still valid. This can return a pipeline to an earlier stage, or make a denied or cancelled request pending again. The votes are then counted again, so it does not replace a missing approval, and a denial that is still there denies the request again. But it can undo the reopening of a stage, and so bring back approvals that were withdrawn that way. Issues keep an edit history.
- **Deleted comments.** People with write access can delete any comment, including a denial that has not been processed yet. The issue's timeline shows the deletion.
- **Using an approval again.** An approved request stays approved, so the same version and commit can be deployed again.
- **Accounts.** The action trusts GitHub user names. A stolen account can vote.
- **Other evidence.** People with write access can attach more artifacts to an issue. Only those in the evidence table are checked, so approvers should open them from there.
- **Unsigned text.** Only the hidden state is signed. The visible text of an issue can be edited until it is next updated, so approvers should follow the commit link and not rely on the text alone.
- **Two jobs at once.** GitHub has no conditional update for issues. Without the `concurrency` settings, two jobs that write in the same moment can overwrite each other.

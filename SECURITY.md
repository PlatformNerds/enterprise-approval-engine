# Security

## Report a vulnerability

Use [private vulnerability reporting](https://github.com/PlatformNerds/enterprise-approval-engine/security/advisories/new). Please don't open a public issue. Only the latest major version gets security fixes.

## Set it up safely

1. **Keep `APPROVAL_SIGNING_KEY` in an environment** that only accepts the default branch. Do the same with `REVIEWER_PAT` and app private keys. Anyone who can push a branch can write a workflow that reads repository secrets.
2. **Protect the default branch** and require review for `.github/`. Whoever can push there can run a workflow that reads the signing key, or change who approves. A [shared config](docs/CONFIGURATION.md#shared-config) moves only the policy out of the repository.
3. **Limit the deployment branches** of every environment with production secrets to the default branch. Otherwise a workflow on another branch can deploy without asking the action.
4. **Verify before deploying**: `check` with `require_approved: true`, and deploy the `commit_sha` it returns.
5. **Protect release tags** with a ruleset, so that only the action can create them. If you use `delete_tag`, let it delete them too.
6. **Set `environment`** on each workflow in `approvals.yml`.
7. Keep the `concurrency` settings and `permissions` of the [examples](docs/EXAMPLES.md).

**Private repositories on GitHub Free can't do step 2, and GitHub doesn't promise steps 1 and 3.** There, everyone with write access can forge approvals. See [Private repositories](docs/PRIVATE_REPOSITORIES.md).

If the key leaks, replace it and make open requests again. State signed with the old key is then rejected.

`allow_unsigned_state: true` turns signatures off. Everyone who can edit or label issues can then approve anything, and that takes only triage access. Only use it to try the action out.

## Who could attack it

| Who | What they can do, with the setup above |
|-----|------------------|
| Outsiders | Nothing in a private repository. In a public one, comment on open requests. That starts jobs, and more than 100 waiting ones [can crowd out votes](#what-is-not-protected). |
| People with read access | The same as outsiders in a public repository |
| People with triage access | Also close requests, which cancels them, and change labels, which hides requests from the handlers |
| People with write access | Also edit and delete everybody's comments, start and re-run workflows, and deploy anything that was approved before. They can block or delay an approval, but not forge one. |
| Approvers who were removed | Nothing: votes are checked against the current policy on the default branch, also when an old job is re-run |
| Administrators, and whoever can push to the default branch | Everything |

## What is protected

| Attempt | Result |
|---------|--------|
| Edit the state in an issue, or copy it from another issue | Rejected: the signature does not match |
| Put a second state in the issue through a title or branch name | Escaped. More than one state is rejected. |
| Approve your own request, or re-run somebody else's and approve that | Not counted |
| Have a workflow, an app or a schedule make the request, and approve that | Refused, unless `allow_bot_requestor` is on |
| Edit somebody's comment into an approval, even within the second it was posted | Not counted. If GitHub can't tell whether a comment was edited, the job fails. |
| Re-run an old job, to use the policy of that time | The policy always comes from the default branch as it is now |
| Rename an account during a request to vote on it | Not counted: GitHub's account IDs are compared as well |
| Use an approval from an earlier stage, or close a stage's sub-issue before its turn | Not counted |
| Change evidence before approval, even for a moment | The request is cancelled |
| Close a sub-issue without being an approver | Reopened |
| Push new commits after approval | The tag and `commit_sha` stay on the requested commit |
| Remove a team's members so that nobody is left to approve | Never satisfied |
| Hide the shared config so that a local one is used | Fails, unless `config_local_fallback` is on |

## What is not protected

- **Automation accounts.** A bot is recognized by its account type. An ordinary user account that a team uses for automation looks like a person, and so does a personal token that somebody else uses. Whoever controls one can make a request with it and approve that themselves. Don't put such accounts in policies, and guard their tokens.
- **Who wrote the code.** Only the person who made the request can't approve it. The author of the change can.
- **One person in several groups.** With `from`, somebody who is in two teams counts for both. "1 from platform and 1 from security" can be one person.
- **Names in the policy.** `approvers` holds user names. If an approver renames or deletes their account, GitHub may give the name to someone else, who is then an approver. Remove people who leave. Teams don't have this problem.
- **Accounts.** A stolen account can vote.
- **Removed votes.** People with write access can delete any comment. They can also edit a denial that has not been processed yet into something else, which removes it. An edited comment that still is a denial still counts. The issue shows both.
- **Restoring an old state.** Somebody with write access can put back an earlier state of the *same* issue, because its signature is still valid. This can return a pipeline to an earlier stage, or make a denied or cancelled request pending again. The votes are then counted again, so it does not replace a missing approval, and a denial that is still there denies the request again. But it can undo the reopening of a stage, and so bring back approvals that were withdrawn that way. Issues keep an edit history.
- **Using an approval again.** An approved request stays approved forever. Anyone with write access can deploy that version and commit again, even an old one with known problems.
- **Old workflow files.** A re-run uses the workflow of the original run, for up to 30 days, and may use the old version of the action. After you fix a workflow, delete its old runs.
- **Two jobs at once.** GitHub has no conditional update for issues. The handlers share a `concurrency` group, so they take turns, and an approval is checked again after it was saved: if a denial came in, the denial wins. That second check leaves a gap of moments for jobs outside the group, such as `check` or your own.
- **Comment floods.** The handlers skip comments that can't be votes, but the filter only looks for words such as "no", also inside other words. GitHub keeps up to 100 waiting jobs and cancels more. All votes are counted each time, so a cancelled job matters only if it was the last one; vote again then. In a public repository, [limit who can comment](https://docs.github.com/en/communities/moderating-comments-and-conversations/limiting-interactions-in-your-repository) if this happens.
- **Other evidence.** People with write access can attach more artifacts to an issue. Only those in the evidence table are checked, so approvers should open them from there.
- **Unsigned text.** Only the hidden state is signed. The visible text of an issue can be edited until it is next updated, so approvers should follow the commit link and not rely on the text alone.
- **The image.** `action.yml` names the container image by its version. Pinning the action to a commit therefore doesn't pin the image: whoever can publish packages for PlatformNerds could replace it. See [Releasing](ARCHITECTURE.md#the-image-is-not-pinned) for the reason, and for a way to pin it yourself.

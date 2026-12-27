# Private repositories

The action works in private repositories on every plan. Two things differ from public ones: what the plan can protect, and that jobs are billed.

## What each plan protects

| In a private repository | Free | Pro, Team | Enterprise |
|---|---|---|---|
| Requests, votes, policies, pipelines, tags, evidence | Yes | Yes | Yes |
| [Environment secrets and deployment branches](https://docs.github.com/en/actions/reference/workflows-and-actions/deployments-and-environments) | Documented as unavailable, [seen to work](#check-the-environment) | Yes | Yes |
| [Protected branches](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches) and rulesets | **No** | Yes | Yes |
| [Organization secrets](https://docs.github.com/en/actions/how-tos/write-workflows/choose-what-workflows-do/use-secrets) | No | Yes | Yes |
| Required reviewers ([Flow A](EXAMPLES.md#flow-a-required-reviewers)) | No | No | Yes |
| Can someone **without** write access forge an approval? | No | No | No |
| Can someone **with** write access forge an approval? | **Yes** | Not with the full [quick start](../README.md#quick-start) | Not with the full quick start |

On Free, Pro and Team, use [Flow B](EXAMPLES.md#flow-b-deploy-once-approved). It needs no required reviewers.

"The full quick start" means the signing key in an environment that only accepts the default branch, **and** a protected default branch that requires reviews. One without the other does not help: whoever can push to the default branch can add a workflow there that reads the key. Limit the environments with your deployment credentials in the same way.

## Check the environment

GitHub's documentation says that private repositories on GitHub Free can't have environments, and that their rules and secrets are ignored. In December 2026 we tried it in one organization on GitHub Free: the environment could be created, a run on `main` got its secret, and a run on another branch was refused. **That is not a promise.** It is undocumented, may differ for your account, and may end at any time.

So test it. Copy [check-environment.yml](../examples/workflows/check-environment.yml) to `.github/workflows/` on a new branch named `check-environment`, and push that branch:

| Result | Meaning |
|--------|---------|
| The run fails without running a step: the branch "is not allowed to deploy to approval-engine" | The environment keeps other branches out |
| The step runs and reports `NOT PROTECTED` | The secrets are open to every branch. Check the environment's deployment branches. If they are right, your plan ignores them. |

Test the environments with your deployment credentials the same way, by changing `name` in the file. Repeat the check after changing plans, or after making a public repository private. The latter can switch the protection off. If it fails, treat the signing key as known to everyone with write access: use a new one, and read the next section.

## GitHub Free

Even if the environment works, **private repositories on GitHub Free have no protected branches**. Somebody with write access can therefore:

- push a workflow to the default branch that reads the signing key and forges an approval
- change the policy or the workflows there
- use the deployment credentials in the same way

No setting of this action prevents that. A working environment still helps: they must do it on the default branch, in view of everyone, instead of on a branch that nobody looks at. With a repository secret, any branch is enough.

Approvals still stop mistakes and keep a record, and they hold against people with read or triage access. So give write access to few people. Approvers don't need it.

On each request, the action prints a warning if GitHub says that the plan has no protected branches, or if the default branch isn't protected. It cannot see where the signing key is stored. **No warning does not mean that the key is safe.**

### Where else could the key be?

| Place | Available for private on Free | Who can get at it |
|-------|-----------|-----------------|
| Environment secret | Not promised | Everyone with write access, through the default branch |
| Repository secret | Yes | Everyone with write access, through any branch |
| Organization secret | No | |
| Behind a GitHub App | Yes | The same people: the app's own private key has to be stored somewhere too |
| Cloud secret store that trusts this repository through OIDC | Yes | The same people: they can run a workflow in it |
| Cloud secret store that trusts only a **reusable workflow in a separate repository** | Yes | Whoever can write to that separate repository |

**The simplest real fix is GitHub Team**, or Pro for a personal account.

### Without upgrading: a separate, locked repository

This is the strongest design we know of for GitHub Free. It needs a cloud provider that accepts GitHub's [OIDC tokens](https://docs.github.com/en/actions/reference/security/oidc). **We have not tested it.** GitHub's documentation names no plan limit for OIDC, nor for [sharing workflows between private repositories](https://docs.github.com/en/actions/how-tos/reuse-automations/share-with-your-organization).

The OIDC token of a job names the reusable workflow that the job comes from, in `job_workflow_ref`. A caller can't add steps to such a job. So if the cloud hands out secrets to that workflow only, write access to the calling repository is not enough.

1. Create a private repository, here `acme/approvals`, that only a few administrators can write to. Let your other repositories use its workflows, in **Settings → Actions → General → Access**.
2. Put the policy there as a [shared config](CONFIGURATION.md#shared-config).
3. Put the workflows that request, handle and deploy there, with `on: workflow_call`. Write `config_repo` and everything else that matters into them. Don't make it an input, because the caller chooses those.
4. Store the signing key in the cloud's secret store, with the private key of a [GitHub App](TEAM_SUPPORT.md) that can read `acme/approvals`. The deployment credentials belong behind the same trust. **If they stay in the calling repository, everything above is pointless.**
5. Let the cloud trust only these workflows on their default branch. AWS checks the `sub` claim, so [add `job_workflow_ref` to it](https://docs.github.com/en/actions/reference/security/oidc) first. Then require a value such as this. The exact form depends on the repository, so look at a real token.

   ```text
   repo:acme/app:job_workflow_ref:acme/approvals/.github/workflows/handle.yml@refs/heads/main
   ```

6. In the other repositories, call these workflows on the events that the [examples](EXAMPLES.md) use.
7. Test that a workflow in the calling repository can't get the secrets itself.

People with write access can still break this, for example by deleting the calling workflow or a comment. But they can't approve or deploy alone.

## What it costs

GitHub bills jobs in private repositories by the minute and [rounds each job up](https://docs.github.com/en/billing/reference/actions-runner-pricing). In December 2026, a minute on a standard Linux runner cost $0.006. GitHub Free included $12 a month, enough for 2,000 minutes. Self-hosted runners are not billed this way.

| What | Minutes, about |
|------|---------|
| A request | 1 |
| A comment on a request that could be a vote | 1 |
| Closing a request or a sub-issue | 1 |
| Verifying an approval in Flow B | 1, plus the deployment |
| Other comments and issues | 0, as the job is skipped |
| [Blocking](EXAMPLES.md#blocking), waiting for 4 hours | **240** |

## Access and permissions

- **Approvers need read access** to the repository, or they can't see the request.
- **Jobs need `contents: read`**, because the config is read from the default branch.
- **Evidence** needs `issues: write` and nothing else. Everyone who can read the repository can read it.
- **This action is public**, and private repositories can use it. If **Settings → Actions → General** only allows selected actions, add `PlatformNerds/enterprise-approval-engine@*`.
- **When somebody leaves**, remove them from the policy as well. Otherwise the votes they already gave on open requests still count. Teams update by themselves.

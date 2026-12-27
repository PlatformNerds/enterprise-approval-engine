# Teams

`GITHUB_TOKEN` cannot read team members. To use teams as approvers, give the action the token of a GitHub App.

## 1. Create the app

In your organization, go to **Settings → Developer settings → GitHub Apps → New GitHub App**. Turn off **Webhook → Active** and set these permissions:

| Permission | Access | Needed for |
|------------|--------|------------|
| Organization: Members | Read | Teams |
| Repository: Issues | Read and write | Everything |
| Repository: Contents | Read and write | Tags. Otherwise read. |
| Repository: Pull requests | Read | `track_prs`. Write, to remove release labels. |

The action uses one token for everything, so the app needs the repository permissions as well.

Create the app, note its **Client ID**, generate a private key, and install the app on your repositories.

## 2. Store the key

Add the private key to the `approval-engine` environment, next to the signing key, and the client ID as a repository variable:

```bash
gh secret set APPROVAL_APP_PRIVATE_KEY --env approval-engine < private-key.pem
gh variable set APPROVAL_APP_CLIENT_ID --body "the client ID"
```

## 3. Use the token

In each workflow that uses the action, create a token and pass it on. The job needs `environment: approval-engine` as in the [examples](EXAMPLES.md).

```yaml
steps:
  - id: app-token
    uses: actions/create-github-app-token@acaece7d8da19e4b5d04e168913c70a76932682e # v3.5.0
    with:
      client-id: ${{ vars.APPROVAL_APP_CLIENT_ID }}
      private-key: ${{ secrets.APPROVAL_APP_PRIVATE_KEY }}

  - uses: PlatformNerds/enterprise-approval-engine@v1
    with:
      action: process-comment
      token: ${{ steps.app-token.outputs.token }}
      state_signing_key: ${{ secrets.APPROVAL_SIGNING_KEY }}
```

A tag that is created with an app token does start workflows that run on tag pushes, unlike one created with `GITHUB_TOKEN`.

An app token expires after an hour, so [blocking mode](EXAMPLES.md#blocking) can't wait longer than that with teams.

On GitHub Free, a private repository can only protect the private key [as well as the signing key](PRIVATE_REPOSITORIES.md#github-free): everyone with write access can get at it, and the app's permissions with it.

## 4. Name the teams

Use the slug from the team's URL, `github.com/orgs/ORG/teams/SLUG`:

```yaml
policies:
  production:
    approvers:
      - team:sre
      - team:security
      - tech-lead
    min_approvals: 2
```

- Members of child teams count too.
- `team:org/slug` names a team of another organization. An app token only works for the organization it was created for, so this needs another kind of token.
- Membership is read when votes are processed. Someone who leaves the team before the request is approved no longer counts.
- With `require_all`, every member must approve. An empty team can never approve, nor can a team whose only member made the request. Somebody named directly in `approvers` is left out if they made the request, and the others decide.
- If a team cannot be read, the action fails. It does not skip the team.

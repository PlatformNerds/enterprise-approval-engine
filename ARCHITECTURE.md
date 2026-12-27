# Architecture

The action is one Go binary in a container. It runs once per event, keeps no server and stores its state in the issue itself.

```mermaid
flowchart LR
    R[request] -->|creates issue with signed state| I[(Issue)]
    C[process-comment] --> D
    S[process-sub-issue-close] --> D
    K[check] --> E
    D[decide] --> E[evaluate]
    E -->|reads votes| I
    D -->|1. save decision| I
    D -->|2. tag, environment, comment, close| G[GitHub]
```

| Package | Purpose |
|---------|---------|
| `cmd/action` | Reads inputs, runs one operation, writes outputs |
| `internal/action` | The operations |
| `internal/approval` | Recognizes votes and decides if a policy is met. No I/O. |
| `internal/config` | Parses and validates `approvals.yml` |
| `internal/github` | GitHub API client |
| `internal/semver` | Versions |
| `internal/fakegithub` | In-memory GitHub API for tests |

In `internal/action`, `request.go` creates requests, `operations.go` handles events, `decide.go` makes and carries out decisions, `state.go` signs state and `render.go` writes issue bodies.

## State

A hidden comment at the end of the issue body holds the request as JSON, with a signature:

```text
<!-- issueops-state:{"workflow":"deploy","commit_sha":"…",…} sig=v1:<HMAC-SHA256> -->
```

The signature covers the repository, the issue number and the JSON, so state cannot be edited or copied to another issue. The issue number is only known once the issue exists, so a request is created without state and signed in a second step. Until then it cannot be approved.

The state holds what was requested, how far it is, and which side effects are done. For evidence, it holds the version and digest of each artifact. **It never says who may approve.** That always comes from the config.

## Rules that must hold

1. **One decision path.** Comments, sub-issues and `check` all use `evaluate`. Only `apply` changes a request.
2. **Only a vote triggers a decision.** The comment that started the job must itself be an unedited vote from an eligible person. Edits are read through GraphQL, because the timestamps of the REST API miss an edit within the same second.
3. **Votes belong to one stage.** Approvals must have a higher comment ID than the comment that announced the stage. Comment IDs always grow, while timestamps can be equal.
4. **Denials win**, and an empty group is never satisfied.
5. **Decide, save, then act.** The decision is saved before any side effect, and each finished side effect is recorded in `done`. Re-running a failed job continues where it stopped, and nothing happens twice.
6. **Tags point to the requested commit**, never to the head of a branch, and are never moved.
7. **Fail closed.** An unreadable team, config, edit history or state is an error, not a vote or a default.
8. **Text from others is untrusted.** Titles, branch names and versions are escaped in Markdown, and outputs use random delimiters.
9. **The policy is that of the default branch now**, read through the API. A checkout can be old, as when a job is re-run.
10. **People are account IDs.** Names in the config are matched by name, but the requestor and voters are also compared by ID. Take both only from the REST API: GraphQL calls `github-actions[bot]` "github-actions".
11. **Never delete before the tag exists.** Release branches, labels and milestones are cleaned up last.

GitHub has no conditional update for issues. Handlers therefore take turns through one `concurrency` group, and before writing, the action checks that the state is still what it read. After saving an approval, and before doing anything about it, `confirm` reads the issue and its comments again. If there is a denial, it wins.

## Tests

```bash
go test -race ./...
```

`cmd/action/e2e_test.go` runs the action against `internal/fakegithub`. It can also test a binary (`EAE_BINARY=/path`) or an image (`EAE_IMAGE=name`). `docs_test.go` loads every example and every YAML block in the documentation.

## Releasing

`action.yml` names the exact image version, so a release starts with a change to it.

1. In a pull request, set `runs.image` in `action.yml` to the new version and add it to `CHANGELOG.md`. Merge it.
2. Tag that commit on `main`, for example `v1.2.0`, and push the tag.
3. The [release workflow](.github/workflows/release.yml) then checks that the tag matches `action.yml`, builds and pushes the image, checks that anyone can pull it and prints its digest, creates the GitHub release, and moves `v1`.

Between steps 1 and 3, `action.yml` on `main` names an image that does not exist yet. Users of `@v1` are not affected, because `v1` moves last.

**The first release** stops at the pull check, because new packages on ghcr.io are private. Make the package public in its settings, then re-run the failed jobs.

A prerelease such as `v1.2.0-rc.1` does the same but does not move `v1`.

### The image is not pinned

`action.yml` names the image by its version tag, which could be replaced on ghcr.io. It can't name the digest: the digest is only known after the image was built, but the image is built from the tagged commit, which already contains `action.yml`. Adding the digest afterwards would mean to release a commit other than the one that was tagged, or to build and push images before every release by hand.

To pin the image yourself, copy the digest from the summary of the release run, fork the repository or copy `action.yml`, and change its `image` line to `docker://ghcr.io/platformnerds/enterprise-approval-engine@sha256:<digest>`.

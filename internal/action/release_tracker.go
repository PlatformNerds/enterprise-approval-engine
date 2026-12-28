package action

import (
	"context"
	"fmt"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/github"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/semver"
)

// maxListed caps the pull requests and commits kept in an issue. More would not
// fit in the body.
const maxListed = 50

// releaseTracker finds and manages the contents of a release according to the
// configured strategy.
type releaseTracker struct {
	client   *github.Client
	strategy config.ReleaseStrategyConfig
	version  string
	commit   string // the commit that is approved
}

// tagPrefixes returns what may go before the version in the tags of a workflow.
func tagPrefixes(w *config.Workflow) []string {
	if prefix := w.OnApproved.Tagging.TagPrefix(); w.CreatesTag() && prefix != "v" && prefix != "" {
		return []string{prefix}
	}
	return []string{"v", ""}
}

// addReleaseContents records what the release contains, as far as the pipeline
// is configured to show it. Failures are returned: an empty list would tell
// approvers that nothing changed.
func (h *Handler) addReleaseContents(ctx context.Context, s *IssueState, w *config.Workflow) error {
	p := w.Pipeline
	if !p.TrackPRs && !p.TrackCommits {
		return nil
	}
	t := releaseTracker{client: h.client, strategy: p.ReleaseStrategy, version: s.Version, commit: s.CommitSHA}
	var prs []github.PullRequest
	var commits []github.Commit
	var err error

	switch p.ReleaseStrategy.GetType() {
	case config.StrategyBranch:
		prs, commits, err = t.byBranch(ctx)
	case config.StrategyLabel:
		prs, err = h.client.GetPRsByLabel(ctx, p.ReleaseStrategy.FormatLabelName(s.Version))
	case config.StrategyMilestone:
		var milestone int
		milestone, err = h.client.FindMilestone(ctx, p.ReleaseStrategy.FormatMilestoneName(s.Version))
		if err == nil && milestone == 0 {
			err = fmt.Errorf("milestone %q does not exist", p.ReleaseStrategy.FormatMilestoneName(s.Version))
		}
		if err == nil {
			prs, err = h.client.GetPRsByMilestone(ctx, milestone)
		}
	default:
		s.PreviousTag, err = h.client.GetPreviousTag(ctx, w.OnApproved.Tagging.Number(s.Version), tagPrefixes(w)...)
		if err == nil && s.PreviousTag != "" {
			commits, err = h.client.CompareCommits(ctx, s.PreviousTag, s.CommitSHA)
		}
		if err == nil && p.TrackPRs {
			prs, err = h.client.PullRequestsFromCommits(ctx, commits)
		}
	}
	if err != nil {
		return fmt.Errorf("failed to list the release contents (track_prs needs pull-requests: read, track_commits needs contents: read): %w", err)
	}

	if p.TrackPRs {
		shown := prs[:min(len(prs), maxListed)]
		s.OmittedPRs = len(prs) - len(shown)
		for _, pr := range shown {
			s.PRs = append(s.PRs, PRInfo{Number: pr.Number, Title: firstLine(pr.Title, 120), Author: pr.Author})
		}
	}
	if p.TrackCommits {
		// Comparisons list the oldest first; the newest are the ones to keep.
		shown := commits[max(0, len(commits)-maxListed):]
		s.OmittedCommits = len(commits) - len(shown)
		for _, c := range shown {
			s.Commits = append(s.Commits, CommitInfo{SHA: c.SHA, Message: firstLine(c.Message, 100)})
		}
	}
	return nil
}

func (t releaseTracker) byBranch(ctx context.Context) ([]github.PullRequest, []github.Commit, error) {
	branch := t.strategy.FormatBranchName(t.version)
	prs, err := t.client.GetPRsMergedToBranch(ctx, branch)
	if err != nil {
		return nil, nil, err
	}
	commits, err := t.client.CompareCommits(ctx, t.strategy.GetBaseBranch(), t.commit)
	return prs, commits, err
}

// cleanup tidies up after a finished release, as configured.
func (t releaseTracker) cleanup(ctx context.Context) error {
	switch t.strategy.GetType() {
	case config.StrategyBranch:
		if t.strategy.Branch.DeleteAfterRelease {
			branch := t.strategy.FormatBranchName(t.version)
			head, err := t.client.BranchHead(ctx, branch)
			if err != nil {
				return err
			}
			if head != "" && head != t.commit {
				Warn("branch %s has commits that were not released, so it was not deleted", branch)
				return nil
			}
			return t.client.DeleteBranch(ctx, branch)
		}
	case config.StrategyLabel:
		if t.strategy.Label.RemoveAfterRelease {
			label := t.strategy.FormatLabelName(t.version)
			prs, err := t.client.GetPRsByLabel(ctx, label)
			if err != nil {
				return err
			}
			for _, pr := range prs {
				if err := t.client.RemoveLabelFromPR(ctx, pr.Number, label); err != nil {
					return err
				}
			}
		}
	case config.StrategyMilestone:
		if t.strategy.Milestone.CloseAfterRelease {
			milestone, err := t.client.FindMilestone(ctx, t.strategy.FormatMilestoneName(t.version))
			if err != nil || milestone == 0 {
				return err
			}
			return t.client.CloseMilestone(ctx, milestone)
		}
	}
	return nil
}

// createNext creates the branch, label or milestone for the next release and
// returns a comment announcing it. It does nothing for the tag strategy.
func (t releaseTracker) createNext(ctx context.Context) (string, error) {
	if !t.strategy.IsAutoCreateEnabled() || t.strategy.GetType() == config.StrategyTag {
		return "", nil
	}
	next, err := semver.NextVersion(t.version, t.strategy.GetNextVersionStrategy())
	if err != nil {
		return "", fmt.Errorf("cannot work out the version after %q: %w", t.version, err)
	}

	var what string
	switch t.strategy.GetType() {
	case config.StrategyBranch:
		name := t.strategy.FormatBranchName(next)
		what = "branch `" + name + "`"
		head, err := t.client.BranchHead(ctx, name)
		if err != nil {
			return "", err
		}
		if head == "" {
			if err := t.client.CreateBranch(ctx, name, t.strategy.GetBaseBranch()); err != nil {
				return "", err
			}
		}
	case config.StrategyLabel:
		name := t.strategy.FormatLabelName(next)
		what = "label `" + name + "`"
		if err := t.client.CreateLabel(ctx, name, "0e8a16", "Release "+next); err != nil {
			return "", err
		}
	case config.StrategyMilestone:
		name := t.strategy.FormatMilestoneName(next)
		what = "milestone `" + name + "`"
		number, err := t.client.FindMilestone(ctx, name)
		if err != nil {
			return "", err
		}
		if number == 0 {
			if err := t.client.CreateMilestone(ctx, name, "Release "+next); err != nil {
				return "", err
			}
		}
	}
	if c := t.strategy.AutoCreate.Comment; c != "" {
		return expandVars(c, map[string]string{"version": next}), nil
	}
	return fmt.Sprintf("🚀 **Next release prepared:** %s (%s)", next, what), nil
}

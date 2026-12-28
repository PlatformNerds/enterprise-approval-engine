package action

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/approval"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/github"
)

// ProcessCommentInput contains inputs for the process-comment action.
type ProcessCommentInput struct {
	IssueNumber int
	CommentID   int64
	Environment EnvironmentApproval
}

// ProcessComment processes a comment on a request. Nothing happens unless that
// comment is itself a vote that counts: somebody else's remark must not trigger
// an approval that was already possible.
func (h *Handler) ProcessComment(ctx context.Context, input ProcessCommentInput) (*Result, error) {
	r, err := h.load(ctx, input.IssueNumber)
	if err != nil {
		return nil, err
	}
	env := input.Environment
	if r.state.recovering(input.CommentID) {
		return h.resume(ctx, r, env)
	}
	if r.state.Status != statusPending {
		return ignored(r, "The request is already %s.", r.state.Status), nil
	}
	if !r.issue.IsOpen() {
		return ignored(r, "The issue is closed."), nil
	}

	// Read the comment from the API: the event only has the text as it was.
	comments, err := h.client.ListComments(ctx, input.IssueNumber)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(comments, func(c github.IssueComment) bool { return c.ID == input.CommentID })
	if i < 0 {
		return ignored(r, "The comment no longer exists."), nil
	}
	comment := comments[i]
	engine, parser := h.engine(r.workflow, teamResolver{ctx, h})
	vote := parser.Parse(comment.Body)
	if !vote.IsVote() {
		return ignored(r, "The comment is not a vote."), nil
	}
	if err := h.client.CheckEdits(ctx, comments[i:i+1]); err != nil {
		return nil, err
	}
	if comments[i].Edited {
		h.react(ctx, r, comment.ID, "confused")
		return ignored(r, "The comment was edited; post a new one to vote."), nil
	}
	req, err := h.votes(ctx, r)
	if err != nil {
		return nil, err
	}
	allowed, reaction := engine.CanApprove, "+1"
	if vote.IsDenial {
		allowed, reaction = engine.CanDeny, "-1"
	}
	eligible, err := allowed(req, approval.Person{Login: comment.User, ID: comment.UserID})
	if err != nil {
		return nil, err
	}
	if !eligible {
		h.react(ctx, r, comment.ID, "confused")
		return ignored(r, "%s is not an eligible approver, or made the request.", comment.User), nil
	}
	if si := r.state.subIssueFor(r.stageName()); si != nil && vote.IsApproval {
		h.react(ctx, r, comment.ID, "confused")
		return ignored(r, "Stage %s is approved in sub-issue #%d.", si.Stage, si.IssueNumber), nil
	}

	if vote.IsApproval && comment.ID <= r.state.AfterComment {
		return ignored(r, "The comment was posted before stage %s began.", r.stageName()), nil
	}

	result, err := h.evaluate(ctx, r)
	if err != nil {
		return nil, err
	}
	if result.Status != approval.StatusTimeout && result.Status != approval.StatusCancelled {
		h.react(ctx, r, comment.ID, reaction)
	}
	return h.apply(ctx, r, result, comment.ID, env)
}

// ProcessSubIssue reacts to a sub-issue being closed or reopened. It goes by
// what the issue is now, so a delayed or repeated event does no harm.
func (h *Handler) ProcessSubIssue(ctx context.Context, number int, env EnvironmentApproval) (*Result, error) {
	sub, err := h.client.GetIssue(ctx, number)
	if err != nil {
		return nil, err
	}
	skipped := &Result{Status: ResultIgnored, IssueNumber: number, IssueURL: sub.HTMLURL, Message: "This is not an approval sub-issue."}
	parent, err := h.client.GetParentIssue(ctx, number)
	if err != nil {
		return nil, err
	}
	if parent == nil {
		return skipped, nil
	}
	r, err := h.load(ctx, parent.Number)
	if isNoState(err) {
		return skipped, nil
	}
	if err != nil {
		return nil, err
	}
	// The signed state says which sub-issues belong to the request. Being
	// linked is not enough, as anybody with triage access can link issues.
	i := slices.IndexFunc(r.state.SubIssues, func(si SubIssueInfo) bool { return si.IssueNumber == number })
	if i < 0 {
		return skipped, nil
	}
	info := &r.state.SubIssues[i]
	stage := slices.Index(r.state.Pipeline, info.Stage)

	decisionID := -int64(number) // Sub-issues have no comment; keep clear of comment IDs
	if !sub.IsOpen() && r.state.recovering(decisionID) {
		return h.resume(ctx, r, env)
	}
	if r.state.Status != statusPending {
		return ignored(r, "The request is already %s.", r.state.Status), nil
	}
	if !r.issue.IsOpen() {
		return ignored(r, "The parent issue is closed."), nil
	}

	if sub.IsOpen() {
		if stage >= r.state.CurrentStage {
			return ignored(r, "Stage %s is not approved yet.", info.Stage), nil
		}
		if err := h.rollback(ctx, r, stage); err != nil {
			return nil, err
		}
		res := r.result(ResultReopened, fmt.Sprintf("Stage %s needs approval again.", info.Stage))
		res.StageName, res.NextStage = info.Stage, info.Stage
		return res, nil
	}
	if stage < r.state.CurrentStage {
		return ignored(r, "Stage %s is already approved.", info.Stage), nil
	}

	// Closing it before the stage began was not a vote for the stage.
	if stage == r.state.CurrentStage && !r.workflow.SubIssueSettings.RequiresApprovalComment() && sub.ClosedAt.After(r.state.OpenedAt) {
		if err := h.countCloser(ctx, r, info, approval.Person{Login: sub.ClosedBy, ID: sub.ClosedByID}); err != nil {
			return nil, err
		}
	}
	result, err := h.evaluate(ctx, r)
	if err != nil {
		return nil, err
	}
	pending := result.Status == approval.StatusPending
	if early := stage > r.state.CurrentStage; pending || (early && result.Status == approval.StatusApproved) {
		reason := fmt.Sprintf("Stage %s still needs approval: %s.", strings.ToUpper(info.Stage),
			h.describeRequirement(r.workflow.Pipeline.Stages[stage].Requirement()))
		if early {
			reason = fmt.Sprintf("Stage %s can only be approved after stage %s.", strings.ToUpper(info.Stage), strings.ToUpper(r.stageName()))
		} else if r.workflow.SubIssueSettings.RequiresApprovalComment() {
			reason += " Comment `/approve`, then close this issue."
		}
		if err := h.save(ctx, r, result); err != nil {
			return nil, err
		}
		if err := h.client.ReopenIssue(ctx, number); err != nil {
			return nil, err
		}
		h.comment(ctx, number, "🔄 Reopened. "+reason)
		res := r.result(statusPending, reason)
		res.StageName = info.Stage
		return res, nil
	}
	if result.Status == approval.StatusDenied {
		info.Status = "denied"
	}
	return h.apply(ctx, r, result, decisionID, env)
}

// countCloser records closing the sub-issue as a vote, if the closer is eligible.
func (h *Handler) countCloser(ctx context.Context, r *request, info *SubIssueInfo, closer approval.Person) error {
	engine, _ := h.engine(r.workflow, teamResolver{ctx, h})
	req, err := h.votes(ctx, r)
	if err != nil {
		return err
	}
	eligible, err := engine.CanApprove(req, closer)
	if err != nil {
		return err
	}
	if eligible && !slices.ContainsFunc(info.Votes, closer.Is) {
		info.Votes = append(info.Votes, closer)
	}
	return nil
}

// CheckInput contains inputs for the check action.
type CheckInput struct {
	IssueNumber  int
	Wait         bool
	Timeout      time.Duration
	PollInterval time.Duration
	// Workflow, Version and Environment must match the request if they are set.
	Workflow, Version, Environment string
}

// Check reports where a request stands. It never changes anything. While it
// waits, it reads the policy again each time, and sits out outages.
func (h *Handler) Check(ctx context.Context, input CheckInput) (*Result, error) {
	deadline := h.now().Add(input.Timeout)
	for {
		res, err := h.check(ctx, input)
		if !input.Wait || (err == nil && res.Status != statusPending) {
			return res, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		over := !h.now().Before(deadline)
		switch {
		case github.IsUnauthorized(err):
			return nil, fmt.Errorf("the token is no longer valid (GitHub App tokens last one hour): %w", err)
		case err != nil && (over || !github.IsTransient(err)):
			return nil, err
		case err != nil:
			Warn("%v; trying again", err)
		case over:
			res.Status, res.Message = ResultTimeout, "Stopped waiting for approval."
			return res, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(input.PollInterval, max(deadline.Sub(h.now()), time.Millisecond))):
		}
		h.config = nil
	}
}

func (h *Handler) check(ctx context.Context, input CheckInput) (*Result, error) {
	h.teams = nil        // Membership can change while waiting
	if h.config == nil { // So can the policy
		if _, err := h.loadConfig(); err != nil {
			return nil, err
		}
	}
	r, err := h.load(ctx, input.IssueNumber)
	if err != nil {
		return nil, err
	}
	for _, m := range []struct{ name, want, got string }{
		{"workflow", input.Workflow, r.state.Workflow},
		{"version", input.Version, r.state.Version},
		{"environment", input.Environment, r.state.Environment},
	} {
		if m.want != "" && m.want != m.got {
			return nil, fmt.Errorf("issue #%d is for %s %q, not %q", input.IssueNumber, m.name, m.got, m.want)
		}
	}
	if r.state.Status != statusPending {
		return r.result(externalStatus(r.state.Status), "The request is "+r.state.Status+"."), nil
	}
	if !r.issue.IsOpen() {
		return r.result(statusCancelled, "The issue was closed before the request was approved."), nil
	}

	result, err := h.evaluate(ctx, r)
	if err != nil {
		return nil, err
	}
	status := string(result.Status)
	if result.Status == approval.StatusApproved && (r.workflow.IsPipeline() || r.workflow.CreatesTag()) {
		// Advancing a pipeline or creating the tag is up to the comment
		// handler. Until it has, the request is not finished.
		status = statusPending
	}
	message := "The request is " + status + "."
	if r.state.CancelReason != "" {
		message = r.state.CancelReason + " The request can no longer be approved."
	}
	res := r.result(status, message)
	res.Denier = result.Denier
	res.StageName = r.stageName()
	if status == statusApproved {
		res.Approvers, res.SatisfiedGroup = result.Approvers, result.SatisfiedGroup
	}
	return res, nil
}

// CloseIssue reacts to a request issue being closed.
func (h *Handler) CloseIssue(ctx context.Context, number int, env EnvironmentApproval) (*Result, error) {
	issue, err := h.client.GetIssue(ctx, number)
	if err != nil {
		return nil, err
	}
	if issue.IsOpen() {
		return &Result{Status: ResultIgnored, IssueNumber: number, IssueURL: issue.HTMLURL, Message: "The issue is open."}, nil
	}
	r, err := h.load(ctx, number)
	if isNoState(err) {
		return &Result{Status: ResultIgnored, IssueNumber: number, IssueURL: issue.HTMLURL, Message: "This is not an approval request."}, nil
	}
	if err != nil {
		return nil, err
	}
	s, onClosed := r.state, r.workflow.OnClosed
	if s.Status == statusApproved {
		return ignored(r, "The request was approved, so there is nothing to undo."), nil
	}
	if s.Status == statusPending && r.workflow.SubIssueSettings.PreventsParentClose() {
		if err := h.client.ReopenIssue(ctx, number); err != nil {
			return nil, err
		}
		h.comment(ctx, number, "🔄 Reopened: this request is still pending. Comment `/deny` to stop it.")
		return r.result(ResultReopened, "The request is still pending, so the issue was reopened."), nil
	}

	deleted, text := "", h.expand(onClosed.Comment, s)
	if onClosed.DeleteTag && s.isDone(stepTag) {
		commit, err := h.client.TagCommit(ctx, s.Tag)
		if err != nil {
			return nil, err
		}
		if commit != "" && commit != s.CommitSHA {
			return nil, fmt.Errorf("not deleting tag %s: it no longer points to %s", s.Tag, shortSHA(s.CommitSHA))
		}
		if err := h.client.DeleteTag(ctx, s.Tag); err != nil {
			return nil, err
		}
		deleted = s.Tag
		s.Tag = ""
		s.Done = slices.DeleteFunc(s.Done, func(d string) bool { return d == stepTag })
	}
	wasPending := s.Status == statusPending
	if wasPending {
		s.Status, s.CompletedAt = statusCancelled, h.timestamp()
	}
	if wasPending || deleted != "" {
		if err := h.save(ctx, r, nil); err != nil {
			return nil, err
		}
	}
	h.comment(ctx, number, text)
	if wasPending {
		// Only what a cancelled request calls for; its tag was dealt with above.
		if ok, err := h.releaseRun(ctx, r, env); err != nil {
			return r.result(statusCancelled, "The request is cancelled."), err
		} else if ok {
			fmt.Printf("Rejected the waiting deployment of run %d\n", s.PendingRunID)
		}
	}
	res := r.result(externalStatus(s.Status), "The request is "+s.Status+".")
	res.TagDeleted = deleted
	return res, nil
}

// releaseRun rejects the deployment that waits for a request that was closed.
func (h *Handler) releaseRun(ctx context.Context, r *request, env EnvironmentApproval) (bool, error) {
	if !env.Enabled || r.state.PendingRunID == 0 {
		return false, nil
	}
	return h.reviewEnvironment(ctx, r, env)
}

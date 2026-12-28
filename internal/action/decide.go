package action

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/approval"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/github"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/semver"
)

// This file is the only place that decides whether a request is approved. All
// operations go through evaluate and apply.

// votes returns what evaluate needs for the current stage, or for the whole
// request if it is not a pipeline.
func (h *Handler) votes(ctx context.Context, r *request) (*approval.Request, error) {
	req := &approval.Request{
		Config:     h.config,
		Require:    r.workflow.Require,
		Requestors: append([]approval.Person{{Login: r.state.Requestor, ID: r.state.RequestorID}}, r.state.AlsoRequestedBy...),
	}

	_, parser := h.engine(r.workflow, nil)
	// add collects the votes on one issue. Approvals must be newer than the
	// start of the stage: comment IDs grow across all issues, so comparing them
	// has none of the ties that timestamps have. Denials count from the start.
	add := func(issue int, approvals bool) error {
		comments, err := h.client.ListComments(ctx, issue)
		if err != nil {
			return err
		}
		comments = slices.DeleteFunc(comments, func(c github.IssueComment) bool {
			vote := parser.Parse(c.Body)
			return !vote.IsDenial && (!vote.IsApproval || !approvals || c.ID <= r.state.AfterComment)
		})
		if err := h.client.CheckEdits(ctx, comments); err != nil {
			return err
		}
		for _, c := range comments {
			req.Comments = append(req.Comments, toComment(c))
		}
		return nil
	}

	if !r.workflow.IsPipeline() {
		return req, add(r.issue.Number, true)
	}

	stages := r.workflow.Pipeline.Stages[r.state.CurrentStage:]
	req.Require = []config.Requirement{stages[0].Requirement()}
	for _, later := range stages[1:] {
		if !later.AutoApprove {
			req.DenyAlso = append(req.DenyAlso, later.Requirement())
		}
	}
	current := r.state.subIssueFor(stages[0].Name)
	if err := add(r.issue.Number, current == nil); err != nil {
		return nil, err
	}
	for _, stage := range stages {
		si := r.state.subIssueFor(stage.Name)
		if si == nil {
			continue
		}
		if err := add(si.IssueNumber, si == current); err != nil {
			return nil, err
		}
	}
	if current != nil {
		for _, user := range current.Votes {
			req.Comments = append(req.Comments, approval.Comment{User: user.Login, UserID: user.ID, Body: "/approve"})
		}
	}
	return req, nil
}

func toComment(c github.IssueComment) approval.Comment {
	return approval.Comment{ID: c.ID, User: c.User, UserID: c.UserID, Body: c.Body, Edited: c.Edited, CreatedAt: c.CreatedAt}
}

// evaluate decides where a pending request stands.
func (h *Handler) evaluate(ctx context.Context, r *request) (*approval.ApprovalResult, error) {
	expired, err := h.expired(r)
	if err != nil {
		return nil, err
	}
	if expired {
		return &approval.ApprovalResult{Status: approval.StatusTimeout}, nil
	}
	r.state.CancelReason, err = h.checkEvidence(ctx, r)
	if err != nil {
		return nil, err
	}
	if r.state.CancelReason != "" {
		return &approval.ApprovalResult{Status: approval.StatusCancelled}, nil
	}
	req, err := h.votes(ctx, r)
	if err != nil {
		return nil, err
	}
	engine, _ := h.engine(r.workflow, teamResolver{ctx, h})
	return engine.Evaluate(req)
}

func (h *Handler) expired(r *request) (bool, error) {
	timeout := h.config.TimeoutFor(r.workflow)
	if timeout == 0 {
		return false, nil
	}
	started, err := time.Parse(time.RFC3339, r.state.StageStartedAt)
	if err != nil {
		return false, fmt.Errorf("issue #%d has an invalid start time: %w", r.issue.Number, err)
	}
	return h.now().After(started.Add(timeout)), nil
}

// apply carries out a decision. The new state is saved before any side effect,
// so that no approval can cause one twice.
func (h *Handler) apply(ctx context.Context, r *request, result *approval.ApprovalResult, decisionID int64, env EnvironmentApproval) (*Result, error) {
	switch result.Status {
	case approval.StatusApproved:
		return h.approve(ctx, r, result, decisionID, env)
	case approval.StatusDenied:
		r.state.Denier = result.Denier
		stage := r.stageName()
		if err := h.complete(ctx, r, statusDenied, decisionID, result); err != nil {
			return nil, err
		}
		err := h.finish(ctx, r, env)
		res := r.result(statusDenied, "Denied by "+result.Denier+".")
		res.StageName = stage
		return res, err
	case approval.StatusTimeout:
		if err := h.complete(ctx, r, statusExpired, decisionID, result); err != nil {
			return nil, err
		}
		err := h.finish(ctx, r, env)
		return r.result(ResultTimeout, "The request expired before it was approved."), err
	case approval.StatusCancelled:
		if err := h.complete(ctx, r, statusCancelled, decisionID, result); err != nil {
			return nil, err
		}
		err := h.finish(ctx, r, env)
		return r.result(statusCancelled, r.state.CancelReason+" The request was cancelled."), err
	default:
		if err := h.save(ctx, r, result); err != nil {
			return nil, err
		}
		res := r.result(statusPending, "More approvals are needed.")
		res.StageName = r.stageName()
		return res, nil
	}
}

func (r *request) stageName() string {
	if !r.workflow.IsPipeline() || r.state.CurrentStage >= len(r.workflow.Pipeline.Stages) {
		return ""
	}
	return r.workflow.Pipeline.Stages[r.state.CurrentStage].Name
}

// complete records the final status of a request.
func (h *Handler) complete(ctx context.Context, r *request, status string, decisionID int64, result *approval.ApprovalResult) error {
	r.state.Status = status
	r.state.CompletedAt = h.timestamp()
	r.state.DecisionID = decisionID
	return h.save(ctx, r, result)
}

func (h *Handler) approve(ctx context.Context, r *request, result *approval.ApprovalResult, decisionID int64, env EnvironmentApproval) (*Result, error) {
	s, w := r.state, r.workflow
	stage, before := r.stageName(), s.clone()

	final, wantsTag := true, w.OnApproved.CreateTag || w.OnApproved.Tagging.IsEnabled()
	var messages []string
	if w.IsPipeline() {
		current := w.Pipeline.Stages[s.CurrentStage]
		if si := s.subIssueFor(stage); si != nil {
			si.Status = "approved"
		}
		s.StageHistory = append(s.StageHistory, StageCompletion{Stage: stage, Approvers: result.Approvers, ApprovedAt: h.timestamp()})
		s.CurrentStage++
		stageTag, autoMessages := h.skipAutoStages(s, w.Pipeline)
		if current.OnApproved != "" {
			messages = append(messages, h.expand(current.OnApproved, s))
		}
		messages = append(messages, autoMessages...)
		final = s.CurrentStage >= len(w.Pipeline.Stages)
		wantsTag = current.CreateTag || stageTag || (final && wantsTag)
	}

	if wantsTag && s.Tag == "" {
		if err := h.planTag(ctx, w, s); err != nil {
			return nil, err
		}
	}

	s.Approvers, s.SatisfiedGroup = result.Approvers, result.SatisfiedGroup
	if final {
		// The approved request shows who approved it, so render with result
		// unless it describes just the last stage of a pipeline.
		if err := h.complete(ctx, r, statusApproved, decisionID, result); err != nil {
			return nil, err
		}
		if res, err := h.confirm(ctx, r, before, env); res != nil || err != nil {
			return res, err
		}
		for _, m := range messages {
			h.comment(ctx, r.issue.Number, m)
		}
		err := h.finish(ctx, r, env)
		res := r.result(statusApproved, "Approved.")
		res.StageName = stage
		return res, err
	}

	// The announcement marks the start of the next stage: only approvals with a
	// higher comment ID count towards it. Without it there is no boundary, so
	// failing to post it is an error, and nothing has been recorded yet.
	next := w.Pipeline.Stages[s.CurrentStage]
	messages = append(messages, h.nextStageMessage(s, next))
	announcement, err := h.client.CreateComment(ctx, r.issue.Number, strings.Join(messages, "\n\n"))
	if err != nil {
		return nil, err
	}
	s.AfterComment, s.OpenedAt = announcement.ID, announcement.CreatedAt
	s.StageStartedAt = h.timestamp()
	s.DecisionID = decisionID
	if err := h.save(ctx, r, nil); err != nil {
		return nil, err
	}
	if res, err := h.confirm(ctx, r, before, env); res != nil || err != nil {
		return res, err
	}
	err = h.finish(ctx, r, env)
	res := r.result(statusPending, fmt.Sprintf("Stage %s approved; waiting for %s.", stage, next.Name))
	res.StageName, res.NextStage = stage, next.Name
	return res, err
}

// confirm looks once more at a request whose approval was just saved, before
// anything is done about it. GitHub can't update an issue only if it is
// unchanged, so a denial that another job handled at the same moment may just
// have been overwritten. Its comment is still there, though. It returns nil if
// the approval stands.
func (h *Handler) confirm(ctx context.Context, r *request, before *IssueState, env EnvironmentApproval) (*Result, error) {
	res, err := h.contradiction(ctx, r, before, env)
	if err == nil || res != nil { // With both, a follow-up of the denial failed
		return res, err
	}
	// Without this, re-running the job would take the approval as confirmed.
	r.state = before
	if undo := h.save(ctx, r, nil); undo != nil {
		err = fmt.Errorf("%w (and the approval could not be withdrawn: %w)", err, undo)
	}
	return nil, fmt.Errorf("could not confirm the approval; re-run this job: %w", err)
}

func (h *Handler) contradiction(ctx context.Context, r *request, before *IssueState, env EnvironmentApproval) (*Result, error) {
	current, err := h.client.GetIssue(ctx, r.issue.Number)
	if err != nil {
		return nil, err
	}
	if markerOf(current.Body) != markerOf(r.issue.Body) {
		return nil, errChanged(r.issue.Number)
	}
	req, err := h.votes(ctx, &request{issue: r.issue, state: before, workflow: r.workflow})
	if err != nil {
		return nil, err
	}
	engine, _ := h.engine(r.workflow, teamResolver{ctx, h})
	result, err := engine.Evaluate(req)
	if err != nil {
		return nil, err
	}
	if result.Denial != nil {
		r.state = before
		return h.apply(ctx, r, result, result.Denial.CommentID, env)
	}
	if !current.IsOpen() && !r.workflow.SubIssueSettings.PreventsParentClose() {
		r.state = before
		if err := h.complete(ctx, r, statusCancelled, 0, nil); err != nil {
			return nil, err
		}
		err := h.finish(ctx, r, env)
		return r.result(statusCancelled, "The issue was closed while it was being approved."), err
	}
	return nil, nil
}

func (h *Handler) nextStageMessage(s *IssueState, next config.PipelineStage) string {
	msg := fmt.Sprintf("⏳ **Next stage:** %s\n\nAwaiting: %s.", strings.ToUpper(next.Name), mentions(h.config.ApproversFor(next.Requirement())))
	if si := s.subIssueFor(next.Name); si != nil {
		return msg + fmt.Sprintf(" Approve in #%d.", si.IssueNumber)
	}
	return msg + " Approvals posted before this comment do not count."
}

// skipAutoStages passes consecutive auto_approve stages. It reports whether one
// of them creates a tag, and the comments they ask for.
func (h *Handler) skipAutoStages(s *IssueState, p *config.PipelineConfig) (createTag bool, messages []string) {
	for s.CurrentStage < len(p.Stages) && p.Stages[s.CurrentStage].AutoApprove {
		stage := p.Stages[s.CurrentStage]
		s.StageHistory = append(s.StageHistory, StageCompletion{Stage: stage.Name, ApprovedAt: h.timestamp()})
		s.CurrentStage++
		createTag = createTag || stage.CreateTag
		if stage.OnApproved != "" {
			messages = append(messages, fmt.Sprintf("🤖 **%s** (auto-approved): %s", strings.ToUpper(stage.Name), h.expand(stage.OnApproved, s)))
		}
	}
	return createTag, messages
}

// planTag decides the tag name, and fails if the tag exists. It runs before the
// approval is recorded, so that a failure leaves the request pending.
func (h *Handler) planTag(ctx context.Context, w *config.Workflow, s *IssueState) error {
	tagging := w.OnApproved.Tagging
	if s.Version == "" {
		number := tagging.GetStartVersion()
		if tagging.AutoIncrement != "" {
			s.AutoVersion = true
			latest, err := h.client.GetLatestTagWithPrefix(ctx, tagging.TagPrefix())
			if err != nil {
				return err
			}
			if latest != "" {
				number, err = semver.NextVersion(strings.TrimPrefix(latest, tagging.TagPrefix()), tagging.AutoIncrement)
				if err != nil {
					return fmt.Errorf("cannot work out the version after tag %s: %w", latest, err)
				}
			}
		}
		s.Version = tagging.FormatVersion(number)
	}
	tag := tagging.FormatTag(s.Version)
	if err := h.tagIsFree(ctx, tag); err != nil {
		return err
	}
	s.Tag = tag
	return nil
}

func (h *Handler) expand(text string, s *IssueState) string {
	return expandVars(text, map[string]string{
		"version":         s.Version,
		"environment":     s.Environment,
		"workflow":        s.Workflow,
		"satisfied_group": s.SatisfiedGroup,
		"approvers":       mentions(s.Approvers),
		"denier":          s.Denier,
		"tag":             s.Tag,
	})
}

// Side effects, as recorded in IssueState.Done.
const (
	stepTag         = "tag"
	stepEnvironment = "environment" // approved
	stepReject      = "environment_rejected"
	stepNextRelease = "next_release"
	stepCleanup     = "cleanup"
	stepSubIssues   = "sub_issues"
	stepComment     = "comment"
	stepClose       = "close"
)

// EnvironmentApproval says whether and how to also approve (or reject) the
// environment deployment that is waiting for the request.
type EnvironmentApproval struct {
	Enabled bool
	Token   string // Token of a required reviewer; empty means the main token
}

// finish carries out the side effects the state calls for and that are not done
// yet. Re-running the job after a failure therefore continues where it stopped.
// One failing step does not hold back the others, with one exception: nothing is
// cleaned up or announced as released before the tag exists.
func (h *Handler) finish(ctx context.Context, r *request, env EnvironmentApproval) error {
	s, w := r.state, r.workflow
	approved, denied := s.Status == statusApproved, s.Status == statusDenied

	type step struct {
		name string
		want bool
		run  func() (done bool, err error)
	}
	always := func(f func() error) func() (bool, error) {
		return func() (bool, error) { err := f(); return err == nil, err }
	}
	post := func(text string) func() (bool, error) {
		return always(func() error {
			_, err := h.client.CreateComment(ctx, r.issue.Number, h.expand(text, s))
			return err
		})
	}

	var steps []step
	steps = append(steps,
		step{stepTag, s.Tag != "", always(func() error { return h.createTag(ctx, r) })},
		step{stepEnvironment, approved && env.Enabled && s.PendingRunID > 0, func() (bool, error) { return h.reviewEnvironment(ctx, r, env) }},
		// Left alone, the run would wait for up to 30 days.
		step{stepReject, !approved && s.Status != statusPending && env.Enabled && s.PendingRunID > 0, func() (bool, error) { return h.reviewEnvironment(ctx, r, env) }},
	)
	if approved && w.IsPipeline() {
		tracker := releaseTracker{client: h.client, strategy: w.Pipeline.ReleaseStrategy, version: s.Version, commit: s.CommitSHA}
		steps = append(steps,
			step{stepCleanup, true, always(func() error { return tracker.cleanup(ctx) })},
			step{stepNextRelease, true, always(func() error {
				message, err := tracker.createNext(ctx)
				if err == nil {
					h.comment(ctx, r.issue.Number, message)
				}
				return err
			})},
		)
	}
	if denied && w.SubIssueSettings.ClosesRemaining() {
		steps = append(steps, step{stepSubIssues, true, always(func() error { return h.closeSubIssues(ctx, r) })})
	}
	switch s.Status {
	case statusApproved:
		steps = append(steps,
			step{stepComment, w.OnApproved.Comment != "", post(w.OnApproved.Comment)},
			step{stepClose, w.ClosesIssue(), always(func() error { return h.client.CloseIssue(ctx, r.issue.Number) })})
	case statusDenied:
		steps = append(steps,
			step{stepComment, w.OnDenied.Comment != "", post(w.OnDenied.Comment)},
			step{stepClose, w.OnDenied.CloseIssue, always(func() error { return h.client.CloseIssue(ctx, r.issue.Number) })})
	case statusCancelled:
		steps = append(steps, step{stepComment, s.CancelReason != "", post("🛑 " + s.CancelReason + " Approvals were given for something else, so this request was cancelled. Create a new one to continue.")})
	case statusExpired:
		steps = append(steps, step{stepComment, true, post("⌛ This request expired before it was approved. Create a new one to continue.")})
	}

	var errs []error
	changed := false
	for _, st := range steps {
		if !st.want || s.isDone(st.name) {
			continue
		}
		if approved && s.Tag != "" && !s.isDone(stepTag) && st.name != stepTag && st.name != stepEnvironment {
			continue
		}
		done, err := st.run()
		if err != nil {
			errs = append(errs, err)
		}
		if done {
			s.Done = append(s.Done, st.name)
			changed = true
		}
	}
	if changed {
		// The next save must not lose approval progress shown in the body, so
		// only the marker changes here.
		if err := h.saveState(ctx, r); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("the decision (%s) is recorded, but follow-up steps failed; fix the cause and re-run this job: %w", s.Status, err)
	}
	return nil
}

func (h *Handler) createTag(ctx context.Context, r *request) error {
	s := r.state
	existing, err := h.client.TagCommit(ctx, s.Tag)
	if err != nil {
		return err
	}
	switch existing {
	case s.CommitSHA:
		return nil // An earlier attempt got this far.
	case "":
		err := h.client.CreateTag(ctx, github.CreateTagOptions{
			Name:    s.Tag,
			SHA:     s.CommitSHA,
			Message: fmt.Sprintf("Release %s\n\nApproved in issue #%d by %s", s.Tag, r.issue.Number, strings.Join(s.Approvers, ", ")),
		})
		if err == nil || !s.AutoVersion {
			return err
		}
		// It may have failed because another request was a moment faster.
		if existing, lookupErr := h.client.TagCommit(ctx, s.Tag); lookupErr != nil || existing == "" {
			return err
		}
	}
	if s.AutoVersion {
		return h.createNextTag(ctx, r)
	}
	return fmt.Errorf("tag %s already exists at %s, not at the approved commit %s", s.Tag, shortSHA(existing), shortSHA(s.CommitSHA))
}

// createNextTag picks a new version for a request whose tag was taken between
// the approval and now, and tags the same approved commit with it.
func (h *Handler) createNextTag(ctx context.Context, r *request) error {
	s := r.state
	version, tag := s.Version, s.Tag
	s.Version, s.Tag = "", ""
	if err := h.planTag(ctx, r.workflow, s); err != nil {
		s.Version, s.Tag = version, tag
		return err
	}
	visible, _, _ := strings.Cut(r.issue.Body, stateMarkerStart)
	if err := h.write(ctx, r, strings.ReplaceAll(visible, "`"+version+"`", "`"+s.Version+"`")); err != nil {
		return err
	}
	h.comment(ctx, r.issue.Number, fmt.Sprintf("🏷️ Tag `%s` was taken in the meantime, so this release becomes `%s`. The approved commit is the same.", tag, s.Tag))
	return h.createTag(ctx, r)
}

// reviewEnvironment approves the waiting deployment of the request's own
// environment, and no other. It rejects it if the request was not approved.
func (h *Handler) reviewEnvironment(ctx context.Context, r *request, env EnvironmentApproval) (bool, error) {
	client := h.client
	if env.Token != "" {
		var err error
		if client, err = github.NewClientWithToken(env.Token, h.client.Owner(), h.client.Repo()); err != nil {
			return false, err
		}
	}
	approve := r.state.Status == statusApproved
	comment := fmt.Sprintf("Approved in issue #%d by %s", r.issue.Number, strings.Join(r.state.Approvers, ", "))
	if !approve {
		comment = fmt.Sprintf("Request in issue #%d: %s", r.issue.Number, r.state.Status)
	}
	ok, err := client.ReviewDeployment(ctx, r.state.PendingRunID, r.state.Environment, approve, comment)
	if err != nil {
		return false, fmt.Errorf("could not review the environment deployment (the token must belong to a required reviewer): %w", err)
	}
	if !ok {
		Warn("run %d is not waiting for approval of environment %q", r.state.PendingRunID, r.state.Environment)
	}
	return ok, nil
}

func (h *Handler) closeSubIssues(ctx context.Context, r *request) error {
	var errs []error
	for _, si := range r.state.SubIssues {
		if si.Status == "open" {
			errs = append(errs, h.client.CloseIssue(ctx, si.IssueNumber))
		}
	}
	return errors.Join(errs...)
}

// recovering reports whether an event is a re-run of the one that caused the
// request's last transition.
func (s *IssueState) recovering(decisionID int64) bool {
	return decisionID != 0 && s.DecisionID == decisionID
}

// resume finishes the side effects of a decision that was already recorded.
func (h *Handler) resume(ctx context.Context, r *request, env EnvironmentApproval) (*Result, error) {
	err := h.finish(ctx, r, env)
	res := r.result(externalStatus(r.state.Status), "This decision was already recorded; unfinished steps were completed.")
	if n := len(r.state.StageHistory); n > 0 {
		res.StageName = r.state.StageHistory[n-1].Stage
	}
	if r.state.Status == statusPending {
		res.NextStage = r.stageName()
	}
	return res, err
}

// externalStatus maps a stored status to the status output.
func externalStatus(status string) string {
	if status == statusExpired {
		return ResultTimeout
	}
	return status
}

func ignored(r *request, format string, args ...any) *Result {
	return r.result(ResultIgnored, fmt.Sprintf(format, args...))
}

// rollback returns the pipeline to an earlier stage.
func (h *Handler) rollback(ctx context.Context, r *request, stage int) error {
	s := r.state
	name := r.workflow.Pipeline.Stages[stage].Name
	announcement, err := h.client.CreateComment(ctx, r.issue.Number, fmt.Sprintf(
		"↩️ **Stage %s was reopened.** It and the stages after it need approval again. Earlier approvals no longer count.", strings.ToUpper(name)))
	if err != nil {
		return err
	}
	reopened := map[string]bool{}
	for _, later := range r.workflow.Pipeline.Stages[stage:] {
		reopened[later.Name] = true
	}
	s.StageHistory = slices.DeleteFunc(s.StageHistory, func(c StageCompletion) bool { return reopened[c.Stage] })
	s.CurrentStage = stage
	s.AfterComment, s.OpenedAt = announcement.ID, announcement.CreatedAt
	s.StageStartedAt = h.timestamp()
	s.DecisionID = 0
	s.Approvers, s.SatisfiedGroup = nil, ""
	var reopen []int
	for i := range s.SubIssues {
		si := &s.SubIssues[i]
		if reopened[si.Stage] {
			if si.Status != "open" {
				reopen = append(reopen, si.IssueNumber)
			}
			si.Status, si.Votes = "open", nil
		}
	}
	if err := h.save(ctx, r, nil); err != nil {
		return err
	}
	var errs []error
	for _, n := range reopen {
		errs = append(errs, h.client.ReopenIssue(ctx, n))
	}
	return errors.Join(errs...)
}

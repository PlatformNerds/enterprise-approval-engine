package action

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/github"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/semver"
)

// RequestInput contains inputs for the request action.
type RequestInput struct {
	Workflow        string
	Version         string
	Environment     string
	Ref             string // Branch, tag or commit to approve; empty means this run's commit
	TrackPendingRun bool   // Remember this run, to approve its environment later
	Evidence        string // Files to attach, one name=path per line
}

var (
	validVersion     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+/-]{0,127}$`)
	validSHA         = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	validRef         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+@/-]{0,254}$`)
	validEnvironment = regexp.MustCompile("^[^\\pC<>|`@\\[\\]]{1,255}$")
)

// Request creates an approval request issue.
func (h *Handler) Request(ctx context.Context, input RequestInput) (*Result, error) {
	workflow, err := h.config.GetWorkflow(input.Workflow)
	if err != nil {
		return nil, err
	}
	state, err := h.newState(workflow, input)
	if err != nil {
		return nil, err
	}
	if err := h.resolveCommit(ctx, workflow, state, input.Ref); err != nil {
		return nil, err
	}
	people, err := h.requestors(ctx, input.Workflow, workflow)
	if err != nil {
		return nil, err
	}
	state.Requestor, state.RequestorID, state.AlsoRequestedBy = people[0].Login, people[0].ID, people[1:]
	evidence, err := readEvidence(input.Evidence, workflow.RequiredEvidence)
	if err != nil {
		return nil, err
	}
	if err := h.checkVersion(ctx, workflow, state); err != nil {
		return nil, err
	}
	var announcements []string
	if workflow.IsPipeline() {
		if err := h.addReleaseContents(ctx, state, workflow); err != nil {
			return nil, err
		}
		state.Pipeline = stageNames(workflow)
		_, announcements = h.skipAutoStages(state, workflow.Pipeline)
	}

	if text := h.weakness(ctx); text != "" {
		Warn("%s", text)
	}
	visible, err := h.renderBody(workflow, state, nil)
	if err != nil {
		return nil, err
	}
	// The signature covers the issue number, which only exists once the issue
	// does. Until then the issue carries no state, so votes on it are refused.
	// Embedding here finds a body that is too long before anything is created.
	if _, err := h.signer.Embed(visible, 0, state); err != nil {
		return nil, err
	}
	issue, err := h.client.CreateIssue(ctx, github.CreateIssueOptions{
		Title:     h.title(workflow, state),
		Body:      "_Preparing this approval request…_\n\n" + defuseMarkers(visible),
		Labels:    uniqueLabels(config.RequiredLabel, h.config.Defaults.IssueLabels, workflow.Issue.Labels),
		Assignees: h.assignees(workflow, state),
	})
	if err != nil {
		return nil, err
	}

	r := &request{issue: issue, state: state, workflow: workflow}
	if err := h.activate(ctx, r, evidence); err != nil {
		err = fmt.Errorf("failed to set up issue #%d: %w", issue.Number, err)
		return nil, h.abandon(ctx, r, err)
	}
	for _, text := range announcements {
		h.comment(ctx, issue.Number, text)
	}
	return r.result(statusPending, fmt.Sprintf("Created approval issue #%d.", issue.Number)), nil
}

// activate attaches the evidence, creates the sub-issues and signs the request.
func (h *Handler) activate(ctx context.Context, r *request, evidence []evidenceFile) error {
	if err := h.attachEvidence(ctx, r, evidence); err != nil {
		return err
	}
	if err := h.createSubIssues(ctx, r); err != nil {
		return err
	}
	visible, err := h.renderBody(r.workflow, r.state, nil)
	if err != nil {
		return err
	}
	body, err := h.signer.Embed(visible, r.issue.Number, r.state)
	if err != nil {
		return err
	}
	if err := h.client.UpdateIssueBody(ctx, r.issue.Number, body); err != nil {
		return err
	}
	r.issue.Body = body
	return nil
}

// abandon closes the issues of a request that could not be set up.
func (h *Handler) abandon(ctx context.Context, r *request, cause error) error {
	numbers := []int{r.issue.Number}
	for _, si := range r.state.SubIssues {
		numbers = append(numbers, si.IssueNumber)
	}
	for _, n := range numbers {
		if err := h.client.CloseIssue(ctx, n); err != nil {
			cause = fmt.Errorf("%w (also: %w)", cause, err)
		}
	}
	return cause
}

func (h *Handler) newState(w *config.Workflow, input RequestInput) (*IssueState, error) {
	if input.Version != "" && (!validVersion.MatchString(input.Version) || strings.Contains(input.Version, "..")) {
		return nil, fmt.Errorf("invalid version %q: use letters, digits and . _ + / -", input.Version)
	}
	environment := input.Environment
	if w.Environment != "" {
		if environment != "" && environment != w.Environment {
			return nil, fmt.Errorf("workflow %q is for environment %q, not %q", input.Workflow, w.Environment, environment)
		}
		environment = w.Environment
	}
	if environment != "" && !validEnvironment.MatchString(environment) {
		return nil, fmt.Errorf("invalid environment %q", environment)
	}

	now := h.timestamp()
	s := &IssueState{
		Workflow:       input.Workflow,
		Version:        input.Version,
		Environment:    environment,
		RunID:          os.Getenv("GITHUB_RUN_ID"),
		CommitSHA:      os.Getenv("GITHUB_SHA"),
		Branch:         os.Getenv("GITHUB_REF_NAME"),
		CreatedAt:      now,
		StageStartedAt: now,
		Status:         statusPending,
	}
	if !validSHA.MatchString(s.CommitSHA) {
		return nil, fmt.Errorf("GITHUB_SHA is not a full commit SHA: %q", s.CommitSHA)
	}
	if input.TrackPendingRun {
		if environment == "" {
			return nil, fmt.Errorf("track_pending_run needs an environment, so that only that one is approved")
		}
		id, err := strconv.ParseInt(s.RunID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("GITHUB_RUN_ID is not a run ID: %q", s.RunID)
		}
		s.PendingRunID = id
	}
	return s, nil
}

// resolveCommit finds the commit to approve. That is the one this run is for,
// unless a ref is given. A release branch is what the request is about, so with
// that strategy it is the default.
func (h *Handler) resolveCommit(ctx context.Context, w *config.Workflow, s *IssueState, ref string) error {
	if w.IsPipeline() && w.Pipeline.ReleaseStrategy.GetType() == config.StrategyBranch && s.Version != "" && ref == "" {
		if branch := w.Pipeline.ReleaseStrategy.FormatBranchName(s.Version); branch != s.Branch {
			ref = "refs/heads/" + branch
		}
	}
	if ref == "" {
		return nil
	}
	if !validRef.MatchString(ref) || strings.Contains(ref, "..") {
		return fmt.Errorf("invalid ref %q", ref)
	}
	sha, name, err := h.client.ResolveRef(ctx, ref)
	if err != nil {
		return fmt.Errorf("cannot tell which commit to approve: %w", err)
	}
	if s.PendingRunID > 0 && sha != s.CommitSHA {
		return fmt.Errorf("track_pending_run approves the deployment of this run, which is for commit %s, not %s; start the run on the ref instead", shortSHA(s.CommitSHA), shortSHA(sha))
	}
	s.CommitSHA, s.Branch = sha, name
	return nil
}

// checkVersion rejects versions that could not be tagged later, while the
// requestor is still there to fix them.
func (h *Handler) checkVersion(ctx context.Context, w *config.Workflow, s *IssueState) error {
	tagging := w.OnApproved.Tagging
	if s.Version != "" && h.config.Semver.Validate {
		if err := semver.ValidateWithOptions(tagging.Number(s.Version), h.config.Semver.AllowPrerelease); err != nil {
			return fmt.Errorf("invalid version: %w", err)
		}
	}
	if s.Version == "" && w.IsPipeline() && w.Pipeline.ReleaseStrategy.GetType() != config.StrategyTag {
		return fmt.Errorf("workflow %q needs a version for its %s release strategy", s.Workflow, w.Pipeline.ReleaseStrategy.GetType())
	}
	if w.IsPipeline() && w.Pipeline.ReleaseStrategy.IsAutoCreateEnabled() {
		if err := semver.Validate(s.Version); err != nil {
			return fmt.Errorf("workflow %q prepares the next release (auto_create), so it needs a version it can increment: %w", s.Workflow, err)
		}
	}
	if !w.CreatesTag() {
		return nil
	}
	if s.Version == "" {
		if tagging.AutoIncrement == "" && tagging.StartVersion == "" {
			return fmt.Errorf("workflow %q creates a tag, so it needs a version (or tagging.auto_increment)", s.Workflow)
		}
		return nil
	}
	if err := semver.Validate(tagging.Number(s.Version)); err != nil {
		return fmt.Errorf("workflow %q creates a tag: %w", s.Workflow, err)
	}
	return h.tagIsFree(ctx, tagging.FormatTag(s.Version))
}

func (h *Handler) tagIsFree(ctx context.Context, tag string) error {
	commit, err := h.client.TagCommit(ctx, tag)
	if err != nil {
		return err
	}
	if commit != "" {
		return fmt.Errorf("tag %s already exists (at %s)", tag, shortSHA(commit))
	}
	return nil
}

func (h *Handler) assignees(w *config.Workflow, s *IssueState) []string {
	if !w.Issue.AssigneesFromPolicy {
		return nil
	}
	requirements := w.Require
	if w.IsPipeline() {
		requirements = []config.Requirement{w.Pipeline.Stages[s.CurrentStage].Requirement()}
	}
	var users []string
	for _, r := range requirements {
		for _, u := range h.config.UsersFor(r) {
			if !slices.Contains(users, u) {
				users = append(users, u)
			}
		}
	}
	return users
}

func uniqueLabels(first string, lists ...[]string) []string {
	labels := []string{first}
	for _, l := range slices.Concat(lists...) {
		if !slices.Contains(labels, l) {
			labels = append(labels, l)
		}
	}
	return labels
}

// createSubIssues creates a sub-issue for every stage approved through one.
func (h *Handler) createSubIssues(ctx context.Context, r *request) error {
	if !r.workflow.IsPipeline() {
		return nil
	}
	settings := r.workflow.SubIssueSettings
	for _, stage := range r.workflow.Pipeline.Stages {
		if !stage.UsesSubIssue(r.workflow.GetApprovalMode()) {
			continue
		}
		environment := stage.Environment
		if environment == "" {
			environment = r.state.Environment
		}
		vars := map[string]string{
			"stage":        strings.ToUpper(stage.Name),
			"version":      r.state.Version,
			"workflow":     r.state.Workflow,
			"environment":  environment,
			"parent_issue": strconv.Itoa(r.issue.Number),
		}
		sub, err := h.client.CreateApprovalSubIssue(ctx, r.issue.Number, github.CreateIssueOptions{
			Title:     expandVars(settings.GetTitleTemplate(), vars),
			Body:      expandVars(settings.GetBodyTemplate(), vars),
			Labels:    settings.GetLabels(),
			Assignees: h.config.UsersFor(stage.Requirement()),
		})
		if err != nil {
			return fmt.Errorf("failed to create the sub-issue for stage %s: %w", stage.Name, err)
		}
		r.state.SubIssues = append(r.state.SubIssues, SubIssueInfo{IssueNumber: sub.Number, Stage: stage.Name, Status: "open"})
	}
	return nil
}

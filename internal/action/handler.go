// Package action implements the operations of the approval action: requesting
// approval, processing votes, and checking and closing requests.
package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/approval"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/github"
)

// Handler handles action execution.
type Handler struct {
	client *github.Client
	config *config.Config
	source config.Source
	signer *Signer
	now    func() time.Time
	teams  map[string][]string // team members already looked up in this run
}

// HandlerOptions configures how the handler loads configuration.
type HandlerOptions struct {
	ConfigPath         string // In this repository, on its default branch
	ConfigRepo         string // Optional: owner/repo for external config
	AllowLocalFallback bool   // Use ConfigPath if ConfigRepo has no config file
	SigningKey         string
	AllowUnsignedState bool
}

// NewHandler creates a new action handler.
func NewHandler(ctx context.Context, opts HandlerOptions) (*Handler, error) {
	client, err := github.NewClient()
	if err != nil {
		return nil, err
	}
	signer, err := NewSigner(opts.SigningKey, client.Owner()+"/"+client.Repo(), opts.AllowUnsignedState)
	if err != nil {
		return nil, err
	}
	if !signer.Signed() {
		Warn("allow_unsigned_state is on: anyone who can edit issues in this repository can forge an approval")
	}

	path := strings.TrimPrefix(opts.ConfigPath, "./")
	if !filepath.IsLocal(path) {
		return nil, fmt.Errorf("config_path %q must be a path in the repository", opts.ConfigPath)
	}
	h := &Handler{client: client, signer: signer, now: time.Now, source: config.Source{
		Repo:               client.Owner() + "/" + client.Repo(),
		Path:               path,
		External:           opts.ConfigRepo,
		AllowLocalFallback: opts.AllowLocalFallback,
		Fetch: func(repo, path string) ([]byte, error) {
			return client.GetFileContentsFromRepo(ctx, repo, path)
		},
		IsNotFound:   github.IsNotFound,
		RepoReadable: func(repo string) error { return client.CheckRepoReadable(ctx, repo) },
	}}
	source, err := h.loadConfig()
	if err != nil {
		return nil, err
	}
	fmt.Printf("Using config from %s\n", source)
	if opts.ConfigRepo != "" && !strings.HasPrefix(source, opts.ConfigRepo+"/") {
		Warn("no config in %s; using %s because config_local_fallback is on", opts.ConfigRepo, source)
	}
	return h, nil
}

// loadConfig reads the current config, and returns where it came from.
func (h *Handler) loadConfig() (string, error) {
	cfg, source, err := config.Load(h.source)
	if err != nil {
		return "", fmt.Errorf("failed to load config: %w", err)
	}
	h.config = cfg
	return source, nil
}

// Result statuses other than the approval statuses.
const (
	// ResultIgnored means the event changed nothing.
	ResultIgnored = "ignored"
	// ResultReopened means an issue was reopened, or a stage rolled back.
	ResultReopened = "reopened"
	// ResultTimeout means the request expired before it was approved.
	ResultTimeout = "timeout"
)

// Result is the outcome of an operation.
type Result struct {
	Status              string
	Message             string // Why, in one sentence
	IssueNumber         int
	IssueURL            string
	Workflow            string
	Version             string
	Environment         string
	CommitSHA           string
	Approvers           []string
	SatisfiedGroup      string
	Denier              string
	Tag                 string
	TagDeleted          string
	StageName           string
	NextStage           string
	PipelineComplete    bool
	PendingRunID        int64
	EnvironmentApproved bool
	Evidence            map[string]string // Name to SHA-256 of the file
}

// Outputs returns the result as action outputs.
func (r *Result) Outputs() map[string]string {
	out := map[string]string{
		"status":                          r.Status,
		"message":                         r.Message,
		"issue_number":                    strconv.Itoa(r.IssueNumber),
		"issue_url":                       r.IssueURL,
		"workflow":                        r.Workflow,
		"version":                         r.Version,
		"environment":                     r.Environment,
		"commit_sha":                      r.CommitSHA,
		"approvers":                       strings.Join(r.Approvers, ","),
		"satisfied_group":                 r.SatisfiedGroup,
		"denier":                          r.Denier,
		"tag":                             r.Tag,
		"tag_deleted":                     r.TagDeleted,
		"stage_name":                      r.StageName,
		"next_stage":                      r.NextStage,
		"pipeline_complete":               strconv.FormatBool(r.PipelineComplete),
		"environment_deployment_approved": strconv.FormatBool(r.EnvironmentApproved),
		"pending_run_id":                  "",
		"evidence":                        "{}",
	}
	if len(r.Evidence) > 0 {
		data, _ := json.Marshal(r.Evidence) // A map of strings always encodes
		out["evidence"] = string(data)
	}
	if r.PendingRunID > 0 {
		out["pending_run_id"] = strconv.FormatInt(r.PendingRunID, 10)
	}
	return out
}

// request is an approval request loaded from its issue.
type request struct {
	issue    *github.Issue
	state    *IssueState
	workflow *config.Workflow
}

// load reads an issue and verifies its state.
func (h *Handler) load(ctx context.Context, number int) (*request, error) {
	issue, err := h.client.GetIssue(ctx, number)
	if err != nil {
		return nil, err
	}
	state, err := h.signer.Extract(issue.Body, number)
	if err != nil {
		return nil, fmt.Errorf("issue #%d: %w", number, err)
	}
	workflow, err := h.config.GetWorkflow(state.Workflow)
	if err != nil {
		return nil, err
	}
	// The state refers to stages by position, so it is only meaningful with
	// the stages it was created for.
	if !slices.Equal(state.Pipeline, stageNames(workflow)) {
		return nil, fmt.Errorf("the stages of workflow %q changed after issue #%d was created; create a new request", state.Workflow, number)
	}
	if state.Status == statusPending && workflow.IsPipeline() && (state.CurrentStage < 0 || state.CurrentStage >= len(workflow.Pipeline.Stages)) {
		return nil, fmt.Errorf("issue #%d has an invalid current stage", number)
	}
	return &request{issue: issue, state: state, workflow: workflow}, nil
}

func stageNames(w *config.Workflow) []string {
	if !w.IsPipeline() {
		return nil
	}
	names := make([]string, len(w.Pipeline.Stages))
	for i, s := range w.Pipeline.Stages {
		names[i] = s.Name
	}
	return names
}

// save writes the request's state, with a freshly rendered body.
func (h *Handler) save(ctx context.Context, r *request, result *approval.ApprovalResult) error {
	visible, err := h.renderBody(r.workflow, r.state, result)
	if err != nil {
		// The state matters more than the text above it.
		Warn("could not refresh the text of issue #%d: %v", r.issue.Number, err)
		return h.saveState(ctx, r)
	}
	return h.write(ctx, r, visible)
}

// saveState writes the request's state and leaves the visible text alone.
func (h *Handler) saveState(ctx context.Context, r *request) error {
	visible, _, _ := strings.Cut(r.issue.Body, stateMarkerStart)
	return h.write(ctx, r, visible)
}

// write updates the issue. It fails if the state changed since it was loaded,
// rather than undo what another run did.
func (h *Handler) write(ctx context.Context, r *request, visible string) error {
	body, err := h.signer.Embed(visible, r.issue.Number, r.state)
	if err != nil {
		return err
	}
	if body == r.issue.Body { // #nosec G409 -- not a check of a signature
		return nil
	}
	current, err := h.client.GetIssue(ctx, r.issue.Number)
	if err != nil {
		return err
	}
	if markerOf(current.Body) != markerOf(r.issue.Body) {
		return errChanged(r.issue.Number)
	}
	if err := h.client.UpdateIssueBody(ctx, r.issue.Number, body); err != nil {
		return err
	}
	r.issue.Body = body
	return nil
}

func errChanged(issue int) error {
	return fmt.Errorf("issue #%d changed while it was being processed; re-run this job", issue)
}

// markerOf returns everything from the state marker on. Comparing only this
// ignores edits to the visible text, which is generated anyway.
func markerOf(body string) string {
	_, marker, _ := strings.Cut(body, stateMarkerStart)
	return strings.TrimSpace(marker)
}

func (r *request) result(status, message string) *Result {
	s := r.state
	res := &Result{
		Status: status, Message: message,
		IssueNumber: r.issue.Number, IssueURL: r.issue.HTMLURL,
		Workflow: s.Workflow, Version: s.Version, Environment: s.Environment, CommitSHA: s.CommitSHA,
		Approvers: s.Approvers, SatisfiedGroup: s.SatisfiedGroup, Denier: s.Denier,
		PendingRunID:        s.PendingRunID,
		EnvironmentApproved: s.isDone(stepEnvironment),
		PipelineComplete:    r.workflow.IsPipeline() && s.Status == statusApproved,
	}
	for _, e := range s.Evidence {
		if res.Evidence == nil {
			res.Evidence = map[string]string{}
		}
		res.Evidence[e.Name] = e.FileSHA256
	}
	if s.isDone(stepTag) {
		res.Tag = s.Tag
	}
	return res
}

// comment posts a comment that is only informative: failure is a warning.
func (h *Handler) comment(ctx context.Context, issue int, body string) {
	if body == "" {
		return
	}
	if _, err := h.client.CreateComment(ctx, issue, body); err != nil {
		Warn("%v", err)
	}
}

func (h *Handler) react(ctx context.Context, r *request, commentID int64, reaction string) {
	if !r.workflow.CommentSettings.ShouldReactToComments() {
		return
	}
	if err := h.client.AddReaction(ctx, commentID, reaction); err != nil {
		Warn("%v", err)
	}
}

func (h *Handler) engine(w *config.Workflow, resolver approval.TeamResolver) (*approval.Engine, *approval.Parser) {
	parser := approval.NewParser(w.CommentSettings.SlashOnly())
	return approval.NewEngine(parser, h.config.Defaults.AllowSelfApproval, resolver), parser
}

// teamResolver implements approval.TeamResolver using the GitHub client.
type teamResolver struct {
	ctx context.Context
	h   *Handler
}

func (t teamResolver) GetTeamMembers(team string) ([]string, error) {
	if members, ok := t.h.teams[team]; ok {
		return members, nil
	}
	members, err := t.h.client.GetTeamMembers(t.ctx, team)
	if err != nil {
		return nil, err
	}
	if t.h.teams == nil {
		t.h.teams = map[string][]string{}
	}
	t.h.teams[team] = members
	return members, nil
}

func (h *Handler) timestamp() string { return h.now().UTC().Format(time.RFC3339) }

func (h *Handler) repoURL() string {
	server := strings.TrimSuffix(os.Getenv("GITHUB_SERVER_URL"), "/")
	if server == "" {
		server = "https://github.com"
	}
	return server + "/" + h.client.Owner() + "/" + h.client.Repo()
}

func isNoState(err error) bool { return errors.Is(err, errNoState) }

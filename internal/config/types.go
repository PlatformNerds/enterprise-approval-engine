// Package config handles parsing and validation of approvals.yml configuration files.
package config

import (
	"fmt"
	"strings"
	"time"
)

// RequiredLabel is on every approval issue. The handler workflows filter on it,
// so it is always applied, whatever issue_labels says.
const RequiredLabel = "approval-required"

// Config represents the complete approvals.yml configuration.
type Config struct {
	Version   int                 `yaml:"version"`
	Defaults  Defaults            `yaml:"defaults,omitempty"`
	Policies  map[string]Policy   `yaml:"policies"`
	Workflows map[string]Workflow `yaml:"workflows"`
	Semver    SemverConfig        `yaml:"semver,omitempty"`
}

// Defaults contains default values applied to all workflows.
type Defaults struct {
	// Timeout is how long a request (or the current pipeline stage) stays
	// approvable. Unset means DefaultTimeout; 0 means it never expires.
	Timeout           *Duration `yaml:"timeout,omitempty"`
	AllowSelfApproval bool      `yaml:"allow_self_approval,omitempty"`
	IssueLabels       []string  `yaml:"issue_labels,omitempty"`
}

// EvidenceNamePattern is what names of evidence look like.
const EvidenceNamePattern = `[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}`

// Policy defines a reusable group of approvers with a threshold.
type Policy struct {
	// Simple format: list of approvers with group-level threshold
	Approvers    []string `yaml:"approvers,omitempty"`
	MinApprovals int      `yaml:"min_approvals,omitempty"` // X of N required (0 = all)
	RequireAll   bool     `yaml:"require_all,omitempty"`   // If true, ALL approvers must approve (AND logic)

	// Advanced format: per-source thresholds for fine-grained control
	From  []ApproverSource `yaml:"from,omitempty"`
	Logic string           `yaml:"logic,omitempty"` // "and" or "or" - how to combine sources (default: "and")
}

// ApproverSource defines an approver (user or team) with its own threshold.
// This allows "2 from team:platform AND 1 from team:security" in a single policy.
type ApproverSource struct {
	Team         string   `yaml:"team,omitempty"`          // Team slug (e.g., "platform" or "org/platform")
	User         string   `yaml:"user,omitempty"`          // Individual user
	Users        []string `yaml:"users,omitempty"`         // List of users
	MinApprovals int      `yaml:"min_approvals,omitempty"` // Required from this source (default: 1)
	RequireAll   bool     `yaml:"require_all,omitempty"`   // All from this source must approve
	Logic        string   `yaml:"logic,omitempty"`         // "and" or "or" - logic to the NEXT source
}

// UsesAdvancedFormat returns true if the policy uses the "from" format.
func (p Policy) UsesAdvancedFormat() bool { return len(p.From) > 0 }

// GetLogic returns the logic type for combining sources ("and" or "or").
func (p Policy) GetLogic() string {
	if p.Logic == "" {
		return "and"
	}
	return p.Logic
}

// AllApprovers returns every user and team named by the policy, in either format.
func (p Policy) AllApprovers() []string {
	if !p.UsesAdvancedFormat() {
		return p.Approvers
	}
	var all []string
	for _, s := range p.From {
		all = append(all, s.GetApprovers()...)
	}
	return all
}

// GetApprovers returns the list of approvers for the source.
func (s ApproverSource) GetApprovers() []string {
	if s.Team != "" {
		return []string{"team:" + s.Team}
	}
	if s.User != "" {
		return []string{s.User}
	}
	return s.Users
}

// GetMinApprovals returns the minimum approvals needed for this source.
func (s ApproverSource) GetMinApprovals() int {
	if s.RequireAll {
		return 0 // 0 signals "require all" mode
	}
	if s.MinApprovals > 0 {
		return s.MinApprovals
	}
	return 1
}

// GetRequireAll returns whether all approvers from this source must approve.
func (s ApproverSource) GetRequireAll() bool {
	// If it's a single user, require_all is implicit
	return s.User != "" || s.RequireAll
}

// Describe returns a short human-readable form such as "2 of team:platform".
func (s ApproverSource) Describe() string {
	who := strings.Join(s.GetApprovers(), ", ")
	switch {
	case s.User != "":
		return who
	case s.RequireAll:
		return "all of " + who
	default:
		return fmt.Sprintf("%d of %s", s.GetMinApprovals(), who)
	}
}

// Workflow defines an approval workflow: who must approve, and what happens next.
type Workflow struct {
	Description string `yaml:"description,omitempty"`

	// Environment binds the workflow to one deployment environment. A request
	// that names a different environment is rejected.
	Environment string `yaml:"environment,omitempty"`

	// Timeout overrides defaults.timeout for this workflow.
	Timeout *Duration `yaml:"timeout,omitempty"`

	// RequiredEvidence names evidence that every request must attach.
	RequiredEvidence []string `yaml:"required_evidence,omitempty"`

	// AllowBotRequestor accepts requests from runs that no person started. The
	// person behind such a run is unknown, so they could approve it themselves.
	AllowBotRequestor bool `yaml:"allow_bot_requestor,omitempty"`

	// Require lists approval paths (OR logic). Not used by pipelines, whose
	// stages each have their own policy.
	Require []Requirement `yaml:"require,omitempty"`

	Issue      IssueConfig    `yaml:"issue,omitempty"`
	OnApproved ApprovedConfig `yaml:"on_approved,omitempty"`
	OnDenied   DeniedConfig   `yaml:"on_denied,omitempty"`
	OnClosed   OnClosedConfig `yaml:"on_closed,omitempty"`

	// Pipeline is a multi-stage deployment pipeline.
	Pipeline *PipelineConfig `yaml:"pipeline,omitempty"`

	CommentSettings *CommentSettings `yaml:"comment_settings,omitempty"`

	// ApprovalMode is "comments" (default), "sub_issues", or "hybrid".
	ApprovalMode ApprovalMode `yaml:"approval_mode,omitempty"`

	// SubIssueSettings applies to stages approved through sub-issues.
	SubIssueSettings *SubIssueSettings `yaml:"sub_issue_settings,omitempty"`
}

// GetApprovalMode returns the approval mode with default.
func (w *Workflow) GetApprovalMode() ApprovalMode {
	if w.ApprovalMode == "" {
		return ApprovalModeComments
	}
	return w.ApprovalMode
}

// UsesSubIssues returns true if any stage is approved through a sub-issue.
func (w *Workflow) UsesSubIssues() bool {
	if !w.IsPipeline() {
		return false
	}
	for _, s := range w.Pipeline.Stages {
		if s.UsesSubIssue(w.GetApprovalMode()) {
			return true
		}
	}
	return false
}

// IsPipeline returns true if this workflow uses a progressive pipeline.
func (w *Workflow) IsPipeline() bool {
	return w.Pipeline != nil && len(w.Pipeline.Stages) > 0
}

// CreatesTag reports whether approving this workflow creates a git tag.
func (w *Workflow) CreatesTag() bool {
	if w.OnApproved.CreateTag || w.OnApproved.Tagging.IsEnabled() {
		return true
	}
	if w.IsPipeline() {
		for _, s := range w.Pipeline.Stages {
			if s.CreateTag {
				return true
			}
		}
	}
	return false
}

// ClosesIssue reports whether the request issue is closed once fully approved.
func (w *Workflow) ClosesIssue() bool {
	return w.OnApproved.CloseIssue || (w.IsPipeline() && w.Pipeline.Stages[len(w.Pipeline.Stages)-1].IsFinal)
}

// CommentSettings configures comment-based approval.
type CommentSettings struct {
	// ReactToComments adds emoji reactions to approval/denial comments (default: true)
	ReactToComments *bool `yaml:"react_to_comments,omitempty"`

	// ShowQuickActions shows command help in pipeline issues (default: true)
	ShowQuickActions *bool `yaml:"show_quick_actions,omitempty"`

	// RequireSlashPrefix accepts only /approve and /deny
	RequireSlashPrefix bool `yaml:"require_slash_prefix,omitempty"`
}

// ShouldReactToComments returns whether to add emoji reactions to comments.
func (c *CommentSettings) ShouldReactToComments() bool {
	return c == nil || c.ReactToComments == nil || *c.ReactToComments
}

// ShouldShowQuickActions returns whether to show the quick actions section.
func (c *CommentSettings) ShouldShowQuickActions() bool {
	return c == nil || c.ShowQuickActions == nil || *c.ShowQuickActions
}

// SlashOnly returns whether only slash commands count.
func (c *CommentSettings) SlashOnly() bool { return c != nil && c.RequireSlashPrefix }

// ApprovalMode defines how approvals are collected.
type ApprovalMode string

const (
	// ApprovalModeComments uses comment-based approvals (default).
	ApprovalModeComments ApprovalMode = "comments"
	// ApprovalModeSubIssues creates a sub-issue for each stage.
	ApprovalModeSubIssues ApprovalMode = "sub_issues"
	// ApprovalModeHybrid mixes both. Stages use sub-issues unless they set
	// approval_mode: comments.
	ApprovalModeHybrid ApprovalMode = "hybrid"
)

func (m ApprovalMode) valid() bool {
	switch m {
	case "", ApprovalModeComments, ApprovalModeSubIssues, ApprovalModeHybrid:
		return true
	}
	return false
}

// SubIssueSettings configures sub-issue based approval.
type SubIssueSettings struct {
	// TitleTemplate is the template for sub-issue titles.
	// Available variables: {{stage}}, {{version}}, {{workflow}}, {{environment}}, {{parent_issue}}
	TitleTemplate string `yaml:"title_template,omitempty"`

	// BodyTemplate is the template for sub-issue body content.
	BodyTemplate string `yaml:"body_template,omitempty"`

	// Labels to apply to sub-issues (in addition to 'approval-sub-issue').
	Labels []string `yaml:"labels,omitempty"`

	// AutoCloseRemaining closes remaining sub-issues when one is denied.
	AutoCloseRemaining bool `yaml:"auto_close_remaining,omitempty"`

	// Protection settings for sub-issues.
	Protection *SubIssueProtection `yaml:"protection,omitempty"`
}

// SubIssueProtection configures issue close protection for sub-issues.
type SubIssueProtection struct {
	// RequireApprovalComment (default: true) counts only explicit approve
	// comments. When false, an eligible approver closing the sub-issue is
	// itself a vote, which includes merging a pull request that says
	// "closes #N".
	RequireApprovalComment *bool `yaml:"require_approval_comment,omitempty"`

	// PreventParentClose reopens the parent issue if it is closed while the
	// pipeline is still pending.
	PreventParentClose bool `yaml:"prevent_parent_close,omitempty"`
}

// GetTitleTemplate returns the title template with a sensible default.
func (s *SubIssueSettings) GetTitleTemplate() string {
	if s == nil || s.TitleTemplate == "" {
		return "⏳ Approve: {{stage}} for {{version}}"
	}
	return s.TitleTemplate
}

// GetBodyTemplate returns the body template with a sensible default.
func (s *SubIssueSettings) GetBodyTemplate() string {
	if s != nil && s.BodyTemplate != "" {
		return s.BodyTemplate
	}
	approve := "Comment `/approve`, then close this issue."
	if !s.RequiresApprovalComment() {
		approve = "Close this issue. Only close it if you mean to approve."
	}
	return `## Approval Request

**Stage:** {{stage}}
**Version:** {{version}}
**Parent Issue:** #{{parent_issue}}

Stages are approved in order. Votes count once the previous stage is approved.

### To Approve
` + approve + `

### To Deny
Comment ` + "`/deny your reason`" + `, then close this issue.`
}

// GetLabels returns the labels to apply to sub-issues.
func (s *SubIssueSettings) GetLabels() []string {
	labels := []string{"approval-sub-issue"}
	if s != nil {
		labels = append(labels, s.Labels...)
	}
	return labels
}

// RequiresApprovalComment reports whether closing alone is not a vote.
func (s *SubIssueSettings) RequiresApprovalComment() bool {
	return s == nil || s.Protection == nil || s.Protection.RequireApprovalComment == nil || *s.Protection.RequireApprovalComment
}

// PreventsParentClose reports whether a pending parent must stay open.
func (s *SubIssueSettings) PreventsParentClose() bool {
	return s != nil && s.Protection != nil && s.Protection.PreventParentClose
}

// ClosesRemaining reports whether a denial closes the other sub-issues.
func (s *SubIssueSettings) ClosesRemaining() bool { return s != nil && s.AutoCloseRemaining }

// PipelineConfig defines a progressive deployment pipeline.
type PipelineConfig struct {
	Stages       []PipelineStage `yaml:"stages"`                  // Ordered list of deployment stages
	TrackPRs     bool            `yaml:"track_prs,omitempty"`     // List the release's PRs in the issue
	TrackCommits bool            `yaml:"track_commits,omitempty"` // List the release's commits in the issue

	// ShowMermaidDiagram shows a flowchart in the issue (default: true).
	ShowMermaidDiagram *bool `yaml:"show_mermaid_diagram,omitempty"`

	// ReleaseStrategy defines how release candidates are selected.
	ReleaseStrategy ReleaseStrategyConfig `yaml:"release_strategy,omitempty"`
}

// ShouldShowMermaidDiagram returns whether to show the Mermaid diagram.
func (p *PipelineConfig) ShouldShowMermaidDiagram() bool {
	return p.ShowMermaidDiagram == nil || *p.ShowMermaidDiagram
}

// PipelineStage defines a single stage in a deployment pipeline.
type PipelineStage struct {
	Name        string   `yaml:"name"`                   // Stage name (e.g., "dev", "qa", "prod")
	Environment string   `yaml:"environment,omitempty"`  // Environment name, shown in sub-issues
	Policy      string   `yaml:"policy,omitempty"`       // Policy for this stage
	Approvers   []string `yaml:"approvers,omitempty"`    // Inline approvers, all required (alternative to policy)
	OnApproved  string   `yaml:"on_approved,omitempty"`  // Comment to post when stage is approved
	CreateTag   bool     `yaml:"create_tag,omitempty"`   // Create tag at this stage
	IsFinal     bool     `yaml:"is_final,omitempty"`     // Close the issue after this stage (last stage only)
	AutoApprove bool     `yaml:"auto_approve,omitempty"` // Approve without human intervention

	// ApprovalMode overrides the workflow-level approval mode for this stage.
	ApprovalMode ApprovalMode `yaml:"approval_mode,omitempty"`
}

// Requirement returns what it takes to approve this stage.
func (s *PipelineStage) Requirement() Requirement {
	return Requirement{Policy: s.Policy, Approvers: s.Approvers}
}

// UsesSubIssue returns true if this stage is approved through a sub-issue.
func (s *PipelineStage) UsesSubIssue(workflowDefault ApprovalMode) bool {
	if s.AutoApprove {
		return false
	}
	mode := s.ApprovalMode
	if mode == "" {
		mode = workflowDefault
	}
	return mode == ApprovalModeSubIssues || mode == ApprovalModeHybrid
}

// Requirement defines one approval path. Multiple requirements form OR logic.
// Within a requirement, use RequireAll for AND logic or MinApprovals for threshold.
type Requirement struct {
	Policy       string   `yaml:"policy,omitempty"`        // Reference to a defined policy
	Approvers    []string `yaml:"approvers,omitempty"`     // Inline approvers (alternative to policy)
	MinApprovals int      `yaml:"min_approvals,omitempty"` // X of N required (overrides policy)
	RequireAll   bool     `yaml:"require_all,omitempty"`   // ALL must approve (overrides policy)
}

// Name returns a human-readable name for the requirement.
func (r Requirement) Name() string {
	if r.Policy != "" {
		return r.Policy
	}
	return "custom"
}

// IssueConfig defines how approval issues are created.
type IssueConfig struct {
	Title               string   `yaml:"title,omitempty"`
	Body                string   `yaml:"body,omitempty"`      // Custom issue body template (Go template syntax)
	BodyFile            string   `yaml:"body_file,omitempty"` // Path to custom template file (relative to .github/)
	Labels              []string `yaml:"labels,omitempty"`
	AssigneesFromPolicy bool     `yaml:"assignees_from_policy,omitempty"`
}

// ApprovedConfig defines actions to take once a request is fully approved.
type ApprovedConfig struct {
	CreateTag  bool          `yaml:"create_tag,omitempty"`
	CloseIssue bool          `yaml:"close_issue,omitempty"`
	Comment    string        `yaml:"comment,omitempty"`
	Tagging    TaggingConfig `yaml:"tagging,omitempty"`
}

// DeniedConfig defines actions to take on denial.
type DeniedConfig struct {
	CloseIssue bool   `yaml:"close_issue,omitempty"`
	Comment    string `yaml:"comment,omitempty"`
}

// OnClosedConfig defines actions when an approval issue is closed.
type OnClosedConfig struct {
	DeleteTag bool   `yaml:"delete_tag,omitempty"` // Delete the tag if the issue is closed before full approval
	Comment   string `yaml:"comment,omitempty"`    // Comment to post when the issue is closed
}

// TaggingConfig defines how tags are created for a workflow.
type TaggingConfig struct {
	Enabled       bool   `yaml:"enabled,omitempty"`        // Enable tag creation (alternative to create_tag)
	StartVersion  string `yaml:"start_version,omitempty"`  // Initial version (e.g., "v1.0.0" or "1.0.0")
	Prefix        string `yaml:"prefix,omitempty"`         // Tag prefix (inferred from start_version if not set)
	AutoIncrement string `yaml:"auto_increment,omitempty"` // "major", "minor", "patch", or "" for manual
	EnvPrefix     string `yaml:"env_prefix,omitempty"`     // Environment prefix (e.g., "dev-" creates "dev-v1.0.0")
}

// IsEnabled returns true if tagging is enabled for this workflow.
func (t TaggingConfig) IsEnabled() bool { return t.Enabled || t.StartVersion != "" }

// GetPrefix returns what goes between EnvPrefix and the version number: Prefix
// if it is set, otherwise "v" or "", like StartVersion.
func (t TaggingConfig) GetPrefix() string {
	if t.Prefix != "" {
		return t.Prefix
	}
	if t.StartVersion != "" && t.StartVersion == trimV(t.StartVersion) {
		return ""
	}
	return "v"
}

// TagPrefix returns everything that goes before the version number in a tag.
func (t TaggingConfig) TagPrefix() string { return t.EnvPrefix + t.GetPrefix() }

// GetStartVersion returns the first version number, without a prefix.
func (t TaggingConfig) GetStartVersion() string {
	if t.StartVersion == "" {
		return "0.0.0"
	}
	return t.Number(t.StartVersion)
}

// Number returns the version number in a version or tag: 1.2.3 for 1.2.3,
// v1.2.3 and, with prefix "release-", release-1.2.3.
func (t TaggingConfig) Number(version string) string {
	for _, prefix := range []string{t.TagPrefix(), t.GetPrefix()} {
		if number, ok := strings.CutPrefix(version, prefix); ok && prefix != "" {
			return number
		}
	}
	return trimV(version)
}

// FormatVersion returns how to show a version number: with a v if tags have
// one, and otherwise without the prefix.
func (t TaggingConfig) FormatVersion(number string) string {
	if p := t.GetPrefix(); p == "v" || p == "V" {
		return p + number
	}
	return number
}

// FormatTag returns the tag for a version, whatever prefix it was given with.
func (t TaggingConfig) FormatTag(version string) string { return t.TagPrefix() + t.Number(version) }

func trimV(s string) string {
	if s != "" && (s[0] == 'v' || s[0] == 'V') {
		return s[1:]
	}
	return s
}

// SemverConfig defines semantic version validation.
type SemverConfig struct {
	Validate        bool `yaml:"validate,omitempty"`
	AllowPrerelease bool `yaml:"allow_prerelease,omitempty"`
}

// Duration is a wrapper for time.Duration that supports YAML unmarshaling.
type Duration struct {
	time.Duration
}

// UnmarshalYAML implements yaml.Unmarshaler for Duration.
func (d *Duration) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return err
	}
	duration, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = duration
	return nil
}

// IsTeam returns true if the approver is a team reference (team:org/name).
func IsTeam(approver string) bool { return len(approver) > 5 && approver[:5] == "team:" }

// ParseTeam extracts the team slug from a team reference.
func ParseTeam(approver string) string {
	if !IsTeam(approver) {
		return ""
	}
	return approver[5:]
}

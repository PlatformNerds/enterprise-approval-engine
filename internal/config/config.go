package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v3"
)

// DefaultTimeout is the approval timeout if none is configured.
const DefaultTimeout = 72 * time.Hour

// Source is where to read the config. Files always come from the default branch
// of a repository, as it is now. A checkout would do for most runs, but a job
// that is re-run later gets the checkout of the old commit, with the old policy.
type Source struct {
	Repo string // this repository, as "owner/repo"
	Path string

	// External is a repository ("owner/repo") with central config, if there is
	// one. It is used instead of Path.
	External string
	// AllowLocalFallback permits Path when the external repository is readable
	// but has no config file for us.
	AllowLocalFallback bool

	Fetch        func(repo, path string) ([]byte, error)
	IsNotFound   func(error) bool
	RepoReadable func(repo string) error
}

// Load loads the config, and returns where it came from. It fails closed.
func Load(s Source) (*Config, string, error) {
	if s.External == "" {
		return s.loadLocal()
	}
	return s.loadExternal()
}

func (s Source) loadLocal() (*Config, string, error) {
	source := s.Repo + "/" + s.Path
	data, err := s.Fetch(s.Repo, s.Path)
	if err != nil {
		return nil, "", fmt.Errorf("cannot read the config from the default branch (the token needs contents: read): %w", err)
	}
	return parse(data, source)
}

func parse(data []byte, source string) (*Config, string, error) {
	cfg, err := Parse(data)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", source, err)
	}
	return cfg, source, nil
}

// loadExternal tries {repository}_approvals.yml and then approvals.yml.
//
// Anything but a 404 is an error, and so is a 404 from a repository the token
// cannot see, because GitHub reports missing permission that way. Falling back
// to local policy in those cases would let a repository replace central policy
// with its own.
func (s Source) loadExternal() (*Config, string, error) {
	_, name, _ := strings.Cut(s.Repo, "/")
	paths := []string{name + "_approvals.yml", "approvals.yml"}
	for _, path := range paths {
		source := s.External + "/" + path
		data, err := s.Fetch(s.External, path)
		if err == nil {
			return parse(data, source)
		}
		if !s.IsNotFound(err) {
			return nil, "", fmt.Errorf("failed to load external config %s: %w", source, err)
		}
	}

	if err := s.RepoReadable(s.External); err != nil {
		return nil, "", fmt.Errorf("failed to load external config: %w", err)
	}
	if !s.AllowLocalFallback {
		return nil, "", fmt.Errorf("no config found in %s (looked for %v); set config_local_fallback: true to allow this repository's own file instead", s.External, paths)
	}
	return s.loadLocal()
}

// removedKeys explains keys that existed before v1 and are now rejected.
var removedKeys = map[string]string{
	"create_issue":            "an approval covers one commit, and the next release has none yet; run the request workflow once it does",
	"trigger":                 "it never had any effect; use the workflow's 'environment' key to bind it to an environment",
	"compare_from_tag":        "it never had any effect",
	"only_assignee_can_close": "closing a sub-issue now always requires an eligible approver",
	"pending_label":           "it never had any effect",
	"tag_prefix":              "it never had any effect; use on_approved.tagging.prefix",
	"strategy":                "semver.strategy never had any effect; use on_approved.tagging.auto_increment",
	"prefix":                  "semver.prefix never had any effect; use on_approved.tagging.prefix",
	"auto":                    "semver.auto never had any effect; use on_approved.tagging.auto_increment",
}

var unknownField = regexp.MustCompile(`field (\S+) not found in type`)

// Parse parses YAML data into a validated Config. Unknown keys are errors: a
// misspelled security setting must not be silently ignored.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		err = fmt.Errorf("failed to parse config: %w", err)
		for _, m := range unknownField.FindAllStringSubmatch(err.Error(), -1) {
			if hint, ok := removedKeys[m[1]]; ok {
				err = fmt.Errorf("%w\n  %q was removed in v1: %s", err, m[1], hint)
			}
		}
		return nil, err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("failed to parse config: expected a single YAML document")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// Validate checks the configuration for errors.
func (c *Config) Validate() error {
	if c.Version != 1 {
		return fmt.Errorf("unsupported config version: %d (expected 1)", c.Version)
	}
	if len(c.Policies) == 0 {
		return fmt.Errorf("at least one policy must be defined")
	}
	if len(c.Workflows) == 0 {
		return fmt.Errorf("at least one workflow must be defined")
	}
	if c.Defaults.Timeout != nil && c.Defaults.Timeout.Duration < 0 {
		return fmt.Errorf("defaults.timeout cannot be negative")
	}
	for _, name := range slices.Sorted(maps.Keys(c.Policies)) {
		if err := validatePolicy(name, c.Policies[name]); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(c.Workflows)) {
		w := c.Workflows[name]
		if err := c.validateWorkflow(name, &w); err != nil {
			return err
		}
	}
	return nil
}

func validatePolicy(name string, policy Policy) error {
	hasFrom, hasApprovers := len(policy.From) > 0, len(policy.Approvers) > 0
	if !hasFrom && !hasApprovers {
		return fmt.Errorf("policy %q must have either 'approvers' or 'from' defined", name)
	}
	if hasFrom && hasApprovers {
		return fmt.Errorf("policy %q cannot use both 'approvers' and 'from' - choose one format", name)
	}
	if !validLogic(policy.Logic) {
		return fmt.Errorf("policy %q has invalid logic %q (must be 'and' or 'or')", name, policy.Logic)
	}
	if hasApprovers {
		if policy.Logic != "" {
			return fmt.Errorf("policy %q: 'logic' only applies to 'from'", name)
		}
		return validateThreshold(fmt.Sprintf("policy %q", name), policy.Approvers, policy.MinApprovals)
	}
	if policy.MinApprovals != 0 || policy.RequireAll {
		return fmt.Errorf("policy %q: set min_approvals and require_all on each 'from' source, not on the policy", name)
	}
	for i, source := range policy.From {
		if err := validateApproverSource(name, i, source); err != nil {
			return err
		}
	}
	return nil
}

func validLogic(l string) bool { return l == "" || l == "and" || l == "or" }

// validateThreshold checks a flat approver list and its min_approvals.
func validateThreshold(what string, approvers []string, minApprovals int) error {
	hasTeam := false
	for _, a := range approvers {
		if a == "" || a == "team:" {
			return fmt.Errorf("%s has empty approver", what)
		}
		hasTeam = hasTeam || IsTeam(a)
	}
	if minApprovals < 0 {
		return fmt.Errorf("%s min_approvals cannot be negative", what)
	}
	if minApprovals > len(approvers) && !hasTeam {
		return fmt.Errorf("%s min_approvals (%d) exceeds approver count (%d)", what, minApprovals, len(approvers))
	}
	return nil
}

func validateApproverSource(policyName string, index int, source ApproverSource) error {
	count := 0
	for _, set := range []bool{source.Team != "", source.User != "", len(source.Users) > 0} {
		if set {
			count++
		}
	}
	if count == 0 {
		return fmt.Errorf("policy %q source %d must specify 'team', 'user', or 'users'", policyName, index)
	}
	if count > 1 {
		return fmt.Errorf("policy %q source %d cannot mix 'team', 'user', and 'users' - use one per source", policyName, index)
	}
	if !validLogic(source.Logic) {
		return fmt.Errorf("policy %q source %d has invalid logic %q (must be 'and' or 'or')", policyName, index, source.Logic)
	}
	return validateThreshold(fmt.Sprintf("policy %q source %d", policyName, index), source.GetApprovers(), source.MinApprovals)
}

func (c *Config) validateWorkflow(name string, w *Workflow) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("workflow %q "+format, append([]any{name}, args...)...)
	}
	if w.Timeout != nil && w.Timeout.Duration < 0 {
		return fail("timeout cannot be negative")
	}
	if !w.ApprovalMode.valid() {
		return fail("has invalid approval_mode %q (must be comments, sub_issues or hybrid)", w.ApprovalMode)
	}
	for _, name := range w.RequiredEvidence {
		if !evidenceName.MatchString(name) {
			return fail("has invalid required_evidence %q (use up to 64 letters, digits, spaces and . _ -)", name)
		}
	}
	switch w.OnApproved.Tagging.AutoIncrement {
	case "", "major", "minor", "patch":
	default:
		return fail("has invalid tagging.auto_increment %q (must be major, minor or patch)", w.OnApproved.Tagging.AutoIncrement)
	}
	if t := w.OnApproved.Tagging; t.StartVersion != "" {
		if _, err := semver.StrictNewVersion(t.GetStartVersion()); err != nil {
			return fail("has invalid tagging.start_version %q (must be like v1.0.0 or 1.0.0; put any other prefix in tagging.prefix)", t.StartVersion)
		}
	}
	if w.Issue.Body != "" && w.Issue.BodyFile != "" {
		return fail("cannot set both issue.body and issue.body_file")
	}

	if w.Pipeline != nil {
		if len(w.Require) > 0 {
			return fail("has both 'require' and 'pipeline'; pipelines are approved by each stage's own policy, so remove 'require'")
		}
		if w.Issue.Body != "" || w.Issue.BodyFile != "" {
			return fail("is a pipeline, which generates its own issue body; remove issue.body and issue.body_file")
		}
		return c.validatePipeline(name, w)
	}
	if w.ApprovalMode != "" && w.ApprovalMode != ApprovalModeComments || w.SubIssueSettings != nil {
		return fail("uses sub-issue settings without a pipeline")
	}
	if len(w.Require) == 0 {
		return fail("must have at least one requirement")
	}
	for i, req := range w.Require {
		if err := c.validateRequirement(fmt.Sprintf("workflow %q requirement %d", name, i), req); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) validatePipeline(name string, w *Workflow) error {
	p := w.Pipeline
	if len(p.Stages) == 0 {
		return fmt.Errorf("workflow %q pipeline must have at least one stage", name)
	}
	if err := p.ReleaseStrategy.validate(); err != nil {
		return fmt.Errorf("workflow %q %w", name, err)
	}
	seen := map[string]bool{}
	manual := false
	for i := range p.Stages {
		s := &p.Stages[i]
		what := fmt.Sprintf("workflow %q stage %d (%s)", name, i, s.Name)
		if !stageName.MatchString(s.Name) {
			return fmt.Errorf("%s: name must be letters, digits, '-' or '_'", what)
		}
		key := strings.ToLower(s.Name)
		if seen[key] {
			return fmt.Errorf("%s: duplicate stage name", what)
		}
		seen[key] = true
		if !s.ApprovalMode.valid() {
			return fmt.Errorf("%s: invalid approval_mode %q", what, s.ApprovalMode)
		}
		if s.IsFinal && i != len(p.Stages)-1 {
			return fmt.Errorf("%s: is_final is only allowed on the last stage, or later stages would be skipped", what)
		}
		if s.AutoApprove {
			if s.Policy != "" || len(s.Approvers) > 0 {
				return fmt.Errorf("%s: auto_approve ignores policy and approvers; set one or the other", what)
			}
			if s.CreateTag && !manual {
				return fmt.Errorf("%s: cannot create a tag before any stage has been approved by a person", what)
			}
			continue
		}
		manual = true
		if err := c.validateRequirement(what, s.Requirement()); err != nil {
			return err
		}
	}
	if !manual {
		return fmt.Errorf("workflow %q: every stage is auto_approve, so nothing would be approved by a person", name)
	}
	return nil
}

var (
	stageName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	evidenceName = regexp.MustCompile(`^` + EvidenceNamePattern + `$`)
)

func (c *Config) validateRequirement(what string, req Requirement) error {
	hasPolicy, hasApprovers := req.Policy != "", len(req.Approvers) > 0
	if !hasPolicy && !hasApprovers {
		return fmt.Errorf("%s must specify policy or approvers", what)
	}
	if hasPolicy && hasApprovers {
		return fmt.Errorf("%s cannot specify both policy and approvers", what)
	}
	if !hasPolicy {
		return validateThreshold(what, req.Approvers, req.MinApprovals)
	}
	policy, ok := c.Policies[req.Policy]
	if !ok {
		return fmt.Errorf("%s references undefined policy %q", what, req.Policy)
	}
	if policy.UsesAdvancedFormat() {
		if req.MinApprovals != 0 || req.RequireAll {
			return fmt.Errorf("%s cannot override min_approvals or require_all: policy %q uses 'from'", what, req.Policy)
		}
		return nil
	}
	return validateThreshold(what, policy.Approvers, req.MinApprovals)
}

// TimeoutFor returns how long a request may wait for approval. Zero means forever.
func (c *Config) TimeoutFor(w *Workflow) time.Duration {
	for _, t := range []*Duration{w.Timeout, c.Defaults.Timeout} {
		if t != nil {
			return t.Duration
		}
	}
	return DefaultTimeout
}

// GetWorkflow returns a workflow by name.
func (c *Config) GetWorkflow(name string) (*Workflow, error) {
	workflow, ok := c.Workflows[name]
	if !ok {
		return nil, fmt.Errorf("workflow %q not found", name)
	}
	return &workflow, nil
}

// ResolveRequirement resolves a requirement to its effective approvers and
// threshold. It only describes simple policies; see Policy.From for the rest.
func (c *Config) ResolveRequirement(req Requirement) (approvers []string, minApprovals int, requireAll bool) {
	if req.Policy != "" {
		policy := c.Policies[req.Policy]
		approvers = policy.Approvers
		minApprovals = policy.MinApprovals
		requireAll = policy.RequireAll
	} else {
		approvers = req.Approvers
	}

	// Requirement can override policy settings
	if req.MinApprovals > 0 {
		minApprovals = req.MinApprovals
	}
	if req.RequireAll {
		requireAll = true
	}

	// If neither min_approvals nor require_all is set, default to require_all
	if minApprovals == 0 && !requireAll {
		requireAll = true
	}
	return approvers, minApprovals, requireAll
}

// ApproversFor returns every user and team that can take part in a requirement.
func (c *Config) ApproversFor(req Requirement) []string {
	if req.Policy != "" {
		return c.Policies[req.Policy].AllApprovers()
	}
	return req.Approvers
}

// UsersFor returns the individual users (not teams) named by a requirement.
func (c *Config) UsersFor(req Requirement) []string {
	var users []string
	for _, a := range c.ApproversFor(req) {
		if !IsTeam(a) && !slices.Contains(users, a) {
			users = append(users, a)
		}
	}
	return users
}

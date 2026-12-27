package action

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/approval"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
)

// TemplateData is what custom issue templates can use. Values that come from
// users are already safe to place in Markdown.
type TemplateData struct {
	Title           string
	Description     string
	Workflow        string
	Version         string
	PreviousVersion string
	Requestor       string
	Environment     string
	RunURL          string
	RepoURL         string
	CommitSHA       string
	CommitURL       string
	Branch          string
	Groups          []GroupTemplateData
	GroupsTable     string // Pre-rendered markdown table
	EvidenceTable   string // Attached evidence, as a markdown table
	ApprovalStatus  string // pending, approved, denied, expired or cancelled
	SlashOnly       bool   // Only /approve and /deny count
	CreatedAt       string // When the request was made
	Timestamp       string // Same as CreatedAt
}

// GroupTemplateData contains data for a single approval group.
type GroupTemplateData struct {
	Name        string
	Approvers   []string
	Required    string // e.g. "all of 3" or "2 of 3"
	Current     int
	StatusEmoji string
	StatusText  string
	Satisfied   bool
}

// DefaultIssueTemplate is used when a workflow has no issue.body or body_file.
const DefaultIssueTemplate = `## 🚀 {{.Title}}
{{- if .Description}}

{{.Description}}
{{- end}}

### Request Information

- **Status:** {{.ApprovalStatus}}
- **Requested by:** @{{.Requestor}}
{{- if .Version}}
- **Version:** ` + "`{{.Version}}`" + `
{{- end}}
{{- if .Environment}}
- **Environment:** {{.Environment}}
{{- end}}
{{- if .Branch}}
- **Branch:** ` + "`{{.Branch}}`" + `
{{- end}}
- **Commit:** [{{slice .CommitSHA 0 7}}]({{.CommitURL}})
{{- if .RunURL}}
- **Workflow Run:** [View Run]({{.RunURL}})
{{- end}}
- **Requested at:** {{.CreatedAt}}

{{if .EvidenceTable -}}
### Evidence

{{.EvidenceTable}}
If any of this changes, the request is cancelled.

{{end -}}
### Approval Requirements

This request can be approved by **any one** of the following groups:

{{.GroupsTable}}
### How to Respond

{{if .SlashOnly -}}
- **To approve:** comment ` + "`/approve`" + `
- **To deny:** comment ` + "`/deny`" + `, optionally followed by a reason
{{- else -}}
- **To approve:** comment ` + "`/approve`, `approve`, `approved`, `lgtm` or `yes`" + `
- **To deny:** comment ` + "`/deny`" + ` (optionally followed by a reason), ` + "`deny`, `denied`, `reject`, `rejected` or `no`" + `
{{- end}}

Edited comments do not count as approval.
`

var templateFuncs = template.FuncMap{
	"slice": func(s string, start, end int) string {
		start, end = max(start, 0), min(end, len(s))
		if start >= end {
			return ""
		}
		return s[start:end]
	},
	"upper":    strings.ToUpper,
	"lower":    strings.ToLower,
	"title":    func(s string) string { return cases.Title(language.English).String(s) },
	"contains": strings.Contains,
	"replace":  strings.ReplaceAll,
	"split":    strings.Split,
	"join":     strings.Join,
	"default": func(def, val string) string {
		if val == "" {
			return def
		}
		return val
	},
}

func renderTemplate(text string, data TemplateData) (string, error) {
	tmpl, err := template.New("issue").Funcs(templateFuncs).Parse(text)
	if err != nil {
		return "", fmt.Errorf("failed to parse issue template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("failed to render issue template: %w", err)
	}
	return buf.String(), nil
}

// loadTemplateFile loads a template, relative to the .github directory.
func loadTemplateFile(path string) (string, error) {
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, ".github/") {
		path = ".github/" + path
	}
	if !filepath.IsLocal(path) {
		return "", fmt.Errorf("issue.body_file %q must be inside the repository", path)
	}
	content, err := os.ReadFile(path) // #nosec G304 -- checked to be inside the repository
	if err != nil {
		return "", fmt.Errorf("failed to read issue.body_file: %w", err)
	}
	return string(content), nil
}

// renderBody renders the visible part of the issue from state and config. The
// result, if there is one, adds approval progress.
func (h *Handler) renderBody(w *config.Workflow, s *IssueState, result *approval.ApprovalResult) (string, error) {
	if w.IsPipeline() {
		return h.renderPipelineBody(w, s, result), nil
	}
	text := DefaultIssueTemplate
	switch {
	case w.Issue.Body != "":
		text = w.Issue.Body
	case w.Issue.BodyFile != "":
		var err error
		if text, err = loadTemplateFile(w.Issue.BodyFile); err != nil {
			return "", err
		}
	}
	data := TemplateData{
		Title:           h.title(w, s),
		Description:     w.Description,
		Workflow:        s.Workflow,
		Version:         s.Version,
		PreviousVersion: s.PreviousTag,
		Requestor:       s.Requestor,
		Environment:     s.Environment,
		RepoURL:         h.repoURL(),
		CommitSHA:       s.CommitSHA,
		CommitURL:       h.repoURL() + "/commit/" + s.CommitSHA,
		Branch:          safeRef(s.Branch),
		Groups:          h.groups(w.Require, result),
		EvidenceTable:   evidenceTable(s.Evidence),
		ApprovalStatus:  s.Status,
		SlashOnly:       w.CommentSettings.SlashOnly(),
		CreatedAt:       displayTime(s.CreatedAt),
		Timestamp:       displayTime(s.CreatedAt),
	}
	if s.RunID != "" {
		data.RunURL = h.repoURL() + "/actions/runs/" + s.RunID
	}
	data.GroupsTable = groupsTable(data.Groups)
	return renderTemplate(text, data)
}

func (h *Handler) title(w *config.Workflow, s *IssueState) string {
	title := w.Issue.Title
	if title == "" {
		title = strings.TrimSpace("Approval Required: " + s.Workflow + " " + s.Version)
	}
	return expandVars(title, map[string]string{
		"version": s.Version, "environment": s.Environment, "workflow": s.Workflow,
	})
}

// groups describes each requirement and its progress.
func (h *Handler) groups(requirements []config.Requirement, result *approval.ApprovalResult) []GroupTemplateData {
	var groups []GroupTemplateData
	for i, r := range requirements {
		g := GroupTemplateData{
			Name:        r.Name(),
			Approvers:   h.config.ApproversFor(r),
			Required:    h.describeRequirement(r),
			StatusEmoji: "⏳",
			StatusText:  "Pending",
		}
		if result != nil && i < len(result.Groups) {
			g.Current = result.Groups[i].Current
			if g.Satisfied = result.Groups[i].Satisfied; g.Satisfied {
				g.StatusEmoji, g.StatusText = "✅", "Satisfied"
			}
		}
		groups = append(groups, g)
	}
	return groups
}

// describeRequirement returns text such as "2 of alice, bob, team:platform".
func (h *Handler) describeRequirement(r config.Requirement) string {
	if policy := h.config.Policies[r.Policy]; r.Policy != "" && policy.UsesAdvancedFormat() {
		var sb strings.Builder
		for i, source := range policy.From {
			sb.WriteString(source.Describe())
			if i < len(policy.From)-1 {
				logic := source.Logic
				if logic == "" {
					logic = policy.GetLogic()
				}
				sb.WriteString(" **" + strings.ToUpper(logic) + "** ")
			}
		}
		return sb.String()
	}
	approvers, minApprovals, requireAll := h.config.ResolveRequirement(r)
	who := strings.Join(approvers, ", ")
	switch {
	case !requireAll:
		return fmt.Sprintf("%d of %s", minApprovals, who)
	case len(approvers) == 1 && !config.IsTeam(approvers[0]):
		return who
	default:
		return "all of " + who
	}
}

func groupsTable(groups []GroupTemplateData) string {
	var sb strings.Builder
	sb.WriteString("| Group | Required | Current | Status |\n|-------|----------|---------|--------|\n")
	for _, g := range groups {
		fmt.Fprintf(&sb, "| %s | %s | %d | %s %s |\n", g.Name, g.Required, g.Current, g.StatusEmoji, g.StatusText)
	}
	return sb.String()
}

func (h *Handler) renderPipelineBody(w *config.Workflow, s *IssueState, result *approval.ApprovalResult) string {
	p := w.Pipeline
	var sb strings.Builder
	fmt.Fprintf(&sb, "## 🚀 Deployment Pipeline: %s\n\n", strings.TrimSpace(s.Workflow+" "+s.Version))
	if w.Description != "" {
		sb.WriteString(w.Description + "\n\n")
	}
	if p.ShouldShowMermaidDiagram() {
		sb.WriteString("### Pipeline Flow\n\n" + pipelineMermaid(s, p) + "\n")
	}
	sb.WriteString("### Deployment Progress\n\n" + pipelineTable(s, p) + "\n")

	switch s.Status {
	case statusPending:
		stage := p.Stages[s.CurrentStage]
		fmt.Fprintf(&sb, "**Current stage:** %s\n\n", strings.ToUpper(stage.Name))
		sb.WriteString(groupsTable(h.groups([]config.Requirement{stage.Requirement()}, result)) + "\n")
		if si := s.subIssueFor(stage.Name); si != nil {
			fmt.Fprintf(&sb, "Approve this stage in #%d. `/deny` works here as well.\n\n", si.IssueNumber)
		} else if w.CommentSettings.ShouldShowQuickActions() {
			sb.WriteString("### ⚡ Quick Actions\n\n| Action | Command |\n|--------|---------|\n")
			fmt.Fprintf(&sb, "| ✅ Approve the **%s** stage | `/approve` |\n", strings.ToUpper(stage.Name))
			sb.WriteString("| ❌ Deny and stop the pipeline | `/deny [reason]` |\n\n")
			if !w.CommentSettings.SlashOnly() {
				sb.WriteString("`approve`, `lgtm` and `yes` also approve; `deny`, `reject` and `no` also deny.\n\n")
			}
		}
	case statusApproved:
		sb.WriteString("### ✅ Pipeline Complete\n\nAll stages have been approved.\n\n")
	case statusDenied:
		fmt.Fprintf(&sb, "### ❌ Denied by @%s\n\n", s.Denier)
	default:
		fmt.Fprintf(&sb, "### Request %s\n\n", s.Status)
	}

	if len(s.SubIssues) > 0 {
		sb.WriteString("### Approval Sub-Issues\n\n| Stage | Sub-Issue | Status |\n|-------|-----------|--------|\n")
		for _, si := range s.SubIssues {
			fmt.Fprintf(&sb, "| %s | #%d | %s |\n", strings.ToUpper(si.Stage), si.IssueNumber, si.Status)
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### Request Information\n\n")
	fmt.Fprintf(&sb, "- **Requested by:** @%s\n", s.Requestor)
	if s.Version != "" {
		fmt.Fprintf(&sb, "- **Version:** `%s`\n", s.Version)
	}
	if s.Environment != "" {
		fmt.Fprintf(&sb, "- **Environment:** %s\n", s.Environment)
	}
	if s.Branch != "" {
		fmt.Fprintf(&sb, "- **Branch:** `%s`\n", safeRef(s.Branch))
	}
	fmt.Fprintf(&sb, "- **Commit:** [%s](%s/commit/%s)\n", shortSHA(s.CommitSHA), h.repoURL(), s.CommitSHA)
	if s.PreviousTag != "" {
		fmt.Fprintf(&sb, "- **Previous version:** `%s`\n", safeRef(s.PreviousTag))
	}
	fmt.Fprintf(&sb, "- **Requested at:** %s\n\n", displayTime(s.CreatedAt))

	if len(s.Evidence) > 0 {
		sb.WriteString("### Evidence\n\n" + evidenceTable(s.Evidence) + "\nIf any of this changes, the request is cancelled.\n\n")
	}
	if len(s.PRs) > 0 {
		sb.WriteString("### Pull Requests in this Release\n\n| PR | Title | Author |\n|----|-------|--------|\n")
		for _, pr := range s.PRs {
			fmt.Fprintf(&sb, "| [#%d](%s/pull/%d) | %s | %s |\n", pr.Number, h.repoURL(), pr.Number, safeInline(pr.Title), safeInline(pr.Author))
		}
		sb.WriteString(omitted(s.OmittedPRs) + "\n")
	}
	if len(s.Commits) > 0 {
		sb.WriteString("### Commits\n\n")
		for _, c := range s.Commits {
			fmt.Fprintf(&sb, "- [`%s`](%s/commit/%s) %s\n", shortSHA(c.SHA), h.repoURL(), c.SHA, safeInline(c.Message))
		}
		sb.WriteString(omitted(s.OmittedCommits) + "\n")
	}
	return sb.String()
}

func omitted(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("\n_…and %d more._\n", n)
}

func (s *IssueState) completion(stage string) *StageCompletion {
	i := slices.IndexFunc(s.StageHistory, func(c StageCompletion) bool { return c.Stage == stage })
	if i < 0 {
		return nil
	}
	return &s.StageHistory[i]
}

func pipelineTable(s *IssueState, p *config.PipelineConfig) string {
	var sb strings.Builder
	sb.WriteString("| Stage | Status | Approved by | Time (UTC) |\n|-------|--------|-------------|------|\n")
	for i, stage := range p.Stages {
		status, approver, at := "⬜ Pending", "-", "-"
		switch c := s.completion(stage.Name); {
		case c != nil:
			status, approver, at = "✅ Approved", mentions(c.Approvers), displayTime(c.ApprovedAt)
			if len(c.Approvers) == 0 {
				status, approver = "🤖 Auto-approved", "auto"
			}
		case stage.AutoApprove:
			status = "🤖 Auto"
		case i == s.CurrentStage && s.Status == statusPending:
			status = "⏳ Awaiting"
		case i == s.CurrentStage && s.Status == statusDenied:
			status = "❌ Denied"
		}
		fmt.Fprintf(&sb, "| %s | %s | %s | %s |\n", strings.ToUpper(stage.Name), status, approver, at)
	}
	return sb.String()
}

// pipelineMermaid draws the stages. Nodes are numbered because a stage name
// such as "end" is a Mermaid keyword.
func pipelineMermaid(s *IssueState, p *config.PipelineConfig) string {
	var nodes, links strings.Builder
	classes := map[string][]string{}
	for i, stage := range p.Stages {
		emoji, class := "⬜", "pending"
		switch c := s.completion(stage.Name); {
		case c != nil && len(c.Approvers) == 0:
			emoji, class = "🤖", "completed"
		case c != nil:
			emoji, class = "✅", "completed"
		case i == s.CurrentStage && s.Status == statusPending:
			emoji, class = "⏳", "current"
		case stage.AutoApprove:
			emoji, class = "🤖", "autoApprove"
		}
		id := "S" + strconv.Itoa(i)
		classes[class] = append(classes[class], id)
		fmt.Fprintf(&nodes, "    %s(\"%s %s\")\n", id, emoji, strings.ToUpper(stage.Name))
		if i > 0 {
			links.WriteString(" --> ")
		}
		links.WriteString(id)
	}
	out := "```mermaid\nflowchart LR\n" + nodes.String() + "    " + links.String() + "\n" +
		"    classDef completed fill:#28a745,stroke:#1e7e34,color:#fff\n" +
		"    classDef current fill:#ffc107,stroke:#d39e00,color:#000\n" +
		"    classDef pending fill:#6c757d,stroke:#545b62,color:#fff\n" +
		"    classDef autoApprove fill:#17a2b8,stroke:#117a8b,color:#fff\n"
	for _, class := range []string{"completed", "current", "pending", "autoApprove"} {
		if ids := classes[class]; len(ids) > 0 {
			out += "    class " + strings.Join(ids, ",") + " " + class + "\n"
		}
	}
	return out + "```\n"
}

func shortSHA(sha string) string { return sha[:min(7, len(sha))] }

func displayTime(rfc3339 string) string {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return "-"
	}
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// mentions formats users for display. Teams are named but not notified.
func mentions(approvers []string) string {
	out := make([]string, len(approvers))
	for i, a := range approvers {
		if config.IsTeam(a) {
			out[i] = "team " + config.ParseTeam(a)
		} else {
			out[i] = "@" + a
		}
	}
	return strings.Join(out, ", ")
}

// expandVars replaces {{name}} placeholders in one pass, so that a value
// containing a placeholder is left alone.
func expandVars(s string, vars map[string]string) string {
	var pairs []string
	for name, value := range vars {
		pairs = append(pairs, "{{"+name+"}}", value)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

var (
	unsafeRef = regexp.MustCompile(`[^\p{L}\p{N}._/+#-]`)
	// The zero-width space after @ stops a title from notifying people.
	inlineEscaper = strings.NewReplacer(
		`\`, `\\`, "`", "\\`", `*`, `\*`, `_`, `\_`, `~`, `\~`, `[`, `\[`, `]`, `\]`, `|`, `\|`,
		`&`, `&amp;`, `<`, `&lt;`, `>`, `&gt;`, `@`, "@\u200b",
	)
)

// safeRef makes a git ref name safe anywhere in Markdown.
func safeRef(ref string) string { return unsafeRef.ReplaceAllString(ref, "?") }

// safeInline makes untrusted text safe on one line of Markdown.
func safeInline(s string) string {
	return inlineEscaper.Replace(strings.Join(strings.Fields(s), " "))
}

// firstLine returns the first line of s, cut to at most n characters.
func firstLine(s string, n int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if r := []rune(strings.TrimSpace(s)); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return strings.TrimSpace(s)
}

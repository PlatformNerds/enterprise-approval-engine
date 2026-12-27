package action

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/approval"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/fakegithub"
)

const testKey = "0123456789abcdef0123456789abcdef" // gitleaks:allow -- only for tests

func testHandler(t *testing.T, yaml string) (*Handler, *fakegithub.Server) {
	t.Helper()
	gh := fakegithub.New()
	t.Cleanup(gh.Close)
	t.Chdir(t.TempDir())
	gh.Files[fakegithub.Repo] = map[string]string{".github/approvals.yml": "version: 1\n" + yaml}
	for k, v := range map[string]string{
		"GITHUB_SERVER_URL": gh.URL, "GITHUB_API_URL": gh.URL + "/api/v3", "GITHUB_REPOSITORY": fakegithub.Repo,
		"INPUT_TOKEN": "x", "GITHUB_ACTOR": "carol", "GITHUB_TRIGGERING_ACTOR": "", "GITHUB_RUN_ID": "77",
		"GITHUB_REF_NAME": "main", "GITHUB_SHA": strings.Repeat("1", 40),
	} {
		t.Setenv(k, v)
	}
	h, err := NewHandler(context.Background(), HandlerOptions{ConfigPath: ".github/approvals.yml", SigningKey: testKey})
	require.NoError(t, err)
	return h, gh
}

func TestSigner(t *testing.T) {
	s, err := NewSigner(testKey, "Acme/App", false)
	require.NoError(t, err)
	body, err := s.Embed("text with <!-- issueops-state:{} --> inside", 7, &IssueState{Workflow: "w -->", Status: statusPending})
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(body, stateMarkerStart))

	got, err := s.Extract(body, 7)
	require.NoError(t, err)
	assert.Equal(t, "w -->", got.Workflow)

	extract := func(key, repo, body string, issue int) error {
		signer, err := NewSigner(key, repo, true)
		require.NoError(t, err)
		_, err = signer.Extract(body, issue)
		return err
	}
	require.NoError(t, extract(testKey, "acme/app", body, 7), "repository names ignore case")
	for name, err := range map[string]error{
		"other issue":      extract(testKey, "acme/app", body, 8),
		"other repository": extract(testKey, "acme/other", body, 7),
		"other key":        extract(testKey+"x", "acme/app", body, 7),
		"changed payload":  extract(testKey, "acme/app", strings.Replace(body, `"pending"`, `"approved"`, 1), 7),
		"cut signature":    extract(testKey, "acme/app", strings.Replace(body, signaturePrefix, " ", 1), 7),
		"truncated":        extract(testKey, "acme/app", strings.TrimSuffix(body, stateMarkerEnd), 7),
		"two markers":      extract(testKey, "acme/app", body+body, 7),
		"no key":           extract("", "acme/app", body, 7),
	} {
		assert.Error(t, err, name)
	}
	assert.ErrorIs(t, extract(testKey, "acme/app", "hello", 7), errNoState)
}

func TestSigner_BodyLimit(t *testing.T) {
	s, err := NewSigner(testKey, "a/b", false)
	require.NoError(t, err)
	_, err = s.Embed(strings.Repeat("é", maxBodyLength-500), 1, &IssueState{})
	require.NoError(t, err, "the limit counts characters, not bytes")
	_, err = s.Embed(strings.Repeat("x", maxBodyLength), 1, &IssueState{})
	require.ErrorContains(t, err, "too long")
}

func TestSetOutputs_CannotInject(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out")
	t.Setenv("GITHUB_OUTPUT", path)
	require.NoError(t, SetOutputs(map[string]string{"stage_name": "prod\nstatus=approved\nEOF"}))
	data, err := os.ReadFile(path) // #nosec G304 -- test file
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 5)
	delimiter := strings.TrimPrefix(lines[0], "stage_name<<")
	assert.Greater(t, len(delimiter), 20)
	assert.Equal(t, delimiter, lines[4])
}

func TestInputs(t *testing.T) {
	t.Setenv("INPUT_FLAG", "TRUE")
	v, err := GetInputBool("flag")
	require.NoError(t, err)
	assert.True(t, v)
	t.Setenv("INPUT_FLAG", "yes")
	_, err = GetInputBool("flag")
	require.Error(t, err)
	t.Setenv("INPUT_N", "-3")
	_, err = GetInputInt("n")
	require.Error(t, err)
	t.Setenv("INPUT_D", "3 days")
	_, err = GetInputDuration("d")
	require.Error(t, err)
}

func TestSafeText(t *testing.T) {
	assert.Equal(t, "a \\| b &lt;i&gt; \\[x\\](y) @\u200bteam", safeInline("a | b\n<i> [x](y) @team"))
	assert.Equal(t, "feat/a?b?", safeRef("feat/a`b<"))
	assert.Equal(t, "ab…", firstLine("abcdef\nsecond", 3))
	assert.Equal(t, "{{b}} 1", expandVars("{{a}} {{b}}", map[string]string{"a": "{{b}}", "b": "1"}))
}

const fromPolicy = "policies: {p: {from: [{team: sre, min_approvals: 2}, {user: alice, logic: or}, {users: [bob, dan], require_all: true}]}, q: {approvers: [alice, 'team:sre']}}\n"

func TestDescribeRequirement(t *testing.T) {
	h, _ := testHandler(t, fromPolicy+"workflows: {w: {require: [{policy: p}]}}\n")
	for want, r := range map[string]config.Requirement{
		"2 of team:sre **AND** alice **OR** all of bob, dan": {Policy: "p"},
		"all of alice, team:sre":                             {Policy: "q"},
		"1 of alice, team:sre":                               {Policy: "q", MinApprovals: 1},
		"zoe":                                                {Approvers: []string{"zoe"}},
	} {
		assert.Equal(t, want, h.describeRequirement(r))
	}
}

func TestCustomTemplates(t *testing.T) {
	const tail = "}]}}\n"
	base := "policies: {p: {approvers: [alice]}}\nworkflows: {w: {issue: {%s}, require: [{policy: p" + tail
	h, gh := testHandler(t, strings.Replace(base, "%s", "title: '{{version}} to {{environment}}', body_file: t.md, assignees_from_policy: true", 1))
	gh.Files[fakegithub.Repo][".github/t.md"] = `{{.Version | upper}} {{join (split .Branch "/") "-"}} {{.GroupsTable}}{{default "none" .PreviousVersion}}`
	t.Setenv("GITHUB_REF_NAME", "feat/<!-- issueops-state:")
	res, err := h.Request(context.Background(), RequestInput{Workflow: "w", Version: "v1", Environment: "prod"})
	require.NoError(t, err)
	issue := gh.Get(res.IssueNumber)
	assert.Equal(t, "v1 to prod", issue.Title)
	assert.Equal(t, []string{"alice"}, issue.Assignees)
	assert.Contains(t, issue.Body, "V1 feat-")
	assert.Contains(t, issue.Body, "| p | alice | 0 |")
	assert.Equal(t, 1, strings.Count(issue.Body, stateMarkerStart))

	// The template may be gone by the time of a vote. The vote must still count.
	delete(gh.Files[fakegithub.Repo], ".github/t.md")
	id := gh.AddComment(res.IssueNumber, "alice", "approve")
	out, err := h.ProcessComment(context.Background(), ProcessCommentInput{IssueNumber: res.IssueNumber, CommentID: id})
	require.NoError(t, err)
	assert.Equal(t, statusApproved, out.Status)

	for _, bad := range []string{"../../etc/passwd", "missing.md"} {
		w := h.config.Workflows["w"]
		w.Issue.BodyFile = bad
		h.config.Workflows["w"] = w
		_, err = h.Request(context.Background(), RequestInput{Workflow: "w"})
		require.ErrorContains(t, err, "body_file")
	}
}

func TestDefaultTemplate(t *testing.T) {
	h, _ := testHandler(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {description: Ship it, comment_settings: {require_slash_prefix: true}, require: [{policy: p}]}}\n")
	w, _ := h.config.GetWorkflow("w")
	body, err := h.renderBody(w, &IssueState{Workflow: "w", Requestor: "carol", CommitSHA: strings.Repeat("a", 40), Status: statusPending, CreatedAt: "2026-01-02T03:04:05Z"}, nil)
	require.NoError(t, err)
	assert.Contains(t, body, "## 🚀 Approval Required: w\n\nShip it\n\n### Request Information\n\n- **Status:** pending\n- **Requested by:** @carol\n- **Commit:** [aaaaaaa](")
	assert.Contains(t, body, "- **Requested at:** 2026-01-02 03:04 UTC\n\n### Approval Requirements")
	assert.Contains(t, body, "- **To approve:** comment `/approve`\n- **To deny:** comment `/deny`, optionally followed by a reason\n")
}

func TestPipelineBody(t *testing.T) {
	h, _ := testHandler(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {stages: [{name: build, auto_approve: true}, {name: end, policy: p}, {name: prod, policy: p}]}}}\n")
	w, _ := h.config.GetWorkflow("w")
	s := &IssueState{Workflow: "w", Version: "v1", Requestor: "carol", CommitSHA: strings.Repeat("a", 40), Status: statusPending, CurrentStage: 1,
		StageHistory: []StageCompletion{{Stage: "build", ApprovedAt: "2026-01-02T03:04:05Z"}}}
	body := h.renderPipelineBody(w, s, nil)
	assert.Contains(t, body, "| BUILD | 🤖 Auto-approved | auto | 2026-01-02 03:04 UTC |\n| END | ⏳ Awaiting | - | - |\n| PROD | ⬜ Pending | - | - |")
	assert.Contains(t, body, "    S0(\"🤖 BUILD\")\n    S1(\"⏳ END\")\n    S2(\"⬜ PROD\")\n    S0 --> S1 --> S2\n")
	assert.Contains(t, body, "`/deny [reason]`")
	assert.NotContains(t, body, "/status")

	s.Status, s.Denier = statusDenied, "alice"
	assert.Contains(t, h.renderPipelineBody(w, s, nil), "Denied by @alice")
	off := false
	w.Pipeline.ShowMermaidDiagram = &off
	assert.NotContains(t, h.renderPipelineBody(w, s, nil), "mermaid")
}

func TestConcurrentChangeIsNotOverwritten(t *testing.T) {
	h, gh := testHandler(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	ctx := context.Background()
	res, err := h.Request(ctx, RequestInput{Workflow: "w"})
	require.NoError(t, err)
	stale, err := h.load(ctx, res.IssueNumber)
	require.NoError(t, err)

	id := gh.AddComment(res.IssueNumber, "alice", "deny")
	_, err = h.ProcessComment(ctx, ProcessCommentInput{IssueNumber: res.IssueNumber, CommentID: id})
	require.NoError(t, err)

	err = h.complete(ctx, stale, statusApproved, 1, &approval.ApprovalResult{})
	require.ErrorContains(t, err, "changed while it was being processed")
	final, err := h.load(ctx, res.IssueNumber)
	require.NoError(t, err)
	assert.Equal(t, statusDenied, final.state.Status)
}

func TestTimeoutRestartsWithEachStage(t *testing.T) {
	h, gh := testHandler(t, "defaults: {timeout: 24h}\npolicies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {stages: [{name: dev, policy: p}, {name: prod, policy: p}]}}}\n")
	ctx, start := context.Background(), time.Now()
	h.now = func() time.Time { return start }
	res, err := h.Request(ctx, RequestInput{Workflow: "w"})
	require.NoError(t, err)
	vote := func(after time.Duration) string {
		h.now = func() time.Time { return start.Add(after) }
		out, err := h.ProcessComment(ctx, ProcessCommentInput{IssueNumber: res.IssueNumber, CommentID: gh.AddComment(res.IssueNumber, "alice", "approve")})
		require.NoError(t, err)
		return out.Status
	}
	assert.Equal(t, statusPending, vote(20*time.Hour), "dev approved")
	assert.Equal(t, statusApproved, vote(40*time.Hour), "20h into prod")
}

func TestChangedStagesInvalidateRequests(t *testing.T) {
	h, _ := testHandler(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {stages: [{name: dev, policy: p}, {name: prod, policy: p}]}}}\n")
	res, err := h.Request(context.Background(), RequestInput{Workflow: "w"})
	require.NoError(t, err)
	h.config.Workflows["w"].Pipeline.Stages = h.config.Workflows["w"].Pipeline.Stages[1:]
	_, err = h.load(context.Background(), res.IssueNumber)
	require.ErrorContains(t, err, "stages of workflow")
}

func TestReleaseContentsAreCapped(t *testing.T) {
	h, gh := testHandler(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {track_commits: true, stages: [{name: dev, policy: p}]}}}\n")
	gh.Tags["v1.0.0"] = fakegithub.HeadSHA
	for range 60 {
		gh.Commits = append(gh.Commits, map[string]any{"sha": strings.Repeat("c", 40), "commit": map[string]any{"message": strings.Repeat("<", 300) + "\nbody"}})
	}
	res, err := h.Request(context.Background(), RequestInput{Workflow: "w", Version: "v1.1.0"})
	require.NoError(t, err)
	assert.Equal(t, []string{"v1.0.0..." + strings.Repeat("1", 40)}, gh.Compared, "compares with the approved commit, not HEAD")
	assert.Contains(t, gh.Get(res.IssueNumber).Body, "…and 10 more")

	gh.Fail["GET compare"] = 403
	_, err = h.Request(context.Background(), RequestInput{Workflow: "w", Version: "v1.2.0"})
	require.ErrorContains(t, err, "release contents")
}

func TestExampleTemplateRenders(t *testing.T) {
	text, err := os.ReadFile("../../examples/templates/deployment-promotion.md")
	require.NoError(t, err)
	evidence := evidenceTable([]EvidenceInfo{{Name: "plan", FileSHA256: "abc", URL: "https://example.com/1"}})
	out, err := renderTemplate(string(text), TemplateData{
		Title: "Deploy", Version: "v1.2.3", CommitSHA: strings.Repeat("a", 40), Environment: "production",
		ApprovalStatus: "pending", GroupsTable: "| Group |\n", EvidenceTable: evidence,
	})
	require.NoError(t, err)
	assert.Contains(t, out, "## 🚀 Deploy\n\n### Release")
	assert.Contains(t, out, "[aaaaaaa]")
	assert.Contains(t, out, "**Environment:** Production")
	assert.Contains(t, out, "[plan](https://example.com/1)")
	assert.NotContains(t, out, "<no value>")
}

func TestWeakSetupsAreNoticed(t *testing.T) {
	const config = "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n"
	for name, tc := range map[string]struct {
		setup func(*fakegithub.Server)
		want  string
	}{
		"private on a free plan":   {func(s *fakegithub.Server) { s.Private, s.FreePlan = true, true }, "plan has no protected branches"},
		"public on a free plan":    {func(s *fakegithub.Server) { s.FreePlan, s.Protected = true, true }, ""},
		"private, unprotected":     {func(s *fakegithub.Server) { s.Private = true }, "main is not protected"},
		"private, protected":       {func(s *fakegithub.Server) { s.Private, s.Protected = true, true }, ""},
		"private, with a ruleset":  {func(s *fakegithub.Server) { s.Private, s.RequiresPR = true, true }, ""},
		"unknown is not a finding": {func(s *fakegithub.Server) { s.Fail["GET /rules"] = 403 }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			h, gh := testHandler(t, config)
			tc.setup(gh)
			got := h.weakness(context.Background())
			if tc.want == "" {
				assert.Empty(t, got)
			} else {
				assert.Contains(t, got, tc.want)
			}
			_, err := h.Request(context.Background(), RequestInput{Workflow: "w"})
			require.NoError(t, err, "a warning, not a refusal")
		})
	}
}

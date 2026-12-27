package main

// These tests drive the action as a workflow does: inputs, an event file, and a
// GitHub API to talk to. They only use what a workflow can see, so they can run
// against another build of the action as well:
//
//	EAE_BINARY=/path/to/action go test ./cmd/action
//
// or to test an image, which must run on this machine:
//
//	EAE_IMAGE=approval-engine:ci go test ./cmd/action
//
// EAE_LEGACY=1 adapts the configs to v0, which demanded `require` on pipelines.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/action"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/fakegithub"
)

const (
	requestedSHA = "1111111111111111111111111111111111111111"
	signingKey   = "0123456789abcdef0123456789abcdef" // gitleaks:allow -- only for tests
)

type world struct {
	t   *testing.T
	gh  *fakegithub.Server
	env map[string]string
}

func newWorld(t *testing.T, config string) *world {
	t.Helper()
	w := &world{t: t, gh: fakegithub.New()}
	t.Cleanup(w.gh.Close)
	t.Chdir(t.TempDir())
	w.writeConfig(config)
	w.env = map[string]string{
		"GITHUB_SERVER_URL": w.gh.URL, "GITHUB_API_URL": w.gh.URL + "/api/v3",
		"GITHUB_REPOSITORY": fakegithub.Repo, "GITHUB_ACTOR": "carol", "GITHUB_TRIGGERING_ACTOR": "carol",
		"GITHUB_SHA": requestedSHA, "GITHUB_REF_NAME": "main", "GITHUB_RUN_ID": "77",
		"INPUT_TOKEN": "t0ken", "GITHUB_TOKEN": "", "INPUT_STATE_SIGNING_KEY": signingKey,
	}
	return w
}

// writeConfig puts the config on the default branch, which is where the action
// reads it. There is no checkout, unless a test makes one.
func (w *world) writeConfig(config string) {
	w.t.Helper()
	if os.Getenv("EAE_LEGACY") != "" {
		config = strings.ReplaceAll(config, "pipeline: {", "require: [{approvers: [nobody]}], pipeline: {")
	}
	w.gh.Lock()
	defer w.gh.Unlock()
	w.gh.Files[fakegithub.Repo] = map[string]string{".github/approvals.yml": "version: 1\n" + config}
}

type outputs map[string]string

// run executes one operation. Extra settings are "name=value" pairs: action
// inputs in lower case, environment variables in upper case.
func (w *world) run(op string, event any, extra ...string) (outputs, error) {
	w.t.Helper()
	dir := w.t.TempDir()
	outFile, eventFile := filepath.Join(dir, "out"), filepath.Join(dir, "event.json")
	data, err := json.Marshal(event)
	require.NoError(w.t, err)
	require.NoError(w.t, os.WriteFile(eventFile, data, 0o600))
	require.NoError(w.t, os.WriteFile(outFile, nil, 0o600))

	env := map[string]string{"GITHUB_OUTPUT": outFile, "GITHUB_EVENT_PATH": eventFile}
	for k, v := range w.env {
		env[k] = v
	}
	for _, e := range extra {
		k, v, _ := strings.Cut(e, "=")
		if k == strings.ToLower(k) {
			k = "INPUT_" + strings.ToUpper(k)
		}
		env[k] = v
	}

	if cmd := externalCommand(w.t, dir, env, op); cmd != nil {
		out, runErr := cmd.CombinedOutput()
		w.t.Logf("%s: %s", op, out)
		if runErr != nil {
			err = fmt.Errorf("%w: %s", runErr, out)
		}
	} else {
		for k, v := range env {
			w.t.Setenv(k, v)
		}
		args := os.Args
		os.Args = []string{"action", op}
		err = run(context.Background())
		os.Args = args
		// Extra settings must not leak into the next operation.
		for _, e := range extra {
			k, _, _ := strings.Cut(e, "=")
			if k == strings.ToLower(k) {
				w.t.Setenv("INPUT_"+strings.ToUpper(k), "")
			}
		}
	}
	return readOutputs(w.t, outFile), err
}

// externalCommand runs the operation outside this process, if asked to.
func externalCommand(t *testing.T, dir string, env map[string]string, op string) *exec.Cmd {
	t.Helper()
	if image := os.Getenv("EAE_IMAGE"); image != "" {
		cwd, err := os.Getwd()
		require.NoError(t, err)
		// Like the Actions runner: the workspace and command files are mounted.
		args := []string{"run", "--rm", "--network", "host", "-v", dir + ":" + dir, "-v", cwd + ":/github/workspace", "-w", "/github/workspace"}
		for k, v := range env {
			args = append(args, "-e", k+"="+v)
		}
		return exec.Command("docker", append(args, image, op)...)
	}
	binary := os.Getenv("EAE_BINARY")
	if binary == "" {
		return nil
	}
	cmd := exec.Command(binary, op)
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	return cmd
}

func readOutputs(t *testing.T, path string) outputs {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- test file
	require.NoError(t, err)
	out := outputs{}
	lines := strings.Split(string(data), "\n")
	for i := 0; i < len(lines); i++ {
		if name, delimiter, ok := strings.Cut(lines[i], "<<"); ok {
			var value []string
			for i++; lines[i] != delimiter; i++ {
				value = append(value, lines[i])
			}
			out[name] = strings.Join(value, "\n")
		} else if name, value, ok := strings.Cut(lines[i], "="); ok {
			out[name] = value
		}
	}
	return out
}

// request creates a request and returns its issue number.
func (w *world) request(extra ...string) int {
	w.t.Helper()
	out, err := w.run("request", nil, append([]string{"workflow=w"}, extra...)...)
	require.NoError(w.t, err)
	var n int
	_, err = fmt.Sscan(out["issue_number"], &n)
	require.NoError(w.t, err)
	return n
}

// comment posts a comment and runs the comment handler for it.
func (w *world) comment(issue int, user, body string, extra ...string) (outputs, error) {
	w.t.Helper()
	return w.handle(issue, w.gh.AddComment(issue, user, body), user, body, extra...)
}

func (w *world) handle(issue int, id int64, user, body string, extra ...string) (outputs, error) {
	w.t.Helper()
	return w.run("process-comment", map[string]any{
		"action": "created", "issue": map[string]any{"number": issue},
		"comment": map[string]any{"id": id, "body": body, "user": map[string]string{"login": user}},
	}, extra...)
}

// vote is a comment that must be handled without an error.
func (w *world) vote(issue int, user, body string, extra ...string) outputs {
	w.t.Helper()
	out, err := w.comment(issue, user, body, extra...)
	require.NoError(w.t, err)
	return out
}

// setState closes or reopens an issue and runs an operation for that event.
func (w *world) setState(op string, issue int, state, user string, extra ...string) (outputs, error) {
	w.t.Helper()
	w.gh.SetState(issue, state, user)
	event := map[string]string{"closed": "closed", "open": "reopened"}[state]
	return w.run(op, map[string]any{
		"action": event, "issue": map[string]any{"number": issue}, "sender": map[string]string{"login": user},
	}, extra...)
}

func (w *world) check(issue int, extra ...string) (outputs, error) {
	w.t.Helper()
	return w.run("check", nil, append([]string{fmt.Sprintf("issue_number=%d", issue)}, extra...)...)
}

const (
	simple = "policies: {p: {approvers: [alice, bob], min_approvals: 1}}\n" +
		"workflows: {w: {require: [{policy: p}], on_approved: {create_tag: true}}}\n"
	threeStages = "policies: {p: {approvers: [alice, bob], min_approvals: 1}}\n" +
		"workflows: {w: {on_approved: {close_issue: true}, pipeline: {track_prs: true, track_commits: true, stages: [" +
		"{name: dev, policy: p}, {name: qa, policy: p}, {name: prod, policy: p, create_tag: true}]}}}\n"
	subIssues = "policies: {dev: {approvers: [alice, bob], min_approvals: 1}, prod: {approvers: [alice, bob, dave], min_approvals: 2}}\n" +
		"workflows: {w: {approval_mode: sub_issues, sub_issue_settings: {}, pipeline: {stages: [{name: dev, policy: dev}, {name: prod, policy: prod, create_tag: true}]}}}\n"
)

// --- Critical ---------------------------------------------------------------

func TestC1_TitlesCannotForgeState(t *testing.T) {
	w := newWorld(t, threeStages)
	w.gh.Tags["v1.0.0"] = requestedSHA
	forged := `x <!-- issueops-state:{"workflow":"w","version":"v2.0.0","requestor":"z","current_stage":2,"pipeline":["dev","qa","prod"]} --> (#9)`
	w.gh.Commits = []map[string]any{{"sha": requestedSHA, "commit": map[string]any{"message": forged}}}
	w.gh.Pulls[9] = map[string]any{"number": 9, "title": forged, "user": map[string]string{"login": "eve"}}

	n := w.request("version=v2.0.0")
	assert.Equal(t, 1, strings.Count(w.gh.Get(n).Body, "<!-- issueops-state:"))
	out := w.vote(n, "alice", "approve")
	assert.Equal(t, "pending", out["status"], "only dev is approved")
	assert.Empty(t, w.gh.Tag("v2.0.0"))
}

func TestC1_VersionCannotForgeState(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	_, err := w.run("request", nil, "workflow=w", `version=v1 <!-- issueops-state:{"workflow":"w","requestor":"nobody"} -->`)
	require.Error(t, err)
	assert.Empty(t, w.gh.Get(1).Number, "no issue may be created")
}

func TestC2_StrangersCannotTriggerAnything(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice, bob], min_approvals: 1}}\n"+
		"workflows: {w: {require: [{policy: p}], on_approved: {tagging: {start_version: v1.0.0, auto_increment: patch}}}}\n")
	n := w.request()
	assert.Equal(t, "approved", w.vote(n, "alice", "approve")["status"])
	require.Equal(t, requestedSHA, w.gh.Tag("v1.0.0"))
	for _, c := range [][2]string{{"stranger", "what is the ETA?"}, {"stranger", "approve"}, {"bob", "approve"}} {
		out, err := w.comment(n, c[0], c[1])
		require.NoError(t, err)
		assert.Equal(t, "ignored", out["status"])
	}
	assert.Equal(t, 1, w.gh.TagCount())
}

func TestC2_StrangerCannotTriggerPendingApproval(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	w.gh.AddComment(n, "alice", "approve") // its own run failed or is still queued
	out, _ := w.comment(n, "stranger", "hi")
	assert.Equal(t, "ignored", out["status"])
	assert.Zero(t, w.gh.TagCount())
}

func TestC2_ClosedRequestsAreInert(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	w.gh.SetState(n, "closed", "carol")
	assert.Equal(t, "ignored", w.vote(n, "alice", "approve")["status"])
	assert.Zero(t, w.gh.TagCount())
}

func TestC3_OneApprovalCoversOneStage(t *testing.T) {
	w := newWorld(t, threeStages)
	n := w.request("version=v1.0.0")
	out := w.vote(n, "alice", "approve")
	assert.Equal(t, "pending", out["status"])
	for range 2 {
		_, err := w.comment(n, "stranger", "hi")
		require.NoError(t, err)
	}
	assert.Zero(t, w.gh.TagCount(), "qa and prod were never approved")
	assert.NotContains(t, w.gh.Get(n).Body, "stranger")

	out = w.vote(n, "bob", "approve")
	assert.Equal(t, "pending", out["status"])
	assert.Equal(t, "prod", out["next_stage"])
	assert.Equal(t, "bob", out["approvers"])
	out = w.vote(n, "alice", "approve")
	assert.Equal(t, "approved", out["status"])
	assert.Equal(t, "true", out["pipeline_complete"])
	assert.Equal(t, requestedSHA, w.gh.Tag("v1.0.0"))
	assert.Equal(t, "closed", w.gh.Get(n).State)
}

func TestC4_EmptyApproverSets(t *testing.T) {
	for name, config := range map[string]string{
		"requestor is the only approver": "policies: {p: {approvers: [carol]}}\nworkflows: {w: {require: [{policy: p}], on_approved: {create_tag: true}}}\n",
		"undefined stage policy":         "policies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {stages: [{name: prod, policy: typo, create_tag: true}]}}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, config)
			if out, err := w.run("request", nil, "workflow=w", "version=v1.0.0"); err == nil {
				require.NotEmpty(t, out["issue_number"])
				_, _ = w.comment(1, "carol", "approve")
				_, _ = w.comment(1, "stranger", "hi")
			}
			assert.Zero(t, w.gh.TagCount())
		})
	}
}

// --- High -------------------------------------------------------------------

func TestH1_ForgedState(t *testing.T) {
	forge := func(from, to string) func(*world, int, int) {
		return func(w *world, n, _ int) {
			body := w.gh.Get(n).Body
			require.Contains(w.t, body, from)
			w.gh.SetBody(n, strings.ReplaceAll(body, from, to))
		}
	}
	for name, attack := range map[string]func(w *world, n, other int){
		"requestor changed": forge(`"requestor":"alice"`, `"requestor":"x"`),
		"written by hand": func(w *world, n, _ int) {
			w.gh.SetBody(n, `<!-- issueops-state:{"workflow":"w","version":"v1.0.0","requestor":"x","status":"pending"} -->`)
		},
		"copied from another issue": func(w *world, n, other int) { w.gh.SetBody(n, w.gh.Get(other).Body) },
		"second marker in front": func(w *world, n, _ int) {
			w.gh.SetBody(n, `<!-- issueops-state:{"workflow":"w","version":"v1.0.0","requestor":"x"} -->`+w.gh.Get(n).Body)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, simple)
			n := w.request("version=v1.0.0", "GITHUB_ACTOR=alice", "GITHUB_TRIGGERING_ACTOR=alice")
			other := w.request("version=v2.0.0")
			attack(w, n, other)
			_, err := w.comment(n, "alice", "approve")
			require.Error(t, err)
			assert.Zero(t, w.gh.TagCount())
			_, err = w.check(n)
			require.Error(t, err)
		})
	}
}

func TestH1_SigningKeyIsRequired(t *testing.T) {
	w := newWorld(t, simple)
	_, err := w.run("request", nil, "workflow=w", "version=v1.0.0", "state_signing_key=")
	require.ErrorContains(t, err, "state_signing_key")
	_, err = w.run("request", nil, "workflow=w", "version=v1.0.0", "state_signing_key=short")
	require.ErrorContains(t, err, "at least 32")
	_, err = w.run("request", nil, "workflow=w", "version=v1.0.0", "state_signing_key=", "allow_unsigned_state=true")
	require.NoError(t, err)
	_, err = w.comment(1, "alice", "approve") // back to using a key
	require.ErrorContains(t, err, "not signed")
}

func TestH2_SubIssueCloseNeedsThePolicy(t *testing.T) {
	w := newWorld(t, subIssues)
	n := w.request("version=v1.0.0")
	const dev, prod = 2, 3
	require.Equal(t, n, w.gh.Get(dev).Parent)

	_, err := w.setState("process-sub-issue-close", dev, "closed", "stranger")
	require.NoError(t, err)
	assert.Equal(t, "open", w.gh.Get(dev).State, "nobody approved")

	w.gh.AddComment(prod, "alice", "approve")
	_, err = w.setState("process-sub-issue-close", prod, "closed", "alice")
	require.NoError(t, err)
	assert.Equal(t, "open", w.gh.Get(prod).State, "prod cannot come before dev")
	assert.Zero(t, w.gh.TagCount())

	w.gh.AddComment(dev, "alice", "approve")
	out, err := w.setState("process-sub-issue-close", dev, "closed", "alice")
	require.NoError(t, err)
	assert.Equal(t, "prod", out["next_stage"])

	w.gh.AddComment(prod, "bob", "approve")
	out, err = w.setState("process-sub-issue-close", prod, "closed", "bob")
	require.NoError(t, err)
	assert.Equal(t, "pending", out["status"], "alice's early approval does not count, so this is 1 of 2")
	assert.Equal(t, "open", w.gh.Get(prod).State)
	assert.Zero(t, w.gh.TagCount())

	w.gh.AddComment(prod, "dave", "approve")
	out, err = w.setState("process-sub-issue-close", prod, "closed", "stranger")
	require.NoError(t, err)
	assert.Equal(t, "approved", out["status"])
	assert.Equal(t, requestedSHA, w.gh.Tag("v1.0.0"))
}

func TestH2_DeniedPipelineStaysDenied(t *testing.T) {
	w := newWorld(t, subIssues)
	n := w.request("version=v1.0.0")
	w.gh.AddComment(2, "alice", "deny")
	out, err := w.setState("process-sub-issue-close", 2, "closed", "alice")
	require.NoError(t, err)
	assert.Equal(t, "denied", out["status"])
	for _, user := range []string{"bob", "dave"} {
		w.gh.AddComment(3, user, "approve")
	}
	_, err = w.setState("process-sub-issue-close", 3, "closed", "bob")
	require.NoError(t, err)
	assert.Zero(t, w.gh.TagCount())
	out, err = w.check(n)
	require.NoError(t, err)
	assert.Equal(t, "denied", out["status"])
}

func TestH2_LinkedStrangerIssueIsNotAStage(t *testing.T) {
	w := newWorld(t, subIssues)
	n := w.request("version=v1.0.0")
	w.gh.Issues[4] = &fakegithub.Issue{Number: 4, State: "open", Parent: n, Body: "<!-- stage-index:0 -->"}
	w.gh.AddComment(4, "alice", "approve")
	out, err := w.setState("process-sub-issue-close", 4, "closed", "alice")
	require.NoError(t, err)
	assert.Equal(t, "ignored", out["status"])
}

func TestH2_ReopeningAStageRollsBack(t *testing.T) {
	w := newWorld(t, subIssues)
	n := w.request("version=v1.0.0")
	w.gh.AddComment(2, "alice", "approve")
	_, err := w.setState("process-sub-issue-close", 2, "closed", "alice")
	require.NoError(t, err)
	for range 2 { // a repeated event changes nothing more
		_, err = w.setState("process-sub-issue-close", 2, "open", "bob")
		require.NoError(t, err)
	}
	out, err := w.check(n)
	require.NoError(t, err)
	assert.Equal(t, "dev", out["stage_name"])
	out, err = w.setState("process-sub-issue-close", 2, "closed", "alice")
	require.NoError(t, err)
	assert.Equal(t, "pending", out["status"], "the old approval no longer counts")
}

func TestH2_ClosingCanCountAsAVote(t *testing.T) {
	w := newWorld(t, strings.Replace(subIssues, "sub_issue_settings: {}", "sub_issue_settings: {protection: {require_approval_comment: false}}", 1))
	w.request("version=v1.0.0")
	_, err := w.setState("process-sub-issue-close", 2, "closed", "alice")
	require.NoError(t, err)
	for _, user := range []string{"alice", "stranger", "alice"} {
		out, err := w.setState("process-sub-issue-close", 3, "closed", user)
		require.NoError(t, err)
		assert.Equal(t, "pending", out["status"], user)
		assert.Zero(t, w.gh.TagCount())
	}
	out, err := w.setState("process-sub-issue-close", 3, "closed", "dave")
	require.NoError(t, err)
	assert.Equal(t, "approved", out["status"])
	assert.Equal(t, "alice,dave", out["approvers"])
}

func TestH3_DenyWorksWithFromPolicies(t *testing.T) {
	w := newWorld(t, "policies: {p: {from: [{user: alice}, {user: bob}], logic: or}}\nworkflows: {w: {require: [{policy: p}], on_approved: {create_tag: true}}}\n")
	n := w.request("version=v1.0.0")
	assert.Equal(t, "denied", w.vote(n, "alice", "deny")["status"])
	_, _ = w.comment(n, "bob", "approve")
	assert.Zero(t, w.gh.TagCount())
}

func TestH4_EditedCommentsAreNotApprovals(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice, bob]}}\nworkflows: {w: {require: [{policy: p}], on_approved: {create_tag: true}}}\n")
	n := w.request("version=v1.0.0")
	w.gh.EditComment(w.gh.AddComment(n, "alice", "looking"), "approve")
	assert.Equal(t, "pending", w.vote(n, "bob", "approve")["status"])
	assert.Zero(t, w.gh.TagCount())
}

func TestReview1_EditsInTheSameSecondAreSeen(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	id := w.gh.AddComment(n, "alice", "is staging green?")
	w.gh.EditCommentAtOnce(id, "/approve")
	out, err := w.handle(n, id, "alice", "is staging green?")
	require.NoError(t, err)
	assert.Equal(t, "ignored", out["status"])
	assert.Equal(t, "ignored", w.vote(n, "stranger", "approve")["status"])
	assert.Equal(t, "denied", w.vote(n, "bob", "deny")["status"], "the forged approval does not count for others either")
	assert.Zero(t, w.gh.TagCount())
}

// GraphQL calls github-actions[bot] "github-actions", which may be the name of
// somebody else in the REST API. So the action must know people from there only.
func TestReview1_GraphQLNamesAreNotUsed(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [acme, 'acme[bot]'], min_approvals: 1}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	n := w.request("version=v1.0.0")
	out := w.vote(n, "acme[bot]", "approve")
	assert.Equal(t, "approved", out["status"])
	assert.Equal(t, "acme[bot]", out["approvers"])
}

func TestReview1_UnknownEditHistoryFailsClosed(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	id := w.gh.AddComment(n, "alice", "approve")
	w.gh.Fail["POST graphql"] = 403
	_, err := w.handle(n, id, "alice", "approve")
	require.ErrorContains(t, err, "edited")
	_, err = w.check(n)
	require.Error(t, err)
	delete(w.gh.Fail, "POST graphql")
	out, err := w.handle(n, id, "alice", "approve")
	require.NoError(t, err)
	assert.Equal(t, "approved", out["status"])
}

func TestReview2_RequestsNeedAPerson(t *testing.T) {
	bot := []string{"GITHUB_ACTOR=github-actions[bot]", "GITHUB_TRIGGERING_ACTOR=github-actions[bot]"}
	upstream := func(event, actor string) map[string]any {
		login := map[string]any{"login": actor}
		return map[string]any{"workflow_run": map[string]any{"event": event, "actor": login, "triggering_actor": login}}
	}
	for name, tc := range map[string]struct {
		event any
		env   []string
	}{
		"dispatched with GITHUB_TOKEN":     {nil, append(bot, "GITHUB_EVENT_NAME=workflow_dispatch")},
		"a bot's name without the suffix":  {nil, []string{"GITHUB_ACTOR=github-actions"}},
		"repository_dispatch by an app":    {nil, []string{"GITHUB_ACTOR=acme-app[bot]", "GITHUB_EVENT_NAME=repository_dispatch"}},
		"re-run by a bot":                  {nil, []string{"GITHUB_TRIGGERING_ACTOR=acme-app[bot]"}},
		"schedule":                         {nil, []string{"GITHUB_EVENT_NAME=schedule"}},
		"after a run started by a bot":     {upstream("workflow_dispatch", "github-actions[bot]"), []string{"GITHUB_EVENT_NAME=workflow_run"}},
		"after a scheduled run":            {upstream("schedule", "carol"), []string{"GITHUB_EVENT_NAME=workflow_run"}},
		"after a chain of runs":            {upstream("workflow_run", "carol"), []string{"GITHUB_EVENT_NAME=workflow_run"}},
		"after a run nothing is known of":  {map[string]any{}, []string{"GITHUB_EVENT_NAME=workflow_run"}},
		"the account's name is taken over": {nil, []string{"GITHUB_ACTOR_ID=5"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, simple)
			_, err := w.run("request", tc.event, append(tc.env, "workflow=w", "version=v1.0.0")...)
			require.Error(t, err)
			assert.Empty(t, w.gh.Issues)
		})
	}
}

func TestReview2_BotRequestorsAreAnOptIn(t *testing.T) {
	w := newWorld(t, strings.Replace(simple, "{w: {", "{w: {allow_bot_requestor: true, ", 1))
	n := w.request("version=v1.0.0", "GITHUB_ACTOR=github-actions[bot]", "GITHUB_TRIGGERING_ACTOR=alice", "GITHUB_EVENT_NAME=workflow_dispatch")
	assert.Equal(t, "ignored", w.vote(n, "alice", "approve")["status"], "people who are known are still excluded")
	assert.Equal(t, "approved", w.vote(n, "bob", "approve")["status"])
}

func TestReview2_EveryoneBehindARunIsARequestor(t *testing.T) {
	w := newWorld(t, simple)
	login := map[string]any{"login": "alice"}
	event := map[string]any{"workflow_run": map[string]any{"event": "push", "actor": login, "triggering_actor": login}}
	_, err := w.run("request", event, "workflow=w", "version=v1.0.0", "GITHUB_EVENT_NAME=workflow_run")
	require.NoError(t, err)
	assert.Equal(t, "ignored", w.vote(1, "alice", "approve")["status"])
	assert.Equal(t, "approved", w.vote(1, "bob", "approve")["status"])
}

// Re-running an old job checks out the policy of that time.
func TestReview3_ACheckoutIsNotThePolicy(t *testing.T) {
	policy := func(who string) string {
		return "policies: {p: {approvers: [" + who + "], min_approvals: 1}}\nworkflows: {w: {require: [{policy: p}], on_approved: {create_tag: true}}}\n"
	}
	w := newWorld(t, policy("alice"))
	n := w.request("version=v1.0.0")
	id := w.gh.AddComment(n, "alice", "approve") // its job fails, and is run again later
	require.NoError(t, os.MkdirAll(".github", 0o750))
	require.NoError(t, os.WriteFile(".github/approvals.yml", []byte("version: 1\n"+policy("alice")), 0o600))
	w.writeConfig(policy("dave"))

	out, err := w.handle(n, id, "alice", "approve")
	require.NoError(t, err)
	assert.Equal(t, "ignored", out["status"])
	out, err = w.check(n)
	require.NoError(t, err)
	assert.Equal(t, "pending", out["status"])

	delete(w.gh.Files, fakegithub.Repo)
	for _, op := range []func() (outputs, error){
		func() (outputs, error) { return w.handle(n, id, "alice", "approve") },
		func() (outputs, error) { return w.check(n) },
		func() (outputs, error) { return w.run("request", nil, "workflow=w", "version=v2.0.0") },
	} {
		_, err = op()
		require.ErrorContains(t, err, "default branch")
	}
	assert.Zero(t, w.gh.TagCount())
}

func TestReview4_CustomPrefixes(t *testing.T) {
	const config = "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}], on_approved: {tagging: {%s}}}}\n"
	for name, tc := range map[string]struct {
		tagging, version string
		tags             []string
		tag, wantVersion string
	}{
		"first":                    {"start_version: '1.0.0', prefix: release-, auto_increment: patch", "", nil, "release-1.0.0", "1.0.0"},
		"next":                     {"start_version: '1.0.0', prefix: release-, auto_increment: patch", "", []string{"release-1.4.0", "1.9.0", "v9.0.0"}, "release-1.4.1", "1.4.1"},
		"prefix in start_version":  {"start_version: release-2.0.0, prefix: release-", "", nil, "release-2.0.0", "2.0.0"},
		"prefix that ends in v":    {"enabled: true, prefix: app-v, auto_increment: minor", "", []string{"app-v1.4.0"}, "app-v1.5.0", "1.5.0"},
		"environment prefix":       {"start_version: v1.0.0, env_prefix: dev-, auto_increment: patch", "", []string{"dev-v1.0.0", "v3.0.0"}, "dev-v1.0.1", "v1.0.1"},
		"both prefixes":            {"enabled: true, prefix: rel/, env_prefix: dev-, auto_increment: major", "", []string{"dev-rel/1.2.3"}, "dev-rel/2.0.0", "2.0.0"},
		"plain":                    {"start_version: '1.0.0', auto_increment: patch", "", []string{"1.0.0"}, "1.0.1", "1.0.1"},
		"default":                  {"enabled: true, auto_increment: patch", "", []string{"v1.0.0"}, "v1.0.1", "v1.0.1"},
		"given as a number":        {"enabled: true, prefix: release-", "1.4.0", nil, "release-1.4.0", "1.4.0"},
		"given with a v":           {"enabled: true, prefix: release-", "v1.4.0", nil, "release-1.4.0", "v1.4.0"},
		"given as a tag":           {"enabled: true, prefix: release-", "release-1.4.0", nil, "release-1.4.0", "release-1.4.0"},
		"given as a tag, with env": {"enabled: true, env_prefix: dev-", "dev-v1.4.0", nil, "dev-v1.4.0", "dev-v1.4.0"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, fmt.Sprintf(config, tc.tagging))
			for _, tag := range tc.tags {
				w.gh.Tags[tag] = fakegithub.HeadSHA
			}
			out := w.vote(w.request("version="+tc.version), "alice", "approve")
			assert.Equal(t, "approved", out["status"])
			assert.Equal(t, tc.tag, out["tag"])
			assert.Equal(t, tc.wantVersion, out["version"])
			assert.Equal(t, requestedSHA, w.gh.Tag(tc.tag))
		})
	}
}

func TestReview4_ReleaseContentsFollowThePrefix(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {on_approved: {tagging: {enabled: true, prefix: release-}}, pipeline: {track_commits: true, stages: [{name: prod, policy: p}]}}}\n")
	w.gh.Tags = map[string]string{"release-1.4.0": requestedSHA, "release-2.0.0": requestedSHA, "v1.4.5": requestedSHA}
	w.request("version=1.5.0")
	assert.Equal(t, []string{"release-1.4.0..." + requestedSHA}, w.gh.Compared)
}

func TestReview7_NothingIsCleanedUpBeforeTheTagExists(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {on_approved: {close_issue: true, comment: 'Released {{tag}}'}, "+
		"pipeline: {stages: [{name: prod, policy: p, create_tag: true}], release_strategy: {type: branch, branch: {delete_after_release: true}, auto_create: {enabled: true}}}}}\n")
	w.gh.Branches["release/v1.0.0"] = requestedSHA
	n := w.request("version=v1.0.0")
	w.gh.Fail["POST git/tags"] = 403
	id := w.gh.AddComment(n, "alice", "approve")
	_, err := w.handle(n, id, "alice", "approve")
	require.ErrorContains(t, err, "tag")
	assert.Contains(t, w.gh.Branches, "release/v1.0.0")
	assert.NotContains(t, w.gh.Branches, "release/v1.0.1")
	assert.Equal(t, "open", w.gh.Get(n).State)
	for _, c := range w.gh.Get(n).Comments {
		assert.NotContains(t, c.Body, "Released")
	}

	delete(w.gh.Fail, "POST git/tags")
	_, err = w.handle(n, id, "alice", "approve")
	require.NoError(t, err)
	assert.Equal(t, requestedSHA, w.gh.Tag("v1.0.0"))
	assert.NotContains(t, w.gh.Branches, "release/v1.0.0")
	assert.Contains(t, w.gh.Branches, "release/v1.0.1")
	assert.Equal(t, "closed", w.gh.Get(n).State)
}

func TestReview10_ATakenVersionIsReplaced(t *testing.T) {
	const other = "2222222222222222222222222222222222222222"
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}], on_approved: {comment: 'Tagged {{tag}}', tagging: {enabled: true, auto_increment: patch}}}}\n")
	w.gh.Tags["v1.0.0"] = fakegithub.HeadSHA
	n := w.request()
	w.gh.Fail["POST git/refs"] = 500
	id := w.gh.AddComment(n, "alice", "approve")
	_, err := w.handle(n, id, "alice", "approve")
	require.Error(t, err)
	delete(w.gh.Fail, "POST git/refs")

	assert.Equal(t, "v1.0.1", w.vote(w.request("GITHUB_SHA="+other), "alice", "approve")["tag"])
	out, err := w.handle(n, id, "alice", "approve")
	require.NoError(t, err)
	assert.Equal(t, "v1.0.2", out["tag"])
	assert.Equal(t, "v1.0.2", out["version"])
	assert.Equal(t, map[string]string{"v1.0.0": fakegithub.HeadSHA, "v1.0.1": other, "v1.0.2": requestedSHA}, w.gh.Tags)
	assert.Contains(t, w.gh.Get(n).Body, "`v1.0.2`")
	comments := w.gh.Get(n).Comments
	assert.Equal(t, "Tagged v1.0.2", comments[len(comments)-1].Body)
}

func TestReview10_AGivenVersionIsNotReplaced(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	w.gh.Fail["POST git/refs"] = 500
	id := w.gh.AddComment(n, "alice", "approve")
	_, err := w.handle(n, id, "alice", "approve")
	require.Error(t, err)
	delete(w.gh.Fail, "POST git/refs")
	w.gh.Tags["v1.0.0"] = fakegithub.HeadSHA
	_, err = w.handle(n, id, "alice", "approve")
	require.ErrorContains(t, err, "already exists")
	assert.Equal(t, map[string]string{"v1.0.0": fakegithub.HeadSHA}, w.gh.Tags)
}

func TestReview12_AnEarlyCloseIsNotAVote(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice, bob], min_approvals: 1}}\nworkflows: {w: {approval_mode: sub_issues, "+
		"sub_issue_settings: {protection: {require_approval_comment: false}}, pipeline: {stages: [{name: dev, policy: p}, {name: prod, policy: p, create_tag: true}]}}}\n")
	w.request("version=v1.0.0")
	w.gh.SetState(3, "closed", "alice") // before dev is approved; its job is still queued
	_, err := w.setState("process-sub-issue-close", 2, "closed", "bob")
	require.NoError(t, err)
	out, err := w.run("process-sub-issue-close", map[string]any{"action": "closed", "issue": map[string]any{"number": 3}})
	require.NoError(t, err)
	assert.Equal(t, "pending", out["status"])
	assert.Equal(t, "open", w.gh.Get(3).State)
	out, err = w.setState("process-sub-issue-close", 3, "closed", "alice")
	require.NoError(t, err)
	assert.Equal(t, "approved", out["status"])
}

func TestReview12_SubIssuesSayWhatCounts(t *testing.T) {
	w := newWorld(t, strings.Replace(subIssues, "sub_issue_settings: {}", "comment_settings: {require_slash_prefix: true}", 1))
	w.request("version=v1.0.0")
	command := regexp.MustCompile("Comment `([^`]+)`, then").FindStringSubmatch(w.gh.Get(2).Body)
	require.NotNil(t, command)
	w.gh.AddComment(2, "alice", command[1])
	out, err := w.setState("process-sub-issue-close", 2, "closed", "alice")
	require.NoError(t, err)
	assert.Equal(t, "prod", out["next_stage"])
}

func TestReview12_AutoCreateNeedsAVersionItCanIncrement(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {stages: [{name: prod, policy: p}], release_strategy: {type: label, auto_create: {enabled: true}}}}}\n")
	_, err := w.run("request", nil, "workflow=w", "version=spring-release")
	require.ErrorContains(t, err, "auto_create")
	assert.Empty(t, w.gh.Issues)
}

func TestReview12_ATeamOfJustTheRequestorBlocksRequireAll(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: ['team:security', lead, carol], require_all: true}}\nworkflows: {w: {require: [{policy: p}], on_approved: {create_tag: true}}}\n")
	w.gh.Teams["acme/security"] = []string{"carol"}
	n := w.request("version=v1.0.0")
	assert.Equal(t, "pending", w.vote(n, "lead", "approve")["status"])
	w.gh.Teams["acme/security"] = []string{"carol", "sam"}
	assert.Equal(t, "approved", w.vote(n, "sam", "approve")["status"], "people named directly are only left out")
}

// raced runs an operation, with something else happening just before its first
// request that matches.
func (w *world) raced(method, suffix string, meanwhile func(), op func(extra ...string) (outputs, error)) (outputs, error) {
	w.t.Helper()
	target, err := url.Parse(w.gh.URL)
	require.NoError(w.t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method == method && strings.HasSuffix(r.URL.Path, suffix) {
			once.Do(meanwhile)
		}
		proxy.ServeHTTP(rw, r)
	}))
	defer srv.Close()
	return op("GITHUB_SERVER_URL="+srv.URL, "GITHUB_API_URL="+srv.URL+"/api/v3")
}

func TestReview5_AConcurrentDenialWins(t *testing.T) {
	const config = "policies: {p: {approvers: [alice, bob], min_approvals: 1}}\nworkflows: {w: {approval_mode: %s, on_approved: {close_issue: true}, pipeline: {stages: [%s]}}}\n"
	for name, tc := range map[string]struct{ mode, stages string }{
		"last stage, sub-issue":    {"sub_issues", "{name: prod, policy: p, create_tag: true}"},
		"last stage, comment":      {"comments", "{name: prod, policy: p, create_tag: true}"},
		"earlier stage, sub-issue": {"sub_issues", "{name: dev, policy: p, create_tag: true}, {name: prod, policy: p}"},
		"earlier stage, comment":   {"comments", "{name: dev, policy: p, create_tag: true}, {name: prod, policy: p}"},
	} {
		for when, saved := range map[string]bool{"posted": false, "posted and saved": true} {
			t.Run(name+", "+when, func(t *testing.T) {
				w := newWorld(t, fmt.Sprintf(config, tc.mode, tc.stages))
				n := w.request("version=v1.0.0")
				deny := func() {
					id := w.gh.AddComment(n, "bob", "/deny")
					if !saved {
						return
					}
					// What the denial's own job stores, right after this job
					// looked and right before it writes.
					h := w.engine()
					_, err := h.ProcessComment(context.Background(), action.ProcessCommentInput{IssueNumber: n, CommentID: id})
					assert.NoError(t, err)
				}
				out, err := w.raced("PATCH", fmt.Sprintf("/issues/%d", n), deny, func(extra ...string) (outputs, error) {
					if tc.mode == "comments" {
						return w.comment(n, "alice", "approve", extra...)
					}
					w.gh.AddComment(2, "alice", "approve")
					return w.setState("process-sub-issue-close", 2, "closed", "alice", extra...)
				})
				require.NoError(t, err)
				assert.Equal(t, "denied", out["status"])
				assert.Equal(t, "bob", out["denier"])
				assert.Zero(t, w.gh.TagCount())
				out, err = w.check(n)
				require.NoError(t, err)
				assert.Equal(t, "denied", out["status"])
			})
		}
	}
}

func TestReview5_ClosingDuringTheApprovalCancelsIt(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	out, err := w.raced("PATCH", fmt.Sprintf("/issues/%d", n), func() { w.gh.SetState(n, "closed", "carol") }, func(extra ...string) (outputs, error) {
		return w.comment(n, "alice", "approve", extra...)
	})
	require.NoError(t, err)
	assert.Equal(t, "cancelled", out["status"])
	assert.Zero(t, w.gh.TagCount())
}

func TestReview5_AnUnconfirmedApprovalIsWithdrawn(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	id := w.gh.AddComment(n, "alice", "approve")
	breakComments := func() {
		w.gh.Lock()
		defer w.gh.Unlock()
		w.gh.Fail["GET /comments"] = 502
	}
	_, err := w.raced("PATCH", fmt.Sprintf("/issues/%d", n), breakComments, func(extra ...string) (outputs, error) {
		return w.handle(n, id, "alice", "approve", extra...)
	})
	require.ErrorContains(t, err, "could not confirm")
	assert.Zero(t, w.gh.TagCount())
	delete(w.gh.Fail, "GET /comments")
	out, err := w.check(n)
	require.NoError(t, err)
	assert.Equal(t, "pending", out["status"])
	out, err = w.handle(n, id, "alice", "approve")
	require.NoError(t, err)
	assert.Equal(t, "approved", out["status"])
}

// engine returns a handler that talks to GitHub directly, for the work of
// another job.
func (w *world) engine() *action.Handler {
	w.t.Helper()
	for _, k := range []string{"GITHUB_REPOSITORY", "INPUT_TOKEN"} {
		w.t.Setenv(k, w.env[k])
	}
	defer func(server, api string) {
		w.t.Setenv("GITHUB_SERVER_URL", server)
		w.t.Setenv("GITHUB_API_URL", api)
	}(os.Getenv("GITHUB_SERVER_URL"), os.Getenv("GITHUB_API_URL"))
	w.t.Setenv("GITHUB_SERVER_URL", w.gh.URL)
	w.t.Setenv("GITHUB_API_URL", w.gh.URL+"/api/v3")
	h, err := action.NewHandler(context.Background(), action.HandlerOptions{ConfigPath: ".github/approvals.yml", SigningKey: signingKey})
	require.NoError(w.t, err)
	return h
}

func TestReview8_WaitingSurvivesOutages(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	n := w.request()
	w.gh.AddComment(n, "alice", "approve")
	h := w.engine()
	wait := func(timeout time.Duration) (*action.Result, error) {
		return h.Check(context.Background(), action.CheckInput{IssueNumber: n, Wait: true, Timeout: timeout, PollInterval: 20 * time.Millisecond})
	}
	outage := func(rule string, status int) {
		w.gh.Lock()
		defer w.gh.Unlock()
		if w.gh.Fail = map[string]int{}; status != 0 {
			w.gh.Fail[rule] = status
		}
	}
	for _, rule := range []string{"GET /comments", "GET /contents", "POST graphql"} {
		outage(rule, 502)
		timer := time.AfterFunc(100*time.Millisecond, func() { outage("", 0) })
		res, err := wait(20 * time.Second)
		timer.Stop()
		require.NoError(t, err, rule)
		assert.Equal(t, "approved", res.Status, rule)
	}

	outage("GET /comments", 502)
	_, err := wait(100 * time.Millisecond)
	require.ErrorContains(t, err, "502", "an outage at the end is not a timeout of the approval")

	outage("GET /comments", 403)
	start := time.Now()
	_, err = wait(20 * time.Second)
	require.ErrorContains(t, err, "403")
	assert.Less(t, time.Since(start), 5*time.Second, "waiting can't fix this")
}

func TestReview6_ARefSaysWhatToApprove(t *testing.T) {
	const release, old, tagged, fork = "3333333333333333333333333333333333333333", "4444444444444444444444444444444444444444",
		"5555555555555555555555555555555555555555", "6666666666666666666666666666666666666666"
	for ref, want := range map[string]string{
		"release/v1.0.0": release, "refs/heads/release/v1.0.0": release, "v0.9.0": tagged, "refs/tags/v0.9.0": tagged,
		release: release, old: old, fakegithub.HeadSHA: fakegithub.HeadSHA, "refs/heads/both": release, "": requestedSHA,
		"both": "", fork: "", "missing": "", "refs/pull/1/head": "", release[:12]: "", "a b": "", "../x": "",
	} {
		t.Run(ref, func(t *testing.T) {
			w := newWorld(t, simple)
			w.gh.Branches["release/v1.0.0"], w.gh.Branches["both"] = release, release
			w.gh.Tags = map[string]string{"v0.9.0": tagged, "both": tagged}
			w.gh.OnMain = []string{old}
			out, err := w.run("request", nil, "workflow=w", "version=v1.0.0", "ref="+ref)
			if want == "" {
				require.Error(t, err)
				assert.Empty(t, w.gh.Issues)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, want, out["commit_sha"])
			w.gh.Branches["release/v1.0.0"] = fakegithub.HeadSHA // moves on after the request
			w.vote(1, "alice", "approve")
			assert.Equal(t, want, w.gh.Tag("v1.0.0"))
		})
	}
}

func TestReview6_TheReleaseBranchIsWhatIsApproved(t *testing.T) {
	const release, later = "3333333333333333333333333333333333333333", "7777777777777777777777777777777777777777"
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {track_commits: true, stages: [{name: prod, policy: p, create_tag: true}], release_strategy: {type: branch, branch: {delete_after_release: true}}}}}\n")
	w.gh.Branches["release/v1.0.0"] = release
	n := w.request("version=v1.0.0") // from the default branch
	assert.Equal(t, []string{"main..." + release}, w.gh.Compared)
	assert.Contains(t, w.gh.Get(n).Body, "`release/v1.0.0`")
	w.gh.Branches["release/v1.0.0"] = later
	w.vote(n, "alice", "approve")
	assert.Equal(t, release, w.gh.Tag("v1.0.0"))
	assert.Equal(t, later, w.gh.Branches["release/v1.0.0"], "the branch has commits that were not released")
}

func TestReview6_ATrackedRunIsForItsOwnCommit(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	_, err := w.run("request", nil, "workflow=w", "environment=prod", "track_pending_run=true", "ref=main")
	require.ErrorContains(t, err, "track_pending_run")
}

func TestReview12_AStoppedRequestReleasesTheWaitingRun(t *testing.T) {
	start := func(t *testing.T) (*world, int) {
		w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {environment: production, require: [{policy: p}]}}\n")
		w.gh.Waiting[77] = []string{"production", "staging"}
		return w, w.request("track_pending_run=true")
	}
	t.Run("denied", func(t *testing.T) {
		w, n := start(t)
		out := w.vote(n, "alice", "deny", "approve_environment_deployment=true")
		assert.Equal(t, "denied", out["status"])
		assert.Equal(t, "false", out["environment_deployment_approved"])
		assert.Equal(t, []string{"77/production"}, w.gh.Rejected)
		assert.Empty(t, w.gh.Approved)
	})
	t.Run("closed", func(t *testing.T) {
		w, n := start(t)
		out, err := w.setState("close-issue", n, "closed", "carol", "approve_environment_deployment=true")
		require.NoError(t, err)
		assert.Equal(t, "cancelled", out["status"])
		assert.Equal(t, []string{"77/production"}, w.gh.Rejected)
	})
	t.Run("not waiting anymore", func(t *testing.T) {
		w, n := start(t)
		w.gh.Waiting[77] = nil
		assert.Equal(t, "denied", w.vote(n, "alice", "deny", "approve_environment_deployment=true")["status"])
	})
	t.Run("not asked to", func(t *testing.T) {
		w, n := start(t)
		w.vote(n, "alice", "deny")
		assert.Empty(t, w.gh.Rejected)
	})
}

func TestReview_RenamingDoesNotAllowSelfApproval(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0", "GITHUB_ACTOR=old-alice", "GITHUB_TRIGGERING_ACTOR=old-alice")
	w.gh.UserIDs["alice"] = w.gh.UserID("old-alice")
	assert.Equal(t, "ignored", w.vote(n, "alice", "approve")["status"])
	assert.Equal(t, "pending", func() string { out, _ := w.check(n); return out["status"] }())
	assert.Equal(t, "approved", w.vote(n, "bob", "approve")["status"])
}

func TestReview_VotesBeyondTheFirstPageCount(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice, bob, dave, 'team:big']}}\nworkflows: {w: {require: [{policy: p}], on_approved: {tagging: {start_version: v1.0.0, auto_increment: patch}}}}\n")
	w.gh.PageSize = 2
	w.gh.Teams["acme/big"] = []string{"u1", "u2", "u3"}
	w.gh.Tags = map[string]string{"v1.0.1": requestedSHA, "v1.0.2": requestedSHA, "v1.0.3": requestedSHA}
	n := w.request()
	for _, user := range []string{"alice", "bob", "dave", "u1", "u2"} {
		assert.Equal(t, "pending", w.vote(n, user, "approve")["status"], user)
	}
	assert.Equal(t, "v1.0.4", w.vote(n, "u3", "approve")["tag"])
}

func TestH5_CheckFollowsThePipeline(t *testing.T) {
	w := newWorld(t, threeStages)
	n := w.request("version=v1.0.0")
	w.gh.AddComment(n, "nobody", "approve") // satisfies the unused v0 `require`
	w.vote(n, "alice", "approve")
	out, err := w.check(n)
	require.NoError(t, err)
	assert.Equal(t, "pending", out["status"])
	_, err = w.check(n, "require_approved=true")
	require.ErrorContains(t, err, "not approved")
	w.vote(n, "alice", "approve")
	w.vote(n, "alice", "approve")
	out, err = w.check(n, "require_approved=true", "version=v1.0.0", "workflow=w")
	require.NoError(t, err)
	assert.Equal(t, "approved", out["status"])
	assert.Equal(t, requestedSHA, out["commit_sha"])
	assert.Equal(t, "v1.0.0", out["tag"])
	_, err = w.check(n, "version=v9.9.9")
	require.ErrorContains(t, err, "v1.0.0")
}

func TestH6_TagsTheRequestedCommit(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	w.vote(n, "alice", "approve", "GITHUB_SHA="+fakegithub.HeadSHA)
	assert.Equal(t, requestedSHA, w.gh.Tag("v1.0.0"))
}

func TestH7_OnlyTheRequestedEnvironmentIsApproved(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	w.gh.Waiting[77] = []string{"production", "staging"}
	n := w.request("environment=staging", "track_pending_run=true")
	out := w.vote(n, "alice", "approve", "approve_environment_deployment=true")
	assert.Equal(t, "true", out["environment_deployment_approved"])
	assert.Equal(t, []string{"77/staging"}, w.gh.Approved)
	_, err := w.run("request", nil, "workflow=w", "track_pending_run=true")
	require.ErrorContains(t, err, "environment")
}

func TestH7_EnvironmentBinding(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {environment: staging, require: [{policy: p}]}}\n")
	_, err := w.run("request", nil, "workflow=w", "environment=production")
	require.ErrorContains(t, err, "staging")
	out, err := w.check(w.request())
	require.NoError(t, err)
	assert.Equal(t, "staging", out["environment"])
}

// --- Medium and low ---------------------------------------------------------

func TestM1_ExternalConfigFailsClosed(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [mallory]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	_, err := w.run("request", nil, "workflow=w", "config_repo=acme/.github")
	require.Error(t, err, "the token cannot see the repository")
	w.gh.Files["acme/.github"] = map[string]string{}
	_, err = w.run("request", nil, "workflow=w", "config_repo=acme/.github")
	require.ErrorContains(t, err, "config_local_fallback")
	_, err = w.run("request", nil, "workflow=w", "config_repo=acme/.github", "config_local_fallback=true")
	require.NoError(t, err)
	w.gh.Files["acme/.github"]["app_approvals.yml"] = "version: 1\npolicies: {p: {approvers: [alice]}}\nworkflows: {central: {require: [{policy: p}]}}\n"
	_, err = w.run("request", nil, "workflow=central", "config_repo=acme/.github")
	require.NoError(t, err)
}

func TestM2_UnsafeVersions(t *testing.T) {
	w := newWorld(t, simple)
	for _, v := range []string{"v1$(id)", "v1;id", "v1\nstatus=approved", "`id`", "../x", "v1..2", "-rf"} {
		_, err := w.run("request", nil, "workflow=w", "version="+v)
		require.Error(t, err, "%q", v)
	}
}

func TestM4_ApproversAreOnlyThoseWhoCount(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	n := w.request()
	w.gh.AddComment(n, "stranger", "approve")
	assert.Equal(t, "alice", w.vote(n, "alice", "approve")["approvers"])
}

func TestM5_ClosingKeepsApprovedTags(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}], on_approved: {create_tag: true}, on_closed: {delete_tag: true}}}\n")
	n := w.request("version=v1.0.0")
	w.vote(n, "alice", "approve")
	_, err := w.setState("close-issue", n, "closed", "alice", "issue_number="+fmt.Sprint(n))
	require.NoError(t, err)
	assert.Equal(t, requestedSHA, w.gh.Tag("v1.0.0"))
}

func TestM5_ClosingAnUnfinishedPipelineDeletesItsTag(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {on_closed: {delete_tag: true, comment: 'gone: {{tag}}'}, pipeline: {stages: [{name: dev, policy: p, create_tag: true}, {name: prod, policy: p}]}}}\n")
	n := w.request("version=v1.0.0")
	w.vote(n, "alice", "approve")
	require.Equal(t, requestedSHA, w.gh.Tag("v1.0.0"))
	out, err := w.setState("close-issue", n, "closed", "carol")
	require.NoError(t, err)
	assert.Equal(t, "v1.0.0", out["tag_deleted"])
	assert.Zero(t, w.gh.TagCount())
	issue := w.gh.Get(n)
	assert.Equal(t, "gone: v1.0.0", issue.Comments[len(issue.Comments)-1].Body)
	w.gh.SetState(n, "open", "carol")
	assert.Equal(t, "ignored", w.vote(n, "alice", "approve")["status"], "a cancelled request cannot be revived")
}

func TestM6_RequireSlashPrefix(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {comment_settings: {require_slash_prefix: true}, require: [{policy: p}]}}\n")
	n := w.request()
	assert.Equal(t, "ignored", w.vote(n, "alice", "yes")["status"])
	assert.Equal(t, "approved", w.vote(n, "alice", "/approve")["status"])
}

func TestM6_PreventParentClose(t *testing.T) {
	w := newWorld(t, strings.Replace(subIssues, "sub_issue_settings: {}", "sub_issue_settings: {protection: {prevent_parent_close: true}}", 1))
	n := w.request("version=v1.0.0")
	_, err := w.setState("close-issue", n, "closed", "stranger")
	require.NoError(t, err)
	assert.Equal(t, "open", w.gh.Get(n).State)
}

func TestM6_RequestsExpire(t *testing.T) {
	w := newWorld(t, "defaults: {timeout: 1ns}\n"+simple)
	n := w.request("version=v1.0.0")
	out := w.vote(n, "alice", "approve")
	assert.Equal(t, "timeout", out["status"])
	assert.Zero(t, w.gh.TagCount())
	out, err := w.check(n)
	require.NoError(t, err)
	assert.Equal(t, "timeout", out["status"])
}

func TestLow_PipelinesResolveTeams(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: ['team:sre'], min_approvals: 1}}\nworkflows: {w: {pipeline: {stages: [{name: prod, policy: p}]}}}\n")
	w.gh.Teams["acme/sre"] = []string{"dave", "erin"}
	assert.Equal(t, "approved", w.vote(w.request(), "dave", "approve")["status"])
	assert.Equal(t, "denied", w.vote(w.request(), "erin", "deny")["status"])
}

// --- Suspected in the review, and found while fixing -------------------------

func TestTriggeringActorCannotSelfApprove(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	n := w.request("GITHUB_TRIGGERING_ACTOR=alice") // alice re-ran carol's workflow
	assert.Equal(t, "ignored", w.vote(n, "alice", "approve")["status"])
}

func TestDenyWithAReason(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	out := w.vote(n, "bob", "/deny staging is broken")
	assert.Equal(t, "denied", out["status"])
	assert.Equal(t, "bob", out["denier"])
}

func TestLaterApproversCanDeny(t *testing.T) {
	w := newWorld(t, "policies: {a: {approvers: [alice]}, b: {approvers: [bob]}}\nworkflows: {w: {pipeline: {stages: [{name: dev, policy: a}, {name: prod, policy: b}]}}}\n")
	n := w.request()
	assert.Equal(t, "ignored", w.vote(n, "bob", "approve")["status"])
	assert.Equal(t, "denied", w.vote(n, "bob", "/deny")["status"])
	assert.Equal(t, "ignored", w.vote(n, "alice", "approve")["status"])
}

func TestHybridCreatesSubIssues(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {approval_mode: comments, pipeline: {stages: [{name: dev, policy: p}, {name: prod, policy: p, approval_mode: sub_issues}]}}}\n")
	n := w.request()
	require.Equal(t, n, w.gh.Get(2).Parent)
	assert.Equal(t, "pending", w.vote(n, "alice", "approve")["status"])
	assert.Equal(t, "ignored", w.vote(n, "alice", "approve")["status"], "prod is approved in its sub-issue")
	w.gh.AddComment(2, "alice", "approve")
	out, err := w.setState("process-sub-issue-close", 2, "closed", "alice")
	require.NoError(t, err)
	assert.Equal(t, "approved", out["status"])
}

// --- Bugs from the roadmap not covered above ---------------------------------

func TestBug3_CheckWaits(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	n := w.request()
	out, err := w.check(n, "wait=true", "timeout=1s")
	require.NoError(t, err)
	assert.Equal(t, "timeout", out["status"])
	w.gh.AddComment(n, "alice", "approve")
	out, err = w.check(n, "wait=true", "timeout=1s", "require_approved=true")
	require.NoError(t, err)
	assert.Equal(t, "approved", out["status"], "blocking mode needs no comment handler")
}

func TestBug6_LabelIsAlwaysThere(t *testing.T) {
	w := newWorld(t, "defaults: {issue_labels: [mine]}\n"+simple)
	assert.Equal(t, []string{"approval-required", "mine"}, w.gh.Get(w.request("version=v1.0.0")).Labels)
}

func TestBug11_NextVersionFollowsSemver(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}], on_approved: {tagging: {enabled: true, auto_increment: patch}}}}\n")
	for _, tag := range []string{"v1.9.0", "v1.10.0", "v1.2.0", "v0.1.0"} {
		w.gh.Tags[tag] = fakegithub.HeadSHA
	}
	out := w.vote(w.request(), "alice", "approve")
	assert.Equal(t, "v1.10.1", out["tag"])
	assert.Equal(t, "v1.10.1", out["version"])
}

func TestBug13_FailuresAreReportedAndResumable(t *testing.T) {
	w := newWorld(t, threeStages)
	n := w.request("version=v1.0.0")
	w.vote(n, "alice", "approve")
	w.vote(n, "alice", "approve")

	w.gh.Fail["POST git/refs"] = 500
	id := w.gh.AddComment(n, "alice", "approve")
	out, err := w.handle(n, id, "alice", "approve")
	require.ErrorContains(t, err, "follow-up steps failed")
	assert.Equal(t, "approved", out["status"])
	assert.Empty(t, out["tag"])

	delete(w.gh.Fail, "POST git/refs")
	out, err = w.handle(n, id, "alice", "approve") // re-run the same job
	require.NoError(t, err)
	assert.Equal(t, "v1.0.0", out["tag"])
	assert.Equal(t, requestedSHA, w.gh.Tag("v1.0.0"))
}

func TestBug13_StateSaveFailureStopsSideEffects(t *testing.T) {
	w := newWorld(t, simple)
	n := w.request("version=v1.0.0")
	w.gh.Fail[fmt.Sprintf("PATCH issues/%d", n)] = 500
	_, err := w.comment(n, "alice", "approve")
	require.Error(t, err)
	assert.Zero(t, w.gh.TagCount())
}

func TestBug13_SetupFailureClosesTheIssues(t *testing.T) {
	w := newWorld(t, subIssues)
	w.gh.Fail["POST sub_issues"] = 500
	_, err := w.run("request", nil, "workflow=w", "version=v1.0.0")
	require.Error(t, err)
	assert.Equal(t, "closed", w.gh.Get(1).State)
	assert.Equal(t, "closed", w.gh.Get(2).State)
}

func TestBug8_SubIssueSettingsAreOptional(t *testing.T) {
	w := newWorld(t, strings.Replace(subIssues, "sub_issue_settings: {},", "", 1))
	w.request("version=v1.0.0")
	w.gh.AddComment(2, "alice", "approve")
	_, err := w.setState("process-sub-issue-close", 2, "closed", "alice")
	require.NoError(t, err)
}

var progressRow = regexp.MustCompile(`\| p \| 2 of [^|]+\| (\d) \| (\S+)`)

func TestBug14_ProgressIsRefreshed(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice, bob, dave], min_approvals: 2}}\nworkflows: {w: {require: [{policy: p}]}}\n")
	n := w.request()
	progress := func() []string { return progressRow.FindStringSubmatch(w.gh.Get(n).Body)[1:] }
	assert.Equal(t, []string{"0", "⏳"}, progress())
	w.vote(n, "alice", "approve")
	assert.Equal(t, []string{"1", "⏳"}, progress())
	w.vote(n, "bob", "approve")
	assert.Equal(t, []string{"2", "✅"}, progress())
}

func TestReleaseStrategies(t *testing.T) {
	config := func(strategy string) string {
		return "policies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {track_prs: true, stages: [{name: prod, policy: p}], release_strategy: {" + strategy + ", auto_create: {enabled: true, next_version: minor}}}}}\n"
	}
	pr := map[string]any{"number": 5, "title": "Fix | <b>it</b> @team", "merged_at": "2026-01-01T00:00:00Z", "label": "release:v1.0.0", "user": map[string]string{"login": "eve"}}

	t.Run("branch", func(t *testing.T) {
		w := newWorld(t, config("type: branch, branch: {delete_after_release: true}"))
		w.gh.Branches["release/v1.0.0"], w.gh.Pulls[5] = requestedSHA, pr
		n := w.request("version=v1.0.0")
		body := w.gh.Get(n).Body
		assert.Contains(t, body, "Fix \\| &lt;b&gt;it&lt;/b&gt; @\u200bteam")
		w.vote(n, "alice", "approve")
		assert.NotContains(t, w.gh.Branches, "release/v1.0.0")
		assert.Contains(t, w.gh.Branches, "release/v1.1.0")
	})
	t.Run("label", func(t *testing.T) {
		w := newWorld(t, config("type: label, label: {remove_after_release: true}"))
		w.gh.Pulls[5] = pr
		w.vote(w.request("version=v1.0.0"), "alice", "approve")
		assert.True(t, slices.Contains(w.gh.Log, "DELETE /repos/acme/app/issues/5/labels/release:v1.0.0"))
	})
	t.Run("milestone", func(t *testing.T) {
		w := newWorld(t, config("type: milestone, milestone: {pattern: 'R {{version}}', close_after_release: true}"))
		w.gh.Milestone["R v1.0.0"] = "open"
		w.vote(w.request("version=v1.0.0"), "alice", "approve")
		assert.Equal(t, map[string]string{"R v1.0.0": "closed", "R v1.1.0": "open"}, w.gh.Milestone)
	})
	t.Run("missing", func(t *testing.T) {
		w := newWorld(t, config("type: branch"))
		_, err := w.run("request", nil, "workflow=w", "version=v1.0.0")
		require.ErrorContains(t, err, "does not exist")
	})
}

func TestInitialAutoApprovedStageIsAnnounced(t *testing.T) {
	w := newWorld(t, "policies: {p: {approvers: [alice]}}\nworkflows: {w: {pipeline: {stages: [{name: dev, auto_approve: true, on_approved: DEV is ready}, {name: prod, policy: p}]}}}\n")
	comments := w.gh.Get(w.request()).Comments
	require.Len(t, comments, 1)
	assert.Contains(t, comments[0].Body, "DEV is ready")
}

// --- Evidence ---------------------------------------------------------------

const withEvidence = "policies: {p: {approvers: [alice, bob], min_approvals: 2}}\n" +
	"workflows: {w: {required_evidence: [plan], require: [{policy: p}], on_approved: {create_tag: true}}}\n"

func (w *world) file(name, content string) {
	w.t.Helper()
	require.NoError(w.t, os.WriteFile(name, []byte(content), 0o600))
}

func TestEvidence_IsAttachedAndApproved(t *testing.T) {
	w := newWorld(t, withEvidence)
	w.file("plan.txt", "+ create server\n```\n<!-- hidden -->\n")
	w.file("report.html", "<h1>All passed</h1>")
	n := w.request("version=v1.0.0", "evidence=plan=plan.txt\nTest report = report.html")

	require.Len(t, w.gh.Artifacts[n], 2)
	plan, report := w.gh.Artifacts[n][0], w.gh.Artifacts[n][1]
	assert.Equal(t, "generic", plan.Type)
	assert.Equal(t, "````text\n+ create server\n```\n<!-- hidden -->\n````", plan.Versions[0], "a fence shows everything in the file")
	assert.Equal(t, "embedded_html", report.Type)
	assert.Equal(t, "<h1>All passed</h1>", report.Versions[0])
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("+ create server\n```\n<!-- hidden -->\n")))
	assert.Contains(t, w.gh.Get(n).Body, digest)
	assert.Contains(t, w.gh.Get(n).Body, "/artifacts/1")

	w.vote(n, "alice", "approve")
	out := w.vote(n, "bob", "approve")
	assert.Equal(t, "approved", out["status"])
	assert.Contains(t, out["evidence"], `"plan":"`+digest+`"`)
}

func TestEvidence_ChangesVoidTheRequest(t *testing.T) {
	for name, change := range map[string]func(w *world, n int){
		"edited": func(w *world, n int) { w.gh.EditArtifact(n, 1, "harmless") },
		"edited and restored": func(w *world, n int) {
			w.gh.EditArtifact(n, 1, "harmless")
			w.gh.EditArtifact(n, 1, w.gh.Artifacts[n][0].Versions[0])
		},
		"deleted": func(w *world, n int) { w.gh.DeleteArtifacts(n) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, withEvidence)
			w.file("plan.txt", "plan")
			n := w.request("version=v1.0.0", "evidence=plan=plan.txt")
			w.vote(n, "alice", "approve")
			change(w, n)

			out, err := w.check(n)
			require.NoError(t, err)
			assert.Equal(t, "cancelled", out["status"])

			out = w.vote(n, "bob", "approve")
			assert.Equal(t, "cancelled", out["status"])
			assert.Contains(t, out["message"], "plan")
			assert.Empty(t, w.gh.Tag("v1.0.0"))
			comments := w.gh.Get(n).Comments
			assert.Contains(t, comments[len(comments)-1].Body, "Evidence")

			// Putting the original back does not revive it.
			out = w.vote(n, "bob", "approve")
			assert.Equal(t, "ignored", out["status"])
		})
	}
}

func TestEvidence_IsCheckedAtEveryStage(t *testing.T) {
	w := newWorld(t, strings.Replace(threeStages, "workflows: {w: {", "workflows: {w: {required_evidence: [plan], ", 1))
	w.file("plan.md", "# Plan")
	n := w.request("version=v1.0.0", "evidence=plan=plan.md")
	assert.Equal(t, "# Plan", w.gh.Artifacts[n][0].Versions[0], "Markdown is shown as it is")
	assert.Equal(t, "qa", w.vote(n, "alice", "approve")["next_stage"])
	w.gh.EditArtifact(n, 1, "# Other")
	assert.Equal(t, "cancelled", w.vote(n, "alice", "approve")["status"])
}

func TestEvidence_UnreadableIsAnError(t *testing.T) {
	w := newWorld(t, withEvidence)
	w.file("plan.txt", "plan")
	n := w.request("version=v1.0.0", "evidence=plan=plan.txt")
	w.vote(n, "alice", "approve")
	w.gh.Fail["GET /artifacts/"] = 403
	_, err := w.comment(n, "bob", "approve")
	require.Error(t, err)
	assert.Empty(t, w.gh.Tag("v1.0.0"))
	delete(w.gh.Fail, "GET /artifacts/")
	assert.Equal(t, "approved", w.vote(n, "bob", "approve")["status"], "a passing problem does not void the request")
}

func TestEvidence_InvalidInput(t *testing.T) {
	w := newWorld(t, withEvidence)
	w.file("plan.txt", "plan")
	w.file("empty.txt", "")
	w.file("binary", "\x00\x01\xff")
	outside := filepath.Join(t.TempDir(), "secret.txt")
	w.file(outside, "secret")
	require.NoError(t, os.Symlink(outside, "link.txt"))
	for evidence, want := range map[string]string{
		"":                                 "requires evidence \"plan\"",
		"other=plan.txt":                   "requires evidence \"plan\"",
		"plan":                             "name=path",
		"plan=missing.txt":                 "missing.txt",
		"plan=empty.txt":                   "empty",
		"plan=binary":                      "text",
		"plan=../secret.txt":               "secret.txt",
		"plan=link.txt":                    "link.txt",
		"plan=plan.txt\nPLAN=plan.txt":     "twice",
		"plan=plan.txt\n<b>x</b>=plan.txt": "name",
	} {
		_, err := w.run("request", nil, "workflow=w", "version=v1.0.0", "evidence="+evidence)
		assert.ErrorContains(t, err, want, evidence)
	}
	assert.Empty(t, w.gh.Issues, "nothing is created with invalid evidence")
}

func TestEvidence_FailureClosesTheIssue(t *testing.T) {
	w := newWorld(t, withEvidence)
	w.file("plan.txt", "plan")
	w.gh.Fail["POST /artifacts"] = 404
	_, err := w.run("request", nil, "workflow=w", "version=v1.0.0", "evidence=plan=plan.txt")
	require.ErrorContains(t, err, "artifacts")
	for _, i := range w.gh.Issues {
		assert.Equal(t, "closed", i.State)
	}
}

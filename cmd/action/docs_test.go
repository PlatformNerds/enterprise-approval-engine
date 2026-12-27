package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/action"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/approval"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
)

// These tests load every example and documented snippet, so that the
// documentation cannot drift from the code.

const root = "../.."

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, path)) // #nosec G304 -- test file
	require.NoError(t, err)
	return string(data)
}

func glob(t *testing.T, patterns ...string) []string {
	t.Helper()
	var files []string
	for _, p := range patterns {
		found, err := filepath.Glob(filepath.Join(root, p))
		require.NoError(t, err)
		require.NotEmpty(t, found, p)
		for _, f := range found {
			rel, err := filepath.Rel(root, f)
			require.NoError(t, err)
			files = append(files, rel)
		}
	}
	return files
}

type metadata struct {
	Inputs  map[string]any `yaml:"inputs"`
	Outputs map[string]any `yaml:"outputs"`
	Runs    struct {
		Image string `yaml:"image"`
	} `yaml:"runs"`
}

func actionMetadata(t *testing.T) metadata {
	t.Helper()
	var m metadata
	require.NoError(t, yaml.Unmarshal([]byte(read(t, "action.yml")), &m))
	return m
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestActionMetadataMatchesCode(t *testing.T) {
	m := actionMetadata(t)

	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`GetInput\w*\("(\w+)"\)`).FindAllStringSubmatch(read(t, "cmd/action/main.go"), -1) {
		used[m[1]] = true
	}
	for _, f := range glob(t, "internal/action/*.go") {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		for _, m := range regexp.MustCompile(`GetInput\w*\("(\w+)"\)`).FindAllStringSubmatch(read(t, f), -1) {
			used[m[1]] = true
		}
	}
	used["token"] = true // read by the GitHub client
	assert.ElementsMatch(t, keys(used), keys(m.Inputs), "inputs")
	assert.ElementsMatch(t, keys((&action.Result{}).Outputs()), keys(m.Outputs), "outputs")
	assert.Regexp(t, `^docker://ghcr\.io/platformnerds/enterprise-approval-engine:v\d+\.\d+\.\d+$`, m.Runs.Image)
}

func TestExampleConfigsLoad(t *testing.T) {
	for _, f := range append(glob(t, "examples/*.yml"), ".github/approvals.yml") {
		t.Run(f, func(t *testing.T) {
			cfg, err := config.Parse([]byte(read(t, f)))
			require.NoError(t, err)
			for name, w := range cfg.Workflows {
				if w.Issue.BodyFile != "" {
					assert.FileExists(t, filepath.Join(root, "examples", w.Issue.BodyFile), name)
				}
			}
		})
	}
}

// A yaml block in the documentation is part of a workflow if it has `uses:`.
// The others are configs, or fragments that are completed below.
func TestDocumentedConfigsLoad(t *testing.T) {
	fence := regexp.MustCompile("(?ms)^```ya?ml\n(.*?)^```$")
	configs := 0
	for _, f := range append(glob(t, "docs/*.md"), "README.md", "ARCHITECTURE.md", "SECURITY.md", "CHANGELOG.md") {
		for i, m := range fence.FindAllStringSubmatch(read(t, f), -1) {
			block := m[1]
			if strings.Contains(block, "uses: ") || strings.HasPrefix(block, "jobs:") {
				checkWorkflowInputs(t, f, block)
				continue
			}
			var doc map[string]any
			if !assert.NoError(t, yaml.Unmarshal([]byte(block), &doc), "%s block %d:\n%s", f, i+1, block) {
				continue
			}
			configs++
			_, err := config.Parse([]byte(completeConfig(t, doc)))
			assert.NoError(t, err, "%s block %d:\n%s", f, i+1, block)
		}
	}
	assert.Greater(t, configs, 10, "the blocks were not found")
}

// completeConfig adds what a documented fragment leaves out: policies that it
// refers to and, if needed, a workflow.
func completeConfig(t *testing.T, doc map[string]any) string {
	t.Helper()
	doc["version"] = 1
	policies, _ := doc["policies"].(map[string]any)
	if policies == nil {
		policies = map[string]any{}
	}
	var collect func(any)
	collect = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if name, ok := v["policy"].(string); ok && policies[name] == nil {
				policies[name] = map[string]any{"approvers": []string{"team:any"}}
			}
			for _, child := range v {
				collect(child)
			}
		case []any:
			for _, child := range v {
				collect(child)
			}
		}
	}
	collect(doc["workflows"])
	if len(policies) == 0 {
		policies["any"] = map[string]any{"approvers": []string{"alice"}}
	}
	doc["policies"] = policies
	if doc["workflows"] == nil {
		doc["workflows"] = map[string]any{"any": map[string]any{"require": []any{map[string]any{"approvers": []string{"alice"}}}}}
	}
	data, err := yaml.Marshal(doc)
	require.NoError(t, err)
	return string(data)
}

func TestExampleWorkflows(t *testing.T) {
	files := glob(t, "examples/workflows/*.yml", ".github/workflows/*.yml")
	for _, f := range files {
		t.Run(f, func(t *testing.T) {
			text := read(t, f)
			checkWorkflowInputs(t, f, text)
			for _, line := range strings.Split(text, "\n") {
				if _, ref, ok := strings.Cut(line, "uses: "); ok && !strings.HasPrefix(ref, "./") && !strings.HasPrefix(ref, "PlatformNerds/enterprise-approval-engine@") {
					assert.Regexp(t, `^[\w./-]+@[0-9a-f]{40} # v\d+\.\d+\.\d+$`, ref, "actions must be pinned to a commit")
				}
			}
			var w struct {
				Permissions map[string]string `yaml:"permissions"`
				Jobs        map[string]struct {
					Steps []struct {
						Run string `yaml:"run"`
					} `yaml:"steps"`
				} `yaml:"jobs"`
			}
			require.NoError(t, yaml.Unmarshal([]byte(text), &w))
			assert.NotNil(t, w.Permissions, "top-level permissions must be set")
			for name, job := range w.Jobs {
				for _, step := range job.Steps {
					assert.NotContains(t, step.Run, "${{", "%s: pass values to scripts through env", name)
				}
			}
		})
	}
}

// checkWorkflowInputs checks the inputs and outputs that a workflow uses.
func checkWorkflowInputs(t *testing.T, name, text string) {
	t.Helper()
	m := actionMetadata(t)
	type step struct {
		ID   string         `yaml:"id"`
		Uses string         `yaml:"uses"`
		With map[string]any `yaml:"with"`
	}
	var steps []step
	var collect func(*yaml.Node)
	collect = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == "uses" {
					var s step
					require.NoError(t, n.Decode(&s))
					steps = append(steps, s)
				}
			}
		}
		for _, c := range n.Content {
			collect(c)
		}
	}
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(text), &doc))
	collect(&doc)
	for _, s := range steps {
		if s.Uses != "./" && !strings.HasPrefix(s.Uses, "PlatformNerds/enterprise-approval-engine@") {
			continue
		}
		for input := range s.With {
			assert.Contains(t, m.Inputs, input, "%s: input", name)
		}
		if op, ok := s.With["action"].(string); assert.True(t, ok, "%s: action input is required", name) && !strings.Contains(op, "${{") {
			assert.Contains(t, operations, op, name)
		}
		if s.ID == "" {
			continue
		}
		for _, ref := range regexp.MustCompile(`steps\.`+s.ID+`\.outputs\.(\w+)`).FindAllStringSubmatch(text, -1) {
			assert.Contains(t, m.Outputs, ref[1], "%s: output", name)
		}
	}
}

type workflowFile struct {
	On struct {
		IssueComment     any `yaml:"issue_comment"`
		WorkflowDispatch struct {
			Inputs map[string]struct {
				Options []string `yaml:"options"`
			} `yaml:"inputs"`
		} `yaml:"workflow_dispatch"`
	} `yaml:"on"`
	Jobs map[string]struct {
		If          string `yaml:"if"`
		Concurrency struct {
			Group string `yaml:"group"`
			Queue string `yaml:"queue"`
		} `yaml:"concurrency"`
		Environment any `yaml:"environment"`
		Steps       []struct {
			Uses string            `yaml:"uses"`
			With map[string]string `yaml:"with"`
			Run  string            `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func workflows(t *testing.T) map[string]workflowFile {
	t.Helper()
	out := map[string]workflowFile{}
	for _, f := range glob(t, "examples/workflows/*.yml", ".github/workflows/*.yml") {
		var w workflowFile
		require.NoError(t, yaml.Unmarshal([]byte(read(t, f)), &w), f)
		out[f] = w
	}
	return out
}

// The handlers skip comments that can't be votes, to save a job. They must not
// skip any that can.
func TestHandlersSeeEveryVote(t *testing.T) {
	word := regexp.MustCompile(`contains\(github\.event\.comment\.body, '([^']+)'\)`)
	handlers := 0
	for f, w := range workflows(t) {
		if w.On.IssueComment == nil {
			continue
		}
		handlers++
		job := w.Jobs["process"]
		assert.Equal(t, "approval-engine", job.Concurrency.Group, "%s: requests and sub-issues must take turns", f)
		assert.Equal(t, "max", job.Concurrency.Queue, f)
		var words []string
		for _, m := range word.FindAllStringSubmatch(job.If, -1) {
			words = append(words, m[1])
		}
		passes := func(body string) bool {
			return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(strings.ToLower(body), w) })
		}
		for _, vote := range []string{"/approve", "approve", "approved", "lgtm", "yes", "/deny", "deny", "denied", "reject", "rejected", "no", "/deny too risky"} {
			for _, body := range []string{vote, strings.ToUpper(vote), " \r\n" + vote + "\n", vote + "!", vote + "."} {
				require.True(t, approval.NewParser(false).Parse(body).IsVote(), "%q", body)
				assert.True(t, passes(body), "%s would skip %q", f, body)
			}
		}
		assert.False(t, passes("what is the ETA?"), f)
	}
	assert.Equal(t, 4, handlers)
}

// The words in the README, the parser and the handlers are the same.
func TestREADMEListsEveryVote(t *testing.T) {
	for _, line := range strings.Split(read(t, "README.md"), "\n") {
		for kind, prefix := range map[string]string{"approve": "| Approve | `", "deny": "| Deny | `"} {
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			for _, m := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(line, -1) {
				vote := approval.NewParser(false).Parse(m[1])
				assert.Equal(t, kind == "deny", vote.IsDenial, m[1])
				assert.Equal(t, kind == "approve", vote.IsApproval, m[1])
			}
		}
	}
}

// Every example workflow must find what it asks for in the example configs.
func TestExamplesFitTogether(t *testing.T) {
	load := func(f string) *config.Config {
		cfg, err := config.Parse([]byte(read(t, f)))
		require.NoError(t, err)
		return cfg
	}
	full := load("examples/approvals.yml")
	files := workflows(t)
	requests := 0
	for f, w := range files {
		if !strings.HasPrefix(f, "examples/") {
			continue
		}
		for _, job := range w.Jobs {
			for _, step := range job.Steps {
				for _, m := range regexp.MustCompile(`gh workflow run (\S+)`).FindAllStringSubmatch(step.Run, -1) {
					assert.Contains(t, files, "examples/workflows/"+m[1], f)
				}
				if step.With["action"] != "request" {
					continue
				}
				requests++
				environments := w.On.WorkflowDispatch.Inputs["environment"].Options
				if len(environments) == 0 {
					environments = []string{"production"}
				}
				for _, environment := range environments {
					name := strings.ReplaceAll(step.With["workflow"], "${{ inputs.environment }}", environment)
					wf, err := full.GetWorkflow(name)
					if !assert.NoError(t, err, f) {
						continue
					}
					assert.Equal(t, environment, wf.Environment, "%s: %s", f, name)
				}
			}
		}
	}
	assert.Equal(t, 4, requests)

	// The quick start works with each of the example configs.
	for _, f := range glob(t, "examples/*.yml") {
		wf, err := load(f).GetWorkflow("production-deploy")
		require.NoError(t, err, f)
		assert.Equal(t, "production", wf.Environment, f)
	}

	// Blocking mode has no handler to finish pipelines or tags, and its token
	// can't read teams.
	gate, err := full.GetWorkflow("change-gate")
	require.NoError(t, err)
	assert.False(t, gate.IsPipeline() || gate.CreatesTag())
	assert.Equal(t, gate.Environment, files["examples/workflows/blocking-approval.yml"].Jobs["deploy"].Environment)
	for _, r := range gate.Require {
		for _, who := range full.ApproversFor(r) {
			assert.False(t, config.IsTeam(who), who)
		}
	}
}

// Links between the documentation's files must point to something.
func TestLinksWork(t *testing.T) {
	anchor := regexp.MustCompile(`[^a-z0-9 _-]`)
	for _, f := range append(glob(t, "docs/*.md"), "README.md", "ARCHITECTURE.md", "SECURITY.md", "CHANGELOG.md") {
		for _, m := range regexp.MustCompile(`\]\(([^)#\s]*)(#[^)\s]+)?\)`).FindAllStringSubmatch(read(t, f), -1) {
			target, fragment := m[1], strings.TrimPrefix(m[2], "#")
			if strings.Contains(target, "://") {
				continue
			}
			path := f
			if target != "" {
				path = filepath.Join(filepath.Dir(f), target)
			}
			if !assert.FileExists(t, filepath.Join(root, path), "link in %s", f) || fragment == "" {
				continue
			}
			var anchors []string
			for _, h := range regexp.MustCompile(`(?m)^#+ (.+)$`).FindAllStringSubmatch(read(t, path), -1) {
				anchors = append(anchors, strings.ReplaceAll(anchor.ReplaceAllString(strings.ToLower(h[1]), ""), " ", "-"))
			}
			assert.Contains(t, anchors, fragment, "link in %s to %s", f, path)
		}
	}
}

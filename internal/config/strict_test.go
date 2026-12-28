package config

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const minimal = "version: 1\npolicies: {p: {approvers: [alice]}}\nworkflows: {w: {require: [{policy: p}]}}\n"

func TestParse_RejectsMistakes(t *testing.T) {
	const policies = "version: 1\npolicies: {p: {approvers: [alice, bob]}, adv: {from: [{user: alice}]}}\n"
	stages := func(s string) string { return policies + "workflows: {w: {pipeline: {stages: [" + s + "]}}}\n" }
	for name, tc := range map[string]struct{ yaml, want string }{
		"unknown top-level key":     {minimal + "polices: {}\n", "field polices not found"},
		"unknown workflow key":      {policies + "workflows: {w: {require: [{policy: p}], on_aproved: {close_issue: true}}}", "field on_aproved not found"},
		"removed key has a hint":    {policies + "workflows: {w: {require: [{policy: p}], trigger: {environment: x}}}", "removed in v1"},
		"undefined stage policy":    {stages("{name: prod, policy: prodd}"), `undefined policy "prodd"`},
		"stage without approvers":   {stages("{name: prod}"), "must specify policy or approvers"},
		"duplicate stage":           {stages("{name: prod, policy: p}, {name: PROD, policy: p}"), "duplicate stage name"},
		"unsafe stage name":         {stages(`{name: "prod\nstatus=approved", policy: p}`), "name must be"},
		"final in the middle":       {stages("{name: a, policy: p, is_final: true}, {name: b, policy: p}"), "is_final"},
		"auto stage with policy":    {stages("{name: a, policy: p, auto_approve: true}, {name: b, policy: p}"), "auto_approve ignores"},
		"nothing but auto stages":   {stages("{name: a, auto_approve: true}"), "nothing would be approved"},
		"tag before any approval":   {stages("{name: a, auto_approve: true, create_tag: true}, {name: b, policy: p}"), "before any stage"},
		"empty pipeline":            {policies + "workflows: {w: {pipeline: {stages: []}}}", "at least one stage"},
		"require with pipeline":     {policies + "workflows: {w: {require: [{policy: p}], pipeline: {stages: [{name: a, policy: p}]}}}", "both 'require' and 'pipeline'"},
		"sub-issues, no pipeline":   {policies + "workflows: {w: {require: [{policy: p}], approval_mode: sub_issues}}", "without a pipeline"},
		"bad approval mode":         {policies + "workflows: {w: {require: [{policy: p}], approval_mode: comment}}", "invalid approval_mode"},
		"bad auto_increment":        {policies + "workflows: {w: {require: [{policy: p}], on_approved: {tagging: {auto_increment: Patch}}}}", "auto_increment"},
		"override on from policy":   {policies + "workflows: {w: {require: [{policy: adv, min_approvals: 1}]}}", "uses 'from'"},
		"override too high":         {policies + "workflows: {w: {require: [{policy: p, min_approvals: 3}]}}", "exceeds approver count"},
		"inline threshold too high": {policies + "workflows: {w: {require: [{approvers: [a], min_approvals: 2}]}}", "exceeds approver count"},
		"bad inline logic":          {"version: 1\npolicies: {p: {from: [{user: a, logic: AND}, {user: b}]}}\nworkflows: {w: {require: [{policy: p}]}}", "invalid logic"},
		"threshold on from policy":  {"version: 1\npolicies: {p: {min_approvals: 2, from: [{user: a}]}}\nworkflows: {w: {require: [{policy: p}]}}", "on each 'from' source"},
		"negative timeout":          {minimal + "defaults: {timeout: -1h}\n", "cannot be negative"},
		"two documents":             {minimal + "---\nversion: 1\n", "single YAML document"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestPipelineNeedsNoRequire(t *testing.T) {
	_, err := Parse([]byte("version: 1\npolicies: {p: {approvers: [a]}}\nworkflows: {w: {pipeline: {stages: [{name: dev, policy: p}]}}}"))
	require.NoError(t, err)
}

func TestTimeoutFor(t *testing.T) {
	for name, tc := range map[string]struct {
		extra string
		want  time.Duration
	}{
		"unset uses the default": {"", 72 * time.Hour},
		"explicit":               {"defaults: {timeout: 24h}\n", 24 * time.Hour},
		"zero never expires":     {"defaults: {timeout: 0}\n", 0},
	} {
		cfg, err := Parse([]byte(minimal + tc.extra))
		require.NoError(t, err, name)
		w, err := cfg.GetWorkflow("w")
		require.NoError(t, err)
		assert.Equal(t, tc.want, cfg.TimeoutFor(w), name)
		w.Timeout = &Duration{time.Minute}
		assert.Equal(t, time.Minute, cfg.TimeoutFor(w), "workflow override")
	}
}

func TestUsesSubIssues_StageOverride(t *testing.T) {
	cfg, err := Parse([]byte("version: 1\npolicies: {p: {approvers: [a]}}\nworkflows: {w: {approval_mode: comments, pipeline: {stages: [{name: dev, policy: p}, {name: prod, policy: p, approval_mode: sub_issues}]}}}"))
	require.NoError(t, err)
	w, _ := cfg.GetWorkflow("w")
	assert.True(t, w.UsesSubIssues(), "a stage override must be enough to create sub-issues")
}

func TestLoad_External(t *testing.T) {
	notFound, forbidden := errors.New("404"), errors.New("403")
	const local = "org/r/.github/approvals.yml"

	for name, tc := range map[string]struct {
		files    map[string]string
		fetchErr error
		repoErr  error
		fallback bool
		source   string // expected on success
		wantErr  string
	}{
		"repo-specific file wins": {files: map[string]string{"r_approvals.yml": minimal, "approvals.yml": "bad"}, source: "org/.github/r_approvals.yml"},
		"shared file":             {files: map[string]string{"approvals.yml": minimal}, source: "org/.github/approvals.yml"},
		"broken file":             {files: map[string]string{"r_approvals.yml": "nope: ["}, fallback: true, wantErr: "failed to parse"},
		"403 never falls back":    {fetchErr: forbidden, fallback: true, wantErr: "403"},
		"404 without opt-in":      {fetchErr: notFound, wantErr: "config_local_fallback"},
		"404 with opt-in":         {fetchErr: notFound, fallback: true, source: local},
		"404 on unreadable repo":  {fetchErr: notFound, repoErr: errors.New("no access"), fallback: true, wantErr: "no access"},
	} {
		t.Run(name, func(t *testing.T) {
			_, source, err := Load(Source{
				Repo: "org/r", Path: ".github/approvals.yml", External: "org/.github", AllowLocalFallback: tc.fallback,
				Fetch: func(repo, path string) ([]byte, error) {
					if repo == "org/r" {
						assert.Equal(t, ".github/approvals.yml", path)
						return []byte(minimal), nil
					}
					if data, ok := tc.files[path]; ok {
						return []byte(data), nil
					}
					if tc.fetchErr != nil {
						return nil, tc.fetchErr
					}
					return nil, notFound
				},
				IsNotFound:   func(err error) bool { return errors.Is(err, notFound) },
				RepoReadable: func(string) error { return tc.repoErr },
			})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.source, source)
		})
	}
}

func TestTimeoutZeroMeansForever(t *testing.T) {
	cfg, err := Parse([]byte("version: 1\ndefaults: {timeout: 0}\npolicies: {p: {approvers: [a]}}\nworkflows: {w: {require: [{policy: p}]}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Workflows["w"]
	if got := cfg.TimeoutFor(&w); got != 0 {
		t.Errorf("timeout = %v, want 0", got)
	}
}

func TestStartVersionMustBeAVersion(t *testing.T) {
	for tagging, ok := range map[string]bool{
		"start_version: v1.0.0": true, "start_version: 1.0.0-rc.1": true, "start_version: release-1.0.0, prefix: release-": true,
		"start_version: release-1.0.0": false, "start_version: v1": false, "start_version: next": false,
	} {
		_, err := Parse([]byte("version: 1\npolicies: {p: {approvers: [a]}}\nworkflows: {w: {require: [{policy: p}], on_approved: {tagging: {" + tagging + "}}}}"))
		assert.Equal(t, ok, err == nil, "%s: %v", tagging, err)
	}
}

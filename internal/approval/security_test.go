package approval

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func evaluate(t *testing.T, policy string, teams map[string][]string, requestor string, comments ...Comment) *ApprovalResult {
	t.Helper()
	cfg := parseConfig(t, "version: 1\npolicies: {p: "+policy+"}\nworkflows: {w: {require: [{policy: p}]}}")
	w, _ := cfg.GetWorkflow("w")
	res, err := NewEngine(NewParser(false), false, &mockTeamResolver{teams: teams}).Evaluate(&Request{
		Config: cfg, Require: w.Require, Requestors: []Person{{Login: requestor, ID: 7}}, Comments: comments,
	})
	require.NoError(t, err)
	return res
}

func TestEmptyApproverSetsNeverApprove(t *testing.T) {
	vote := Comment{User: "stranger", Body: "approve"}
	aliceVote := Comment{User: "alice", Body: "approve"}
	for name, tc := range map[string]struct {
		policy   string
		comments []Comment
	}{
		"empty team":                       {"{approvers: [team:none]}", nil},
		"empty team, somebody votes":       {"{approvers: [team:none]}", []Comment{vote}},
		"only approver is the requestor":   {"{approvers: [req]}", []Comment{{User: "req", Body: "approve"}}},
		"empty team in a require_all list": {"{approvers: [team:none, alice], require_all: true}", []Comment{aliceVote}},
		"empty team source, require_all":   {"{from: [{team: none, require_all: true}]}", []Comment{vote}},
		"empty team source AND a user":     {"{from: [{team: none, require_all: true}, {user: alice}]}", []Comment{aliceVote}},
		"requestor as a single source":     {"{from: [{user: req}]}", []Comment{{User: "req", Body: "approve"}}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, StatusPending, evaluate(t, tc.policy, nil, "req", tc.comments...).Status)
		})
	}
}

func TestDenialCoversAdvancedPoliciesAndLaterStages(t *testing.T) {
	res := evaluate(t, "{from: [{user: alice}, {team: sec}]}", map[string][]string{"sec": {"dave"}}, "req", Comment{User: "dave", Body: "/deny not today"})
	assert.Equal(t, StatusDenied, res.Status)
	assert.Equal(t, "dave", res.Denier)
}

func TestDenialBeatsApprovalInAnyOrder(t *testing.T) {
	approve, deny := Comment{ID: 1, User: "alice", Body: "approve"}, Comment{ID: 2, User: "bob", Body: "deny"}
	for _, cs := range [][]Comment{{approve, deny}, {deny, approve}} {
		res := evaluate(t, "{approvers: [alice, bob], min_approvals: 1}", nil, "req", cs...)
		assert.Equal(t, StatusDenied, res.Status)
		assert.Equal(t, int64(2), res.Denial.CommentID)
	}
}

func TestEditedComments(t *testing.T) {
	assert.Equal(t, StatusPending, evaluate(t, "{approvers: [alice]}", nil, "req", Comment{User: "alice", Body: "approve", Edited: true}).Status)
	assert.Equal(t, StatusDenied, evaluate(t, "{approvers: [alice]}", nil, "req", Comment{User: "alice", Body: "deny", Edited: true}).Status)
}

func TestDenialTeamLookupErrorIsNotIgnored(t *testing.T) {
	cfg := parseConfig(t, "version: 1\npolicies: {p: {approvers: [team:x]}}\nworkflows: {w: {require: [{policy: p}]}}")
	w, _ := cfg.GetWorkflow("w")
	_, err := NewEngine(NewParser(false), false, &errorTeamResolver{}).CanDeny(&Request{Config: cfg, Require: w.Require}, Person{Login: "a"})
	require.Error(t, err)
}

func TestApproversListsOnlyEligibleVoters(t *testing.T) {
	res := evaluate(t, "{approvers: [alice, bob], min_approvals: 1}", nil, "req",
		Comment{User: "stranger", Body: "approve"}, Comment{User: "bob", Body: "lgtm"}, Comment{User: "BOB", Body: "yes"})
	assert.Equal(t, []string{"bob"}, res.Approvers)
}

func TestPeopleAreComparedByIDToo(t *testing.T) {
	const policy = "{approvers: [alice, bob, dave], min_approvals: 2}"
	vote := func(user string, id int64) Comment { return Comment{User: user, UserID: id, Body: "approve"} }
	assert.Equal(t, StatusPending, evaluate(t, policy, nil, "old", vote("alice", 7), vote("bob", 2)).Status, "the requestor, renamed")
	assert.Equal(t, StatusPending, evaluate(t, policy, nil, "bob", vote("alice", 1), vote("bob", 2)).Status, "a new owner of the requestor's name")
	assert.Equal(t, StatusPending, evaluate(t, policy, nil, "req", vote("alice", 1), vote("bob", 1)).Status, "one voter under two names")
	assert.Equal(t, StatusApproved, evaluate(t, policy, nil, "req", vote("alice", 1), vote("bob", 2)).Status)
}

func TestParser_Votes(t *testing.T) {
	const approve, deny, none = "approve", "deny", ""
	for body, want := range map[string][2]string{ // default, slash-only
		"/approve":                 {approve, approve},
		" /Approve! ":              {approve, approve},
		"approve":                  {approve, none},
		"lgtm.":                    {approve, none},
		"/deny":                    {deny, deny},
		"/deny broken on staging":  {deny, deny},
		"/deny\nbroken":            {deny, deny},
		"no":                       {deny, none},
		"/denylist update":         {none, none},
		"/approve once tests pass": {none, none},
		"no problem":               {none, none},
		"I approve":                {none, none},
		"approve\ndeny":            {none, none},
		"> approve":                {none, none},
	} {
		for i, slashOnly := range []bool{false, true} {
			got := NewParser(slashOnly).Parse(body)
			assert.Equal(t, want[i] == approve, got.IsApproval, "%q slashOnly=%v", body, slashOnly)
			assert.Equal(t, want[i] == deny, got.IsDenial, "%q slashOnly=%v", body, slashOnly)
		}
	}
}

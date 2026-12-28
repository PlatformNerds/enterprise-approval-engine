// Command action is the entry point of the approval action.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/action"
)

// Set by the release build.
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

const (
	defaultConfigPath = ".github/approvals.yml"
	defaultWait       = 72 * time.Hour
	// A poll takes at least four requests. GITHUB_TOKEN has 1,000 an hour, for
	// everything in the repository.
	pollInterval = time.Minute
)

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Printf("enterprise-approval-engine %s (commit %s, built %s)\n", version, commit, date)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	name := action.GetInput("action")
	if len(os.Args) > 1 {
		name = os.Args[1]
	}
	op, ok := operations[strings.ToLower(name)]
	if !ok {
		return fmt.Errorf("unknown action %q (expected request, check, process-comment, process-sub-issue-close or close-issue)", name)
	}

	opts := action.HandlerOptions{
		ConfigPath: action.GetInput("config_path"),
		ConfigRepo: action.GetInput("config_repo"),
		SigningKey: action.GetInput("state_signing_key"),
	}
	if opts.ConfigPath == "" {
		opts.ConfigPath = defaultConfigPath
	}
	var err error
	if opts.AllowUnsignedState, err = action.GetInputBool("allow_unsigned_state"); err != nil {
		return err
	}
	if opts.AllowLocalFallback, err = action.GetInputBool("config_local_fallback"); err != nil {
		return err
	}
	handler, err := action.NewHandler(ctx, opts)
	if err != nil {
		return err
	}

	res, err := op(ctx, handler)
	if res == nil {
		return err
	}
	// A result can come with an error: the decision stands, a follow-up failed.
	if res.Message != "" {
		fmt.Println(strings.ReplaceAll(res.Message, "\n", " "))
	}
	fmt.Printf("Status: %s\n", res.Status)
	return errors.Join(err, action.SetOutputs(res.Outputs()), required(res))
}

// required fails a check that must be approved but isn't.
func required(res *action.Result) error {
	must, err := action.GetInputBool("require_approved")
	if err != nil {
		return err
	}
	if must && res.Status != "approved" {
		return fmt.Errorf("issue #%d is not approved (status: %s)", res.IssueNumber, res.Status)
	}
	return nil
}

type operation func(context.Context, *action.Handler) (*action.Result, error)

var operations = map[string]operation{
	"request":                 request,
	"check":                   check,
	"process-comment":         processComment,
	"process-sub-issue-close": processSubIssue,
	"close-issue":             closeIssue,
}

func request(ctx context.Context, h *action.Handler) (*action.Result, error) {
	workflow := action.GetInput("workflow")
	if workflow == "" {
		return nil, errors.New("the workflow input is required for action: request")
	}
	track, err := action.GetInputBool("track_pending_run")
	if err != nil {
		return nil, err
	}
	return h.Request(ctx, action.RequestInput{
		Workflow:        workflow,
		Version:         action.GetInput("version"),
		Environment:     action.GetInput("environment"),
		Ref:             action.GetInput("ref"),
		TrackPendingRun: track,
		Evidence:        action.GetInput("evidence"),
	})
}

func check(ctx context.Context, h *action.Handler) (*action.Result, error) {
	number, err := action.GetInputInt("issue_number")
	if err != nil {
		return nil, err
	}
	if number == 0 {
		return nil, errors.New("the issue_number input is required for action: check")
	}
	wait, err := action.GetInputBool("wait")
	if err != nil {
		return nil, err
	}
	timeout, err := action.GetInputDuration("timeout")
	if err != nil {
		return nil, err
	}
	if timeout == 0 {
		timeout = defaultWait
	}
	return h.Check(ctx, action.CheckInput{
		IssueNumber:  number,
		Wait:         wait,
		Timeout:      timeout,
		PollInterval: pollInterval,
		Workflow:     action.GetInput("workflow"),
		Version:      action.GetInput("version"),
		Environment:  action.GetInput("environment"),
	})
}

func processComment(ctx context.Context, h *action.Handler) (*action.Result, error) {
	event, err := action.ReadEvent()
	if err != nil {
		return nil, err
	}
	if event.Issue == nil || event.Comment == nil {
		return nil, errors.New("action: process-comment must run on issue_comment events")
	}
	env, err := environmentApproval()
	if err != nil {
		return nil, err
	}
	return h.ProcessComment(ctx, action.ProcessCommentInput{
		IssueNumber: event.Issue.Number,
		CommentID:   event.Comment.ID,
		Environment: env,
	})
}

func processSubIssue(ctx context.Context, h *action.Handler) (*action.Result, error) {
	number, err := issueNumber()
	if err != nil {
		return nil, err
	}
	env, err := environmentApproval()
	if err != nil {
		return nil, err
	}
	return h.ProcessSubIssue(ctx, number, env)
}

func closeIssue(ctx context.Context, h *action.Handler) (*action.Result, error) {
	number, err := issueNumber()
	if err != nil {
		return nil, err
	}
	env, err := environmentApproval()
	if err != nil {
		return nil, err
	}
	return h.CloseIssue(ctx, number, env)
}

func environmentApproval() (action.EnvironmentApproval, error) {
	enabled, err := action.GetInputBool("approve_environment_deployment")
	return action.EnvironmentApproval{Enabled: enabled, Token: action.GetInput("environment_approval_token")}, err
}

// issueNumber comes from the issue_number input or the event.
func issueNumber() (int, error) {
	number, err := action.GetInputInt("issue_number")
	if err != nil || number != 0 {
		return number, err
	}
	event, err := action.ReadEvent()
	if err != nil {
		return 0, err
	}
	if event.Issue == nil {
		return 0, errors.New("the event has no issue; set the issue_number input")
	}
	return event.Issue.Number, nil
}

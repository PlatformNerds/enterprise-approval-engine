package action

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/approval"
	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
)

// requestors returns the people behind this run, who may not approve what they
// request. The first is the one to show as the requestor.
//
// It refuses runs that hide the person who started them. Anyone with write
// access can have a workflow start another one, which then runs as
// github-actions[bot] or as an app, and then approve "its" request.
func (h *Handler) requestors(ctx context.Context, name string, w *config.Workflow) ([]approval.Person, error) {
	actor := os.Getenv("GITHUB_ACTOR")
	if actor == "" {
		return nil, errors.New("GITHUB_ACTOR is not set, so self-approval could not be prevented")
	}
	logins := []string{actor, os.Getenv("GITHUB_TRIGGERING_ACTOR")}
	hidden := ""
	switch event := os.Getenv("GITHUB_EVENT_NAME"); event {
	case "schedule":
		// The actor is whoever last changed the schedule.
		hidden = "a schedule"
	case "workflow_run":
		e, err := ReadEvent()
		if err != nil {
			return nil, err
		}
		if e.WorkflowRun == nil || e.WorkflowRun.Actor.Login == "" {
			return nil, errors.New("the workflow_run event does not say who started the other workflow")
		}
		switch e.WorkflowRun.Event {
		case "schedule":
			hidden = "a schedule"
		case "workflow_run":
			hidden = "a chain of workflows" // Whose first link is unknown
		}
		logins = append(logins, e.WorkflowRun.Actor.Login, e.WorkflowRun.TriggeringActor.Login)
	}

	var people []approval.Person
	for _, login := range logins {
		if login == "" || slices.ContainsFunc(people, func(p approval.Person) bool { return strings.EqualFold(p.Login, login) }) {
			continue
		}
		account, err := h.client.GetAccount(ctx, login)
		if err != nil {
			return nil, err
		}
		if !account.Person {
			hidden = login
		}
		people = append(people, approval.Person{Login: login, ID: account.ID})
	}

	// The runner knows the actor's ID. If the name has another one by now, the
	// account was renamed since the run was first started.
	if s := os.Getenv("GITHUB_ACTOR_ID"); s != "" {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("GITHUB_ACTOR_ID is not a number: %q", s)
		}
		if people[0].ID != 0 && people[0].ID != id {
			return nil, fmt.Errorf("the name %s now belongs to another account than the one that started this run; start a new run", actor)
		}
		people[0].ID = id
	}

	if hidden != "" && !w.AllowBotRequestor && !h.config.Defaults.AllowSelfApproval {
		return nil, fmt.Errorf("this run was started by %s, which hides the person behind it, so they could approve their own request; "+
			"start the workflow yourself, or accept this with allow_bot_requestor: true on workflow %q", hidden, name)
	}
	return people, nil
}

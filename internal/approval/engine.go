package approval

import (
	"fmt"
	"slices"
	"strings"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
)

// Engine evaluates approval status based on comments and configuration.
type Engine struct {
	parser            *Parser
	allowSelfApproval bool
	teamResolver      TeamResolver
}

// TeamResolver resolves team membership. Can be nil if teams aren't used.
type TeamResolver interface {
	GetTeamMembers(team string) ([]string, error)
}

// NewEngine creates a new approval engine.
func NewEngine(parser *Parser, allowSelfApproval bool, teamResolver TeamResolver) *Engine {
	return &Engine{parser: parser, allowSelfApproval: allowSelfApproval, teamResolver: teamResolver}
}

// Evaluate checks the approval status for a request.
//
//   - A denial by any eligible user ends the request, whatever else was said.
//   - Otherwise any one satisfied requirement approves it (OR logic).
//   - Within a requirement, either all approvers or min_approvals of them must
//     approve. A requirement nobody can approve is never satisfied.
//   - Edited comments never approve: write access is enough to edit somebody
//     else's comment. Edited denials still count, which errs towards stopping.
func (e *Engine) Evaluate(req *Request) (*ApprovalResult, error) {
	result := &ApprovalResult{Status: StatusPending}

	var approvals []Person
	for _, c := range req.Comments {
		switch parsed := e.parser.Parse(c.Body); {
		case parsed.IsDenial:
			eligible, err := e.CanDeny(req, c.Author())
			if err != nil {
				return nil, err
			}
			if eligible && result.Denial == nil {
				result.Status = StatusDenied
				result.Denier = c.User
				result.Denial = &Vote{User: c.User, CommentID: c.ID, Timestamp: c.CreatedAt, Comment: c.Body}
			}
		case parsed.IsApproval && !c.Edited:
			approvals = append(approvals, c.Author())
		}
	}

	for _, requirement := range req.Require {
		group, err := e.evaluateGroup(req, requirement, approvals)
		if err != nil {
			return nil, err
		}
		result.Groups = append(result.Groups, group)
		if group.Satisfied && result.Status == StatusPending {
			result.Status = StatusApproved
			result.SatisfiedGroup = group.Name
			result.Approvers = group.Approved
		}
	}
	return result, nil
}

// CanApprove reports whether a user's approval counts towards any requirement.
func (e *Engine) CanApprove(req *Request, user Person) (bool, error) {
	if !e.allowSelfApproval && slices.ContainsFunc(req.Requestors, user.Is) {
		return false, nil
	}
	return e.isApprover(req.Config, req.Require, user.Login)
}

// CanDeny reports whether a user may deny. Requestors who are also approvers
// can always withdraw their own request, even when they can't approve it.
func (e *Engine) CanDeny(req *Request, user Person) (bool, error) {
	return e.isApprover(req.Config, slices.Concat(req.Require, req.DenyAlso), user.Login)
}

func (e *Engine) isApprover(cfg *config.Config, requirements []config.Requirement, user string) (bool, error) {
	for _, r := range requirements {
		expanded, err := e.expandApprovers(cfg.ApproversFor(r))
		if err != nil {
			return false, err
		}
		if containsUser(expanded, user) {
			return true, nil
		}
	}
	return false, nil
}

func (e *Engine) evaluateGroup(req *Request, requirement config.Requirement, approvals []Person) (GroupStatus, error) {
	if requirement.Policy != "" {
		policy, ok := req.Config.Policies[requirement.Policy]
		if !ok {
			return GroupStatus{}, fmt.Errorf("policy %q is not defined", requirement.Policy)
		}
		if policy.UsesAdvancedFormat() {
			return e.evaluateAdvancedGroup(req, requirement, policy, approvals)
		}
	}

	approvers, minApprovals, requireAll := req.Config.ResolveRequirement(requirement)
	t, err := e.tally(req, approvers, minApprovals, requireAll, approvals)
	if err != nil {
		return GroupStatus{}, err
	}
	return GroupStatus{
		Name:        requirement.Name(),
		Approvers:   t.approvers,
		RequireAll:  requireAll,
		MinRequired: minApprovals,
		Current:     len(t.approved),
		Approved:    t.approved,
		Satisfied:   t.satisfied,
	}, nil
}

type tally struct {
	approvers, approved []string
	satisfied           bool
}

// tally counts the approvals that come from the given approvers.
func (e *Engine) tally(req *Request, approvers []string, minApprovals int, requireAll bool, approvals []Person) (tally, error) {
	eligible, err := e.expandApprovers(approvers)
	if err != nil {
		return tally{}, err
	}
	if requireAll {
		// "Everyone" must include every team that was named. A team that is
		// empty, or only has the requestor, would otherwise drop out of the
		// requirement unnoticed. Requestors named themselves are just left out.
		for _, a := range approvers {
			members, err := e.expandApprovers([]string{a})
			if err != nil {
				return tally{}, err
			}
			if config.IsTeam(a) {
				members = e.withoutRequestors(req, members)
			}
			if len(members) == 0 {
				return tally{approvers: eligible}, nil
			}
		}
	}
	eligible = e.withoutRequestors(req, eligible)

	var counted []Person
	var approved []string
	for _, voter := range approvals {
		if !e.allowSelfApproval && slices.ContainsFunc(req.Requestors, voter.Is) {
			continue // Possibly under a new name
		}
		if containsUser(eligible, voter.Login) && !slices.ContainsFunc(counted, voter.Is) {
			counted = append(counted, voter)
			approved = append(approved, voter.Login)
		}
	}

	needed := minApprovals
	if requireAll {
		needed = len(eligible)
	}
	return tally{
		approvers: eligible,
		approved:  approved,
		satisfied: needed > 0 && len(approved) >= needed,
	}, nil
}

// withoutRequestors removes the requestors, unless they may approve.
func (e *Engine) withoutRequestors(req *Request, users []string) []string {
	if e.allowSelfApproval {
		return users
	}
	for _, requestor := range req.Requestors {
		users = filterUser(users, requestor.Login)
	}
	return users
}

// evaluateAdvancedGroup evaluates a group with the advanced "from" format.
func (e *Engine) evaluateAdvancedGroup(req *Request, requirement config.Requirement, policy config.Policy, approvals []Person) (GroupStatus, error) {
	status := GroupStatus{Name: requirement.Name(), Logic: policy.GetLogic()}
	results := make([]bool, len(policy.From))
	for i, source := range policy.From {
		t, err := e.tally(req, source.GetApprovers(), source.GetMinApprovals(), source.GetRequireAll(), approvals)
		if err != nil {
			return GroupStatus{}, err
		}
		name := "users"
		if source.Team != "" {
			name = source.Team
		} else if source.User != "" {
			name = source.User
		}
		status.Sources = append(status.Sources, SourceStatus{
			Name:        name,
			Approvers:   t.approvers,
			RequireAll:  source.GetRequireAll(),
			MinRequired: source.GetMinApprovals(),
			Current:     len(t.approved),
			Approved:    t.approved,
			Satisfied:   t.satisfied,
		})
		status.Approvers = append(status.Approvers, t.approvers...)
		status.Approved = append(status.Approved, t.approved...)
		results[i] = t.satisfied
	}
	status.Approvers = deduplicateUsers(status.Approvers)
	status.Approved = deduplicateUsers(status.Approved)
	status.Current = len(status.Approved)
	status.Satisfied = evaluateExpression(policy.From, results, status.Logic)
	return status, nil
}

// evaluateExpression combines source results. AND binds tighter than OR, so
// "A and B or C and D" means "(A and B) or (C and D)".
func evaluateExpression(sources []config.ApproverSource, results []bool, defaultLogic string) bool {
	if len(sources) == 0 {
		return false
	}
	current := results[0]
	for i := 1; i < len(sources); i++ {
		logic := sources[i-1].Logic
		if logic == "" {
			logic = defaultLogic
		}
		if logic == "or" {
			if current {
				return true
			}
			current = results[i]
		} else {
			current = current && results[i]
		}
	}
	return current
}

// expandApprovers expands team references to individual users, without duplicates.
func (e *Engine) expandApprovers(approvers []string) ([]string, error) {
	var expanded []string
	for _, approver := range approvers {
		if !config.IsTeam(approver) || e.teamResolver == nil {
			// Without a resolver a team reference stays as it is and matches nobody.
			expanded = append(expanded, approver)
			continue
		}
		members, err := e.teamResolver.GetTeamMembers(config.ParseTeam(approver))
		if err != nil {
			return nil, err
		}
		expanded = append(expanded, members...)
	}
	return deduplicateUsers(expanded), nil
}

// deduplicateUsers removes duplicate usernames (case-insensitive).
func deduplicateUsers(users []string) []string {
	var result []string
	for _, u := range users {
		if !containsUser(result, u) {
			result = append(result, u)
		}
	}
	return result
}

// containsUser checks if a user is in a list (case-insensitive).
func containsUser(list []string, user string) bool {
	return slices.ContainsFunc(list, func(u string) bool { return strings.EqualFold(u, user) })
}

// filterUser removes a user from a list (case-insensitive).
func filterUser(users []string, exclude string) []string {
	var filtered []string
	for _, u := range users {
		if !strings.EqualFold(u, exclude) {
			filtered = append(filtered, u)
		}
	}
	return filtered
}

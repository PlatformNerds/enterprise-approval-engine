// Package approval implements the approval logic engine.
package approval

import (
	"strings"
	"time"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
)

// Status represents the current approval state.
type Status string

const (
	StatusPending  Status = "pending"
	StatusApproved Status = "approved"
	StatusDenied   Status = "denied"
	StatusTimeout  Status = "timeout"
	// StatusCancelled means the request can no longer be approved.
	StatusCancelled Status = "cancelled"
)

// Person is a GitHub account. Its login can be changed, and then be claimed by
// somebody else; its ID can't.
type Person struct {
	Login string `json:"login"`
	ID    int64  `json:"id,omitempty"` // 0 if unknown
}

// Is reports whether both are the same account. Either the ID or the login is
// enough, as this is used to exclude people.
func (p Person) Is(other Person) bool {
	return (p.ID != 0 && p.ID == other.ID) || strings.EqualFold(p.Login, other.Login)
}

// Vote is one counted approval or denial.
type Vote struct {
	User      string
	CommentID int64
	Timestamp time.Time
	Comment   string
}

// GroupStatus tracks approval progress for a single requirement group.
type GroupStatus struct {
	Name        string         // Policy name or "custom"
	Approvers   []string       // Eligible approvers for this group (flattened)
	RequireAll  bool           // If true, all must approve; otherwise use MinRequired
	MinRequired int            // Minimum approvals needed (if not RequireAll)
	Current     int            // Current approval count
	Approved    []string       // Users who have approved, in order
	Satisfied   bool           // Whether this group's requirement is met
	Sources     []SourceStatus // Per-source status (for advanced "from" format)
	Logic       string         // "and" or "or" - how sources are combined
}

// SourceStatus tracks approval progress for a single source within a group.
type SourceStatus struct {
	Name        string   // Source identifier (team name, user, etc.)
	Approvers   []string // Eligible approvers from this source
	RequireAll  bool     // If true, all must approve
	MinRequired int      // Minimum approvals needed
	Current     int      // Current approval count from this source
	Approved    []string // Users from this source who approved
	Satisfied   bool     // Whether this source's requirement is met
}

// ApprovalResult contains the full approval status.
type ApprovalResult struct {
	Status         Status
	Groups         []GroupStatus
	SatisfiedGroup string   // Name of the first satisfied group (OR logic)
	Approvers      []string // Eligible users who approved in the satisfied group
	Denial         *Vote    // The denial that ended the request, if any
	Denier         string   // User who denied (if denied)
}

// Request contains the context for evaluating an approval.
type Request struct {
	Config *config.Config
	// Require lists the approval paths. Any one of them is enough.
	Require []config.Requirement
	// DenyAlso lists further requirements whose approvers may deny, such as
	// those of later pipeline stages.
	DenyAlso []config.Requirement
	// Requestors are the users behind the request. They cannot approve it
	// unless self-approval is allowed.
	Requestors []Person
	Comments   []Comment
}

// Comment represents an issue comment for approval parsing.
type Comment struct {
	ID        int64
	User      string
	UserID    int64
	Body      string
	Edited    bool // Changed since it was posted, possibly by somebody else
	CreatedAt time.Time
}

// Author returns who posted the comment.
func (c Comment) Author() Person { return Person{Login: c.User, ID: c.UserID} }

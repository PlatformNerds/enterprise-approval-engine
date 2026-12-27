package action

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/approval"
)

// Request statuses stored in IssueState.Status. All but pending are final.
const (
	statusPending   = "pending"
	statusApproved  = "approved"
	statusDenied    = "denied"
	statusExpired   = "expired"
	statusCancelled = "cancelled"
)

// IssueState is the engine's record of a request, kept in a hidden comment in
// the issue body. Anyone with write access can edit the body, so it is signed.
// Who may approve is never stored here: that always comes from the config.
type IssueState struct {
	Workflow    string `json:"workflow"`
	Version     string `json:"version,omitempty"`
	Environment string `json:"environment,omitempty"`
	Requestor   string `json:"requestor"`
	RequestorID int64  `json:"requestor_id,omitempty"`
	// AlsoRequestedBy are others behind the run, such as who re-ran it.
	AlsoRequestedBy []approval.Person `json:"also_requested_by,omitempty"`

	RunID     string `json:"run_id,omitempty"`
	CommitSHA string `json:"commit_sha"` // The commit being approved, and the only one ever tagged
	Branch    string `json:"branch,omitempty"`
	CreatedAt string `json:"created_at"`

	Status         string   `json:"status"`
	CompletedAt    string   `json:"completed_at,omitempty"`
	DecisionID     int64    `json:"decision_id,omitempty"` // Comment (or sub-issue) that caused the last transition
	Approvers      []string `json:"approvers,omitempty"`
	SatisfiedGroup string   `json:"satisfied_group,omitempty"`
	Denier         string   `json:"denier,omitempty"`
	Done           []string `json:"done,omitempty"` // Side effects already carried out

	Tag string `json:"tag,omitempty"` // Tag this request creates, once decided
	// AutoVersion means the engine chose Version, so it may choose another one
	// if somebody else takes the tag first.
	AutoVersion bool `json:"auto_version,omitempty"`

	Evidence     []EvidenceInfo `json:"evidence,omitempty"`
	CancelReason string         `json:"cancel_reason,omitempty"` // If the engine cancelled the request

	// Pipelines
	Pipeline       []string          `json:"pipeline,omitempty"` // Stage names when the request was made
	CurrentStage   int               `json:"current_stage,omitempty"`
	StageStartedAt string            `json:"stage_started_at"`
	AfterComment   int64             `json:"after_comment,omitempty"` // Approvals must be newer than this comment
	OpenedAt       time.Time         `json:"opened_at,omitzero"`      // Closing a sub-issue only counts after this, by GitHub's clock
	StageHistory   []StageCompletion `json:"stage_history,omitempty"`
	SubIssues      []SubIssueInfo    `json:"sub_issues,omitempty"`

	// Release contents
	PreviousTag    string       `json:"previous_tag,omitempty"`
	PRs            []PRInfo     `json:"prs,omitempty"`
	Commits        []CommitInfo `json:"commits,omitempty"`
	OmittedPRs     int          `json:"omitted_prs,omitempty"`
	OmittedCommits int          `json:"omitted_commits,omitempty"`

	// PendingRunID is the workflow run waiting for environment approval (Flow A).
	PendingRunID int64 `json:"pending_run_id,omitempty"`
}

// SubIssueInfo tracks the sub-issue used to approve one stage.
type SubIssueInfo struct {
	IssueNumber int    `json:"issue_number"`
	Stage       string `json:"stage"`
	Status      string `json:"status"` // "open", "approved" or "denied"
	// Votes are eligible users who closed the sub-issue, when closing counts
	// as approval (require_approval_comment: false).
	Votes []approval.Person `json:"votes,omitempty"`
}

// StageCompletion records when a stage was completed.
type StageCompletion struct {
	Stage      string   `json:"stage"`
	Approvers  []string `json:"approvers,omitempty"` // Empty for auto-approved stages
	ApprovedAt string   `json:"approved_at"`
}

// PRInfo contains information about a PR included in the release.
type PRInfo struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Author string `json:"author"`
}

// CommitInfo contains information about a commit included in the release.
type CommitInfo struct {
	SHA     string `json:"sha"`
	Message string `json:"message"` // First line only
}

// clone returns a copy that is not affected by changes to s.
func (s *IssueState) clone() *IssueState {
	c := *s
	c.Done, c.StageHistory, c.SubIssues = slices.Clone(s.Done), slices.Clone(s.StageHistory), slices.Clone(s.SubIssues)
	return &c
}

func (s *IssueState) isDone(step string) bool {
	for _, d := range s.Done {
		if d == step {
			return true
		}
	}
	return false
}

func (s *IssueState) subIssueFor(stage string) *SubIssueInfo {
	for i := range s.SubIssues {
		if s.SubIssues[i].Stage == stage {
			return &s.SubIssues[i]
		}
	}
	return nil
}

const (
	stateMarkerStart = "<!-- issueops-state:"
	stateMarkerEnd   = " -->"
	signaturePrefix  = " sig=v1:"
	signatureDomain  = "enterprise-approval-engine/state/v1"
	minKeyLength     = 32

	// maxBodyLength is GitHub's limit on the characters in an issue body.
	maxBodyLength = 65536
)

// errNoState means the issue body has no engine state at all.
var errNoState = errors.New("this issue has no approval state; it was not created by the engine, or the state was removed from its body")

// Signer reads and writes issue state. The signature covers the repository and
// issue number, so valid state cannot be copied to another request.
type Signer struct {
	key  []byte // nil in unsigned mode
	repo string
}

// NewSigner creates a Signer for the "owner/repo" repository.
func NewSigner(key, repo string, allowUnsigned bool) (*Signer, error) {
	switch {
	case key != "" && len(key) < minKeyLength:
		return nil, fmt.Errorf("state_signing_key must be at least %d characters; generate one with: openssl rand -hex 32", minKeyLength)
	case key != "":
		return &Signer{key: []byte(key), repo: strings.ToLower(repo)}, nil
	case allowUnsigned:
		return &Signer{repo: strings.ToLower(repo)}, nil
	}
	return nil, errors.New("state_signing_key is required: without it anyone who can edit an issue could forge an approval. " +
		"Generate one with `openssl rand -hex 32` and store it as a secret (see SECURITY.md)")
}

// Signed reports whether state is signed.
func (s *Signer) Signed() bool { return s.key != nil }

func (s *Signer) signature(issue int, payload string) string {
	mac := hmac.New(sha256.New, s.key)
	// None of the parts before the payload can contain a newline.
	_, _ = mac.Write([]byte(signatureDomain + "\n" + s.repo + "\n" + strconv.Itoa(issue) + "\n" + payload))
	return hex.EncodeToString(mac.Sum(nil))
}

// Embed appends the state to a rendered body. Anything in the body that looks
// like a state marker is defused first.
func (s *Signer) Embed(body string, issue int, state *IssueState) (string, error) {
	// json.Marshal escapes < and >, so the payload can't end the comment early.
	payload, err := json.Marshal(state)
	if err != nil {
		return "", fmt.Errorf("failed to encode issue state: %w", err)
	}
	marker := stateMarkerStart + string(payload)
	if s.Signed() {
		marker += signaturePrefix + s.signature(issue, string(payload))
	}
	out := strings.TrimRight(defuseMarkers(body), "\n") + "\n\n" + marker + stateMarkerEnd
	if n := utf8.RuneCountInString(out); n > maxBodyLength {
		return "", fmt.Errorf("the issue body is too long (%d characters, GitHub allows %d); shorten the template or turn off track_prs or track_commits", n, maxBodyLength)
	}
	return out, nil
}

// Extract returns the verified state from an issue body.
func (s *Signer) Extract(body string, issue int) (*IssueState, error) {
	_, rest, found := strings.Cut(body, stateMarkerStart)
	if !found {
		return nil, errNoState
	}
	if strings.Contains(rest, stateMarkerStart) {
		return nil, errors.New("the issue body contains more than one approval state; it has been tampered with")
	}
	content, _, found := strings.Cut(rest, stateMarkerEnd)
	if !found {
		return nil, errors.New("the approval state in the issue body is truncated")
	}

	payload := content
	if s.Signed() {
		i := strings.LastIndex(content, signaturePrefix)
		if i < 0 {
			return nil, errors.New("the approval state is not signed; requests made before v1, or with allow_unsigned_state, must be created again")
		}
		payload = content[:i]
		if !hmac.Equal([]byte(content[i+len(signaturePrefix):]), []byte(s.signature(issue, payload))) {
			return nil, errors.New("the approval state has an invalid signature: it was edited, copied from another issue, signed with a different state_signing_key, or the repository was renamed")
		}
	} else if i := strings.LastIndex(content, signaturePrefix); i >= 0 {
		return nil, errors.New("the approval state is signed but no state_signing_key was given to verify it")
	}

	var state IssueState
	if err := json.Unmarshal([]byte(payload), &state); err != nil {
		return nil, fmt.Errorf("failed to decode the approval state: %w", err)
	}
	return &state, nil
}

func defuseMarkers(body string) string {
	return strings.ReplaceAll(body, "issueops-state:", "issueops-state&#58;")
}

package approval

import (
	"regexp"
	"strings"
)

// A vote must be the whole comment, so that "approve once tests pass" or
// "I can't approve this" is not mistaken for one. The exception is a reason
// after /deny.
var (
	approvePattern      = regexp.MustCompile(`(?i)^(?:/approve|approved?|lgtm|yes)[.!]?$`)
	denyPattern         = regexp.MustCompile(`(?i)^(?:/deny|deny|denied|reject|rejected|no)[.!]?$`)
	slashApprovePattern = regexp.MustCompile(`(?i)^/approve[.!]?$`)
	slashDenyPattern    = regexp.MustCompile(`(?i)^/deny(?:[.!]?$|\s)`)
)

// Parser handles parsing of approval/denial comments.
type Parser struct {
	slashOnly bool
}

// NewParser creates a comment parser. With slashOnly, only /approve and /deny count.
func NewParser(slashOnly bool) *Parser { return &Parser{slashOnly: slashOnly} }

// ParseResult contains the result of parsing a comment.
type ParseResult struct {
	IsApproval bool
	IsDenial   bool
}

// IsVote reports whether the comment is an approval or a denial.
func (r ParseResult) IsVote() bool { return r.IsApproval || r.IsDenial }

// Parse parses a comment body to detect approval or denial.
func (p *Parser) Parse(body string) ParseResult {
	body = strings.TrimSpace(body)
	if slashDenyPattern.MatchString(body) || (!p.slashOnly && denyPattern.MatchString(body)) {
		return ParseResult{IsDenial: true}
	}
	if slashApprovePattern.MatchString(body) || (!p.slashOnly && approvePattern.MatchString(body)) {
		return ParseResult{IsApproval: true}
	}
	return ParseResult{}
}

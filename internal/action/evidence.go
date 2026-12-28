package action

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/PlatformNerds/enterprise-approval-engine/internal/config"
)

// Evidence is what approvers base their decision on, such as a plan or a test
// report. It is attached to the issue as issue artifacts. Those can be edited,
// so the signed state holds the version and digest of each, and any change
// voids the request.

// maxEvidenceSize keeps a wrong path from uploading something huge. GitHub does
// not document its own limit.
const maxEvidenceSize = 1 << 20

var (
	evidenceName = regexp.MustCompile(`^` + config.EvidenceNamePattern + `$`)
	backticks    = regexp.MustCompile("`+")
)

// EvidenceInfo identifies one attached artifact.
type EvidenceInfo struct {
	Name       string `json:"name"`
	Number     int    `json:"number"`
	ID         int64  `json:"id"`
	Version    int    `json:"version"`
	SHA256     string `json:"sha256"`      // Of the artifact's body
	FileSHA256 string `json:"file_sha256"` // Of the file it was made from
	URL        string `json:"url,omitempty"`
}

// evidenceFile is evidence that is not attached yet.
type evidenceFile struct {
	name, kind, body, digest string
}

// readEvidence reads the files in the evidence input, one name=path per line.
func readEvidence(input string, required []string) ([]evidenceFile, error) {
	var files []evidenceFile
	has := func(name string) bool {
		return slices.ContainsFunc(files, func(f evidenceFile) bool { return strings.EqualFold(f.name, name) })
	}
	for _, line := range strings.Split(input, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, path, ok := strings.Cut(line, "=")
		name, path = strings.TrimSpace(name), strings.TrimSpace(path)
		if !ok || path == "" {
			return nil, fmt.Errorf("invalid evidence %q: use one name=path per line", line)
		}
		if !evidenceName.MatchString(name) {
			return nil, fmt.Errorf("invalid evidence name %q: use up to 64 letters, digits, spaces and . _ -", name)
		}
		if has(name) {
			return nil, fmt.Errorf("evidence %q is given twice", name)
		}
		content, err := readWorkspaceFile(path)
		if err != nil {
			return nil, fmt.Errorf("evidence %q: %w", name, err)
		}
		f := evidenceFile{name: name, digest: digest(content)}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".md", ".markdown":
			f.kind, f.body = "generic", content
		case ".html", ".htm":
			f.kind, f.body = "embedded_html", content
		default:
			// As Markdown, parts of the file could be invisible to approvers.
			f.kind, f.body = "generic", fenced(content)
		}
		files = append(files, f)
	}
	for _, name := range required {
		if !has(name) {
			return nil, fmt.Errorf("the workflow requires evidence %q; add it to the evidence input", name)
		}
	}
	return files, nil
}

// readWorkspaceFile reads a text file, and nothing outside the workspace.
func readWorkspaceFile(path string) (string, error) {
	root, err := os.OpenRoot(".")
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxEvidenceSize+1))
	switch {
	case err != nil:
		return "", err
	case len(data) > maxEvidenceSize:
		return "", fmt.Errorf("%s is larger than 1 MiB; attach a summary instead", path)
	case strings.TrimSpace(string(data)) == "":
		return "", fmt.Errorf("%s is empty", path)
	case !utf8.Valid(data) || slices.Contains(data, 0):
		return "", fmt.Errorf("%s is not a text file", path)
	}
	return string(data), nil
}

// fenced puts text in a code block that the text itself cannot close.
func fenced(text string) string {
	fence := "```"
	for _, run := range backticks.FindAllString(text, -1) {
		if len(run) >= len(fence) {
			fence = strings.Repeat("`", len(run)+1)
		}
	}
	return fence + "text\n" + strings.TrimSuffix(text, "\n") + "\n" + fence
}

// attachEvidence creates the artifacts and records what GitHub stored.
func (h *Handler) attachEvidence(ctx context.Context, r *request, files []evidenceFile) error {
	for _, f := range files {
		a, err := h.client.CreateArtifact(ctx, r.issue.Number, f.kind, f.name, f.body)
		if err != nil {
			return err
		}
		if a.Name != f.name || normalized(a.Body) != normalized(f.body) {
			return fmt.Errorf("GitHub stored evidence %q differently from how it was sent", f.name)
		}
		r.state.Evidence = append(r.state.Evidence, EvidenceInfo{
			Name: a.Name, Number: a.Number, ID: a.ID, Version: a.Version,
			SHA256: digest(a.Body), FileSHA256: f.digest, URL: a.HTMLURL,
		})
	}
	return nil
}

// checkEvidence returns why the evidence is no longer what the request was made
// with, or "" if it is. A version is never used twice, so an edit that was
// undone shows as well.
func (h *Handler) checkEvidence(ctx context.Context, r *request) (string, error) {
	for _, name := range r.workflow.RequiredEvidence {
		if !slices.ContainsFunc(r.state.Evidence, func(e EvidenceInfo) bool { return strings.EqualFold(e.Name, name) }) {
			return "", errors.New("the workflow now requires evidence \"" + name + "\", which this request does not have; create a new request")
		}
	}
	for _, e := range r.state.Evidence {
		a, err := h.client.GetArtifact(ctx, r.issue.Number, e.Number)
		switch {
		case err != nil:
			return "", err
		case a == nil:
			return fmt.Sprintf("Evidence %q was deleted.", e.Name), nil
		case a.ID != e.ID || a.Name != e.Name || a.Version != e.Version || digest(a.Body) != e.SHA256:
			return fmt.Sprintf("Evidence %q was changed.", e.Name), nil
		}
	}
	return "", nil
}

func evidenceTable(evidence []EvidenceInfo) string {
	if len(evidence) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("| Evidence | SHA-256 of the file |\n|----------|---------------------|\n")
	for _, e := range evidence {
		name := e.Name
		if e.URL != "" {
			name = "[" + name + "](" + e.URL + ")"
		}
		fmt.Fprintf(&sb, "| %s | `%s` |\n", name, e.FileSHA256)
	}
	return sb.String()
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// normalized ignores differences in line endings and surrounding space.
func normalized(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
}

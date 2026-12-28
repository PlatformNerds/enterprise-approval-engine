// Package fakegithub is an in-memory stand-in for the parts of the GitHub API
// the action uses. It exists for tests only.
package fakegithub

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Repo is the repository the server hosts.
const Repo = "acme/app"

// HeadSHA is the commit at the head of the default branch.
const HeadSHA = "ffffffffffffffffffffffffffffffffffffffff"

// Comment is an issue comment.
type Comment struct {
	ID               int64
	User, Body       string
	Created, Updated time.Time
	LastEdited       *time.Time // Only visible through GraphQL
}

// Issue is an issue with its comments.
type Issue struct {
	Number            int
	Title, Body       string
	State, ClosedBy   string
	ClosedAt          time.Time
	Labels, Assignees []string
	Parent            int
	Comments          []*Comment
}

// Server is a fake GitHub. Fields may be set before use; use the methods, or
// hold the lock, once requests are being served.
type Server struct {
	*httptest.Server
	sync.Mutex

	Issues    map[int]*Issue
	Tags      map[string]string            // name -> commit
	Branches  map[string]string            // name -> commit
	Teams     map[string][]string          // "org/slug" -> members
	Files     map[string]map[string]string // repo -> path -> content
	Waiting   map[int64][]string           // run -> environments waiting for approval
	Approved  []string                     // "run/environment"
	Rejected  []string                     // "run/environment"
	Reactions map[int64][]string           // comment -> reactions
	Commits   []map[string]any             // returned by every comparison
	Compared  []string                     // base...head of comparisons
	OnMain    []string                     // older commits of the default branch
	Pulls     map[int]map[string]any
	Milestone map[string]string // title -> state
	Artifacts map[int][]*Artifact
	// Fail maps "METHOD path-fragment" to the status such requests get.
	Fail map[string]int
	Log  []string // "METHOD path"
	// Private and FreePlan make branch protection unavailable, if both are set.
	Private, FreePlan bool
	Protected         bool // The default branch has branch protection
	RequiresPR        bool // A ruleset wants pull requests for it
	// PageSize caps the entries per page. GitHub's own limit is 100.
	PageSize int

	// UserIDs overrides the ID that is otherwise derived from a user's name, to
	// act out a rename.
	UserIDs map[string]int64

	clock      time.Time
	nextID     int64
	tagObjects map[string]string
}

// Artifact is an issue artifact; the last version is the current one.
type Artifact struct {
	Number   int
	ID       int64
	Name     string
	Type     string
	Versions []string
}

// New starts a fake GitHub server.
func New() *Server {
	s := &Server{
		Issues: map[int]*Issue{}, Tags: map[string]string{}, Branches: map[string]string{"main": HeadSHA},
		Teams: map[string][]string{}, Files: map[string]map[string]string{}, Waiting: map[int64][]string{},
		Reactions: map[int64][]string{}, Pulls: map[int]map[string]any{}, Milestone: map[string]string{},
		Artifacts: map[int][]*Artifact{}, Fail: map[string]int{}, UserIDs: map[string]int64{}, PageSize: 100, tagObjects: map[string]string{}, nextID: 1000, clock: time.Now().UTC().Truncate(time.Second),
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// tick returns the time of an event. Events are a second apart, as GitHub's
// timestamps can't tell more.
func (s *Server) tick() time.Time { s.clock = s.clock.Add(time.Second); return s.clock }

func (s *Server) id() int64 { s.nextID++; return s.nextID }

// AddComment posts a comment as a user and returns its ID.
func (s *Server) AddComment(issue int, user, body string) int64 {
	s.Lock()
	defer s.Unlock()
	return s.addComment(issue, user, body).ID
}

func (s *Server) addComment(issue int, user, body string) *Comment {
	now := s.tick()
	c := &Comment{ID: s.id(), User: user, Body: body, Created: now, Updated: now}
	s.Issues[issue].Comments = append(s.Issues[issue].Comments, c)
	return c
}

// EditComment changes a comment's text a minute after it was posted.
func (s *Server) EditComment(id int64, body string) { s.editComment(id, body, time.Minute) }

// EditCommentAtOnce changes a comment's text in the second it was posted, which
// leaves the timestamps of the REST API as they were.
func (s *Server) EditCommentAtOnce(id int64, body string) { s.editComment(id, body, 0) }

func (s *Server) editComment(id int64, body string, after time.Duration) {
	s.Lock()
	defer s.Unlock()
	if c := s.findComment(id); c != nil {
		at := c.Created.Add(after)
		c.Body, c.Updated, c.LastEdited = body, at, &at
	}
}

func (s *Server) findComment(id int64) *Comment {
	for _, i := range s.Issues {
		for _, c := range i.Comments {
			if c.ID == id {
				return c
			}
		}
	}
	return nil
}

// SetState opens or closes an issue as a user.
func (s *Server) SetState(issue int, state, user string) {
	s.Lock()
	defer s.Unlock()
	s.Issues[issue].State, s.Issues[issue].ClosedBy, s.Issues[issue].ClosedAt = state, user, s.tick()
}

// SetBody replaces an issue's body, as anyone with write access can.
func (s *Server) SetBody(issue int, body string) {
	s.Lock()
	defer s.Unlock()
	s.Issues[issue].Body = body
}

// EditArtifact saves a new version of an artifact, as anyone with write access can.
func (s *Server) EditArtifact(issue, number int, body string) {
	s.Lock()
	defer s.Unlock()
	a := s.Artifacts[issue][number-1]
	a.Versions = append(a.Versions, body)
}

// DeleteArtifacts removes all artifacts of an issue.
func (s *Server) DeleteArtifacts(issue int) {
	s.Lock()
	defer s.Unlock()
	s.Artifacts[issue] = nil
}

// Get returns a copy of an issue.
func (s *Server) Get(issue int) Issue {
	s.Lock()
	defer s.Unlock()
	i, ok := s.Issues[issue]
	if !ok {
		return Issue{}
	}
	out := *i
	out.Comments = slices.Clone(i.Comments)
	return out
}

// Tag returns the commit a tag points to, or "".
func (s *Server) Tag(name string) string {
	s.Lock()
	defer s.Unlock()
	return s.Tags[name]
}

// TagCount returns the number of tags.
func (s *Server) TagCount() int {
	s.Lock()
	defer s.Unlock()
	return len(s.Tags)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.Lock()
	defer s.Unlock()
	path := strings.TrimPrefix(r.URL.Path, "/api/v3")
	s.Log = append(s.Log, r.Method+" "+path)
	for rule, status := range s.Fail {
		method, fragment, _ := strings.Cut(rule, " ")
		if method == r.Method && strings.Contains(path, fragment) {
			reply(w, status, map[string]string{"message": "injected failure"})
			return
		}
	}
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	if path == "/api/graphql" {
		reply(w, 200, s.graphql(in))
		return
	}
	status, out := s.route(r, path, in)
	if list, ok := out.([]obj); ok && r.Method == http.MethodGet {
		out = s.page(w, r, list)
	}
	reply(w, status, out)
}

// page returns one page of a list, and a Link header if there are more.
func (s *Server) page(w http.ResponseWriter, r *http.Request, list []obj) []obj {
	q := r.URL.Query()
	size, page := 30, 1
	if n, err := strconv.Atoi(q.Get("per_page")); err == nil {
		size = n
	}
	if n, err := strconv.Atoi(q.Get("page")); err == nil {
		page = max(n, 1)
	}
	size = min(size, s.PageSize)
	start, end := min((page-1)*size, len(list)), min(page*size, len(list))
	if end < len(list) {
		q.Set("page", strconv.Itoa(page+1))
		next := *r.URL
		next.RawQuery = q.Encode()
		w.Header().Set("Link", fmt.Sprintf(`<%s%s>; rel="next"`, s.URL, next.String()))
	}
	return list[start:end]
}

// graphql answers the one query the action makes: the edit history of comments.
func (s *Server) graphql(in obj) obj {
	vars, _ := in["variables"].(map[string]any)
	nodes := []any{}
	for _, id := range strs(vars, "ids") {
		n, _ := strconv.ParseInt(strings.TrimPrefix(id, "IC_"), 10, 64)
		c := s.findComment(n)
		if c == nil {
			nodes = append(nodes, nil)
			continue
		}
		// Here, bots don't have the suffix that they have in the REST API.
		author := obj{"login": strings.TrimSuffix(c.User, "[bot]")}
		nodes = append(nodes, obj{"id": id, "author": author, "lastEditedAt": c.LastEdited, "includesCreatedEdit": c.LastEdited != nil})
	}
	return obj{"data": obj{"nodes": nodes}}
}

func reply(w http.ResponseWriter, status int, v any) {
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type obj = map[string]any

// UserID returns the ID of a user.
func (s *Server) UserID(login string) int64 {
	if id, ok := s.UserIDs[login]; ok {
		return id
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(login)))
	return int64(h.Sum32())
}

func (s *Server) user(login string) obj {
	kind := "User"
	if strings.HasSuffix(login, "[bot]") {
		kind = "Bot"
	}
	return obj{"login": login, "id": s.UserID(login), "type": kind}
}

func missing() (int, any) { return http.StatusNotFound, obj{"message": "Not Found"} }

func str(in obj, key string) string { v, _ := in[key].(string); return v }

func strs(in obj, key string) []string {
	var out []string
	list, _ := in[key].([]any)
	for _, v := range list {
		out = append(out, v.(string))
	}
	return out
}

func (s *Server) route(r *http.Request, path string, in obj) (int, any) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 5 && parts[0] == "orgs" && parts[2] == "teams" && parts[4] == "members" {
		members, ok := s.Teams[parts[1]+"/"+parts[3]]
		if !ok {
			return missing()
		}
		out := []obj{}
		for _, m := range members {
			out = append(out, s.user(m))
		}
		return 200, out
	}
	if len(parts) == 2 && parts[0] == "users" {
		// The REST API only knows "github-actions[bot]". Without the suffix, there
		// is no such user, or it is somebody else.
		if parts[1] == "github-actions" {
			return missing()
		}
		return 200, s.user(parts[1])
	}
	if len(parts) < 3 || parts[0] != "repos" {
		return missing()
	}
	repo, rest := parts[1]+"/"+parts[2], parts[3:]
	if len(rest) == 0 {
		if _, ok := s.Files[repo]; !ok && repo != Repo {
			return missing()
		}
		return 200, obj{"full_name": repo, "default_branch": "main", "private": s.Private}
	}
	if rest[0] == "contents" {
		name := strings.Join(rest[1:], "/")
		content, ok := s.Files[repo][name]
		if !ok {
			return missing()
		}
		return 200, obj{"type": "file", "encoding": "base64", "content": base64.StdEncoding.EncodeToString([]byte(content))}
	}
	if repo != Repo {
		return missing()
	}
	switch rest[0] {
	case "issues":
		return s.issues(r, rest[1:], in)
	case "git":
		return s.git(r, rest[1:], in)
	case "actions":
		return s.actions(r, rest[1:], in)
	case "tags":
		out := []obj{}
		for _, name := range slices.Sorted(maps.Keys(s.Tags)) { // Not semver order, like GitHub
			out = append(out, obj{"name": name})
		}
		return 200, out
	case "compare":
		s.Compared = append(s.Compared, strings.Join(rest[1:], "/"))
		status := "diverged"
		if _, head, _ := strings.Cut(rest[1], "..."); head == HeadSHA {
			status = "identical"
		} else if slices.Contains(s.OnMain, head) {
			status = "behind"
		}
		return 200, obj{"commits": s.Commits, "status": status}
	case "commits":
		out := []obj{}
		for name, sha := range s.Branches {
			if len(rest) == 3 && rest[2] == "branches-where-head" && sha == rest[1] {
				out = append(out, obj{"name": name})
			}
		}
		return 200, out
	case "branches":
		if sha, ok := s.Branches[strings.Join(rest[1:], "/")]; ok {
			return 200, obj{"name": strings.Join(rest[1:], "/"), "commit": obj{"sha": sha}, "protected": s.Protected}
		}
	case "rules":
		if s.Private && s.FreePlan {
			return 403, obj{"message": "Upgrade to GitHub Pro or make this repository public to enable this feature."}
		}
		if s.RequiresPR {
			return 200, []obj{{"type": "pull_request", "ruleset_id": 1, "parameters": obj{}}}
		}
		return 200, []obj{}
	case "pulls":
		if len(rest) == 1 {
			out := []obj{}
			for _, p := range s.Pulls {
				out = append(out, p)
			}
			return 200, out
		}
		n, _ := strconv.Atoi(rest[1])
		if p, ok := s.Pulls[n]; ok {
			return 200, p
		}
	case "milestones":
		if r.Method == http.MethodPost {
			s.Milestone[str(in, "title")] = "open"
			return 201, obj{"number": len(s.Milestone), "title": in["title"]}
		}
		if r.Method == http.MethodPatch {
			for title := range s.Milestone {
				if fmt.Sprint(len(title)) == rest[1] {
					s.Milestone[title] = str(in, "state")
				}
			}
			return 200, obj{}
		}
		out := []obj{}
		for title, state := range s.Milestone {
			out = append(out, obj{"number": len(title), "title": title, "state": state})
		}
		return 200, out
	case "labels":
		return 201, obj{"name": in["name"]}
	}
	return missing()
}

func (s *Server) issue(i *Issue) obj {
	labels := []obj{}
	for _, l := range i.Labels {
		labels = append(labels, obj{"name": l})
	}
	out := obj{
		"id": int64(i.Number) + 500000, "number": i.Number, "title": i.Title, "body": i.Body, "state": i.State,
		"labels": labels, "html_url": s.URL + "/" + Repo + "/issues/" + strconv.Itoa(i.Number),
		"repository_url": s.URL + "/api/v3/repos/" + Repo, "user": s.user("github-actions[bot]"),
	}
	if i.State == "closed" {
		out["closed_by"], out["closed_at"] = s.user(i.ClosedBy), i.ClosedAt
	}
	return out
}

func (s *Server) comment(c *Comment) obj {
	return obj{"id": c.ID, "node_id": fmt.Sprintf("IC_%d", c.ID), "body": c.Body, "user": s.user(c.User), "created_at": c.Created, "updated_at": c.Updated}
}

func (s *Server) issues(r *http.Request, rest []string, in obj) (int, any) {
	if len(rest) == 0 {
		if r.Method != http.MethodPost {
			out := []obj{}
			for n, p := range s.Pulls {
				if label := r.URL.Query().Get("labels"); label != "" && p["label"] != label {
					continue
				}
				out = append(out, obj{"number": n, "pull_request": obj{"url": "x"}})
			}
			return 200, out
		}
		i := &Issue{Number: len(s.Issues) + 1, Title: str(in, "title"), Body: str(in, "body"), State: "open", Labels: strs(in, "labels"), Assignees: strs(in, "assignees")}
		s.Issues[i.Number] = i
		return 201, s.issue(i)
	}
	if rest[0] == "comments" {
		id, _ := strconv.ParseInt(rest[1], 10, 64)
		if len(rest) == 3 && rest[2] == "reactions" {
			s.Reactions[id] = append(s.Reactions[id], str(in, "content"))
			return 201, obj{"id": 1}
		}
		return missing()
	}
	n, _ := strconv.Atoi(rest[0])
	i, ok := s.Issues[n]
	if !ok {
		return missing()
	}
	if len(rest) == 1 {
		if r.Method == http.MethodPatch {
			if v, ok := in["body"]; ok {
				i.Body = v.(string)
			}
			if v, ok := in["title"]; ok {
				i.Title = v.(string)
			}
			if v := str(in, "state"); v != "" {
				i.State, i.ClosedBy, i.ClosedAt = v, "github-actions[bot]", s.tick()
			}
		}
		return 200, s.issue(i)
	}
	switch rest[1] {
	case "comments":
		if r.Method == http.MethodPost {
			return 201, s.comment(s.addComment(n, "github-actions[bot]", str(in, "body")))
		}
		out := []obj{}
		for _, c := range i.Comments {
			out = append(out, s.comment(c))
		}
		return 200, out
	case "parent":
		if p, ok := s.Issues[i.Parent]; ok {
			return 200, s.issue(p)
		}
	case "sub_issues":
		child := s.Issues[int(in["sub_issue_id"].(float64))-500000]
		child.Parent = n
		return 201, s.issue(child)
	case "labels":
		return 200, []obj{}
	case "artifacts":
		return s.artifacts(r, n, rest[2:], in)
	}
	return missing()
}

func (s *Server) artifacts(r *http.Request, issue int, rest []string, in obj) (int, any) {
	render := func(a *Artifact, withVersions bool) obj {
		// These are the fields of a real answer. Only the versions, which come
		// with a single artifact, tell if it was edited.
		body := a.Versions[len(a.Versions)-1]
		out := obj{"id": a.ID, "number": a.Number, "name": a.Name, "type": a.Type, "body": body, "body_html": "<p>rendered</p>", "description": "",
			"creator": s.user("github-actions[bot]"), "updated_by_actor": s.user("github-actions[bot]"),
			"created_at": s.clock, "updated_at": s.clock,
			"html_url": fmt.Sprintf("%s/%s/issues/%d/artifacts/%d", s.URL, Repo, issue, a.Number)}
		if withVersions {
			versions := []obj{}
			for i := len(a.Versions) - 1; i >= 0; i-- {
				versions = append(versions, obj{"version": i + 1, "name": a.Name, "body": a.Versions[i]})
			}
			out = obj{"artifact": out, "versions": versions}
		}
		return out
	}
	if len(rest) == 0 {
		if r.Method != http.MethodPost {
			return missing()
		}
		if str(in, "name") == "" {
			return 422, obj{"message": "Invalid request.\n\n\"name\" wasn't supplied."}
		}
		a := &Artifact{Number: len(s.Artifacts[issue]) + 1, ID: s.id(), Name: str(in, "name"), Type: str(in, "type"), Versions: []string{str(in, "body")}}
		s.Artifacts[issue] = append(s.Artifacts[issue], a)
		return 201, render(a, false)
	}
	for _, a := range s.Artifacts[issue] {
		if strconv.Itoa(a.Number) == rest[0] {
			return 200, render(a, true)
		}
	}
	return missing()
}

func (s *Server) git(r *http.Request, rest []string, in obj) (int, any) {
	switch {
	case rest[0] == "tags" && r.Method == http.MethodPost:
		sha := fmt.Sprintf("%040x", s.id())
		s.tagObjects[sha] = str(in, "object")
		return 201, obj{"sha": sha, "tag": in["tag"]}
	case rest[0] == "tags":
		if commit, ok := s.tagObjects[rest[1]]; ok {
			return 200, obj{"sha": rest[1], "object": obj{"type": "commit", "sha": commit}}
		}
	case rest[0] == "refs" && r.Method == http.MethodPost:
		ref, sha := str(in, "ref"), str(in, "sha")
		if name, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
			if _, exists := s.Tags[name]; exists {
				return 422, obj{"message": "Reference already exists"}
			}
			if commit, ok := s.tagObjects[sha]; ok {
				sha = commit
			}
			s.Tags[name] = sha
		} else {
			s.Branches[strings.TrimPrefix(ref, "refs/heads/")] = sha
		}
		return 201, obj{"ref": ref}
	case len(rest) > 2 && (rest[0] == "ref" || rest[0] == "refs"):
		refs := s.Branches
		if rest[1] == "tags" {
			refs = s.Tags
		}
		name := strings.Join(rest[2:], "/")
		sha, ok := refs[name]
		if !ok {
			return missing()
		}
		if r.Method == http.MethodDelete {
			delete(refs, name)
			return http.StatusNoContent, nil
		}
		return 200, obj{"ref": "refs/" + strings.Join(rest[1:], "/"), "object": obj{"type": "commit", "sha": sha}}
	}
	return missing()
}

func (s *Server) actions(r *http.Request, rest []string, in obj) (int, any) {
	if len(rest) < 2 || rest[0] != "runs" {
		return missing()
	}
	run, _ := strconv.ParseInt(rest[1], 10, 64)
	waiting := s.Waiting[run]
	if len(rest) == 2 {
		status := "in_progress"
		if len(waiting) > 0 {
			status = "waiting"
		}
		return 200, obj{"id": run, "status": status}
	}
	if rest[2] != "pending_deployments" {
		return missing()
	}
	if r.Method == http.MethodPost {
		var left []string
		for i, name := range waiting {
			if slices.Contains(in["environment_ids"].([]any), any(float64(i+1))) {
				entry := fmt.Sprintf("%d/%s", run, name)
				if str(in, "state") == "approved" {
					s.Approved = append(s.Approved, entry)
				} else {
					s.Rejected = append(s.Rejected, entry)
				}
			} else {
				left = append(left, name)
			}
		}
		s.Waiting[run] = left
		return 200, []obj{}
	}
	out := []obj{}
	for i, name := range waiting {
		out = append(out, obj{"environment": obj{"id": i + 1, "name": name}, "current_user_can_approve": true})
	}
	return 200, out
}

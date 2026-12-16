package tracker

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/l4ci/rota/internal/strutil"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/marker"
)

// Linear is the issue tracker of issues.source linear: one team of a Linear
// workspace, over the GraphQL API of a `rota connect` connection (a personal
// API key). Every call is one POST through REST; a query is retried on a 5xx,
// a mutation never is.
//
// Linear keeps no HTML comment in Markdown and an issue has no properties, so
// rota's hidden state lives in issue attachments, which carry a JSON metadata
// object: a comment rota writes with a marker is posted without its markers
// and kept whole in the attachment at linearStateURL+"comment/<comment id>",
// and the fields block that ends an issue body in the one at
// linearStateURL+"fields". Reads put both back, as Jira's properties do.
// Status changes pick the team's workflow state by type (completed,
// canceled, unstarted, started), never by name. Projects and cycles are not
// rota milestones (#586): the milestone calls fail and FindMilestone finds none.
type Linear struct {
	noMilestones
	keyClosing

	rest         *REST
	team         string
	labelEntries []labels.Entry

	mu     sync.Mutex
	me     *linearUser
	teamID string
	states []linearState
	labels map[string]linearLabel // lower-case name -> label usable by the team
	ids    map[IssueKey]string    // identifier -> issue id
}

var (
	_ IssueTracker = (*Linear)(nil)
	_ ClaimStore   = (*Linear)(nil)
	_ MergeCloser  = (*Linear)(nil)
)

// LinearAPI is the API a linear connection without a --site talks to.
const LinearAPI = "https://api.linear.app"

// linearStateURL prefixes the attachments rota keeps its state in. The
// .invalid name never resolves, so no one follows it anywhere.
const linearStateURL = "https://rota.invalid/state/"

// linearStateMax caps the body one state attachment holds. Linear's schema
// documents no limit on attachment metadata, so rota sets its own and fails
// above it rather than split a body across attachments.
const linearStateMax = 64 << 10

// linearPage is the page size of every list read; with nested lists of the
// same size a page stays far under Linear's query complexity limit.
const linearPage = 50

// newLinearTracker is NewIssueTracker for issues.source linear.
func newLinearTracker(ctx context.Context, d restDeps, s Settings) (*Linear, error) {
	missing := ""
	if s.LinearTeam == "" {
		missing = "issues.source is linear but issues.linear.team is not set (run: rota config set issues.linear.team <KEY>)"
	}
	conn, secret, wire, err := d.restConn(ctx, s, linearSpec, missing)
	if err != nil {
		return nil, err
	}
	l := NewLinear(conn, secret, s.LinearTeam)
	l.labelEntries = s.Labels
	wire(l.rest)
	return l, nil
}

// NewLinear is the adapter for team (its key, such as ENG) on connection c,
// authenticated by a personal API key. A connection with no site talks to
// LinearAPI.
func NewLinear(c connections.Connection, apiKey, team string) *Linear {
	site := strings.TrimRight(c.Site, "/")
	if site == "" {
		site = LinearAPI
	}
	l := &Linear{noMilestones: noMilestones{"linear", ": Linear projects and cycles are not rota milestones"}, team: strings.ToUpper(strings.TrimSpace(team)), ids: map[IssueKey]string{}}
	l.rest = &REST{Base: site + "/graphql", Auth: func(r *http.Request) { r.Header.Set("Authorization", apiKey) },
		Classify: func(_, _ string, status int, raw []byte) *Error {
			var out struct {
				Errors []gqlError `json:"errors"`
			}
			if json.Unmarshal(raw, &out) != nil || len(out.Errors) == 0 {
				return nil
			}
			return gqlFailure(fmt.Sprintf("HTTP %d", status), out.Errors)
		}}
	return l
}

// LinearTester is the connections.Tester of kind linear: one viewer query.
type LinearTester struct{}

func (LinearTester) Test(ctx context.Context, c connections.Connection, secret string) error {
	if err := c.Validate(); err != nil {
		return err
	}
	_, err := NewLinear(c, secret, "").viewer(ctx)
	return err
}

func (l *Linear) Provider() string { return "linear" }

// CheckAuth reads the authenticated user and the team; a bad key is
// KindUnavailable, and so is a team the key cannot see.
func (l *Linear) CheckAuth(ctx context.Context) error {
	if _, err := l.viewer(ctx); err != nil {
		return err
	}
	_, err := l.teamInfo(ctx)
	return err
}

// ---- GraphQL -----------------------------------------------------------------

type gqlError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code                   string `json:"code"`
		Type                   string `json:"type"`
		UserPresentableMessage string `json:"userPresentableMessage"`
	} `json:"extensions"`
}

// gqlFailure maps Linear's GraphQL errors to a tracker *Error by the first
// error's code or type: rate limits, authentication and missing entities get
// their kinds, anything else fails.
func gqlFailure(op string, errs []gqlError) *Error {
	e := errs[0]
	msg := "Linear " + op + ": " + e.Message
	if u := e.Extensions.UserPresentableMessage; u != "" && u != e.Message {
		msg += " (" + u + ")"
	}
	r := byGQL(e.Extensions.Code, e.Extensions.Type, e.Message)
	if r == nil {
		return failed("%s", msg)
	}
	switch r.cause {
	case causeUnauthorized:
		msg += " (check the connection's API key: rota connect test)"
	case causeForbidden:
		msg += " (check the API key's access to this team: rota connect test)"
	}
	return r.err(msg)
}

// query runs a read-only operation and decodes its data into out.
func (l *Linear) query(ctx context.Context, op, doc string, vars map[string]any, out any) error {
	return l.gql(ctx, op, "query", doc, vars, out)
}

// mutate runs a mutation; it is never resent after a 5xx.
func (l *Linear) mutate(ctx context.Context, op, doc string, vars map[string]any, out any) error {
	return l.gql(ctx, op, "mutation", doc, vars, out)
}

// gql sends one operation. kind is the single decision: it opens the document
// and picks the transport, so a mutation cannot take the retrying read path.
func (l *Linear) gql(ctx context.Context, op, kind, doc string, vars map[string]any, out any) error {
	in := map[string]any{"operationName": op, "query": kind + " " + op + doc, "variables": vars}
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []gqlError      `json:"errors"`
	}
	var err error
	if kind == "query" {
		err = l.rest.ReadPost(ctx, "", in, &resp)
	} else {
		err = l.rest.Do(ctx, http.MethodPost, "", in, &resp)
	}
	if err != nil {
		return err
	}
	if len(resp.Errors) > 0 {
		return gqlFailure(op, resp.Errors)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(resp.Data, out); err != nil {
		return failed("Linear %s: unparseable data: %v", op, err)
	}
	return nil
}

// ok fails a mutation whose payload says it did not succeed.
func succeeded(op string, success bool) error {
	if !success {
		return failed("Linear %s: the mutation did not succeed", op)
	}
	return nil
}

type pageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

func (p pageInfo) next() string {
	if p.HasNextPage {
		return p.EndCursor
	}
	return ""
}

// after is a page cursor as a GraphQL variable: null on the first page.
func after(cursor string) any {
	if cursor == "" {
		return nil
	}
	return cursor
}

// ---- viewer, team, states, labels ---------------------------------------------

type linearUser struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

func (u *linearUser) label() string {
	if u == nil {
		return ""
	}
	return strutil.FirstNonEmpty(u.DisplayName, u.Name, u.ID)
}

func (u *linearUser) id() string {
	if u == nil {
		return ""
	}
	return u.ID
}

// AuthenticatedAccountID is the id of the API key's user.
func (l *Linear) AuthenticatedAccountID(ctx context.Context) (string, error) {
	me, err := l.viewer(ctx)
	if err != nil {
		return "", err
	}
	return me.ID, nil
}

// viewer is the authenticated user, read once; a failure is retried next call.
func (l *Linear) viewer(ctx context.Context) (*linearUser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.me != nil {
		return l.me, nil
	}
	var d struct {
		Viewer linearUser `json:"viewer"`
	}
	if err := l.query(ctx, "Viewer", ` { viewer { id name displayName } }`, nil, &d); err != nil {
		return nil, err
	}
	l.me = &d.Viewer
	return l.me, nil
}

// linearState is a workflow state; Type is triage, backlog, unstarted,
// started, completed or canceled.
type linearState struct {
	ID       string  `json:"id"`
	Type     string  `json:"type"`
	Position float64 `json:"position"`
}

// teamInfo is the team's id and workflow states, read once.
func (l *Linear) teamInfo(ctx context.Context) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.teamID != "" {
		return l.teamID, nil
	}
	var d struct {
		Teams struct {
			Nodes []struct {
				ID     string `json:"id"`
				Key    string `json:"key"`
				States struct {
					Nodes []linearState `json:"nodes"`
				} `json:"states"`
			} `json:"nodes"`
		} `json:"teams"`
	}
	err := l.query(ctx, "Team", `($key: String!) { teams(filter: {key: {eq: $key}}) { nodes { id key states(first: 250) { nodes { id type position } } } } }`,
		map[string]any{"key": l.team}, &d)
	if err != nil {
		return "", err
	}
	for _, t := range d.Teams.Nodes {
		if strings.EqualFold(t.Key, l.team) {
			l.teamID, l.states = t.ID, t.States.Nodes
			return l.teamID, nil
		}
	}
	return "", Unavailable("Linear team %s is not visible to this API key (check issues.linear.team, or the key's access: rota connect test)", l.team)
}

// stateOf is the team's first state of the first type in want that it has,
// by position.
func (l *Linear) stateOf(ctx context.Context, want ...string) (string, error) {
	if _, err := l.teamInfo(ctx); err != nil {
		return "", err
	}
	l.mu.Lock()
	states := l.states
	l.mu.Unlock()
	for _, typ := range want {
		var best *linearState
		for i, s := range states {
			if s.Type == typ && (best == nil || s.Position < best.Position) {
				best = &states[i]
			}
		}
		if best != nil {
			return best.ID, nil
		}
	}
	return "", failed("Linear team %s has no workflow state of type %s", l.team, strings.Join(want, " or "))
}

type linearLabel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
	Team        *struct {
		ID string `json:"id"`
	} `json:"team"`
}

// loadLabels reads the workspace labels and the team's own; another team's
// label cannot go on this team's issues.
func (l *Linear) loadLabels(ctx context.Context) error {
	teamID, err := l.teamInfo(ctx)
	if err != nil {
		return err
	}
	got := map[string]linearLabel{}
	err = Pages(ctx, func(cursor string) (string, error) {
		var d struct {
			IssueLabels struct {
				Nodes    []linearLabel `json:"nodes"`
				PageInfo pageInfo      `json:"pageInfo"`
			} `json:"issueLabels"`
		}
		if err := l.query(ctx, "Labels", `($after: String) { issueLabels(first: 250, after: $after) { nodes { id name description color team { id } } pageInfo { hasNextPage endCursor } } }`,
			map[string]any{"after": after(cursor)}, &d); err != nil {
			return "", err
		}
		for _, lb := range d.IssueLabels.Nodes {
			if lb.Team == nil || lb.Team.ID == teamID {
				key := labelKey(linearLabelRule, lb.Name)
				// Team definitions take precedence over workspace labels with the same name.
				if prior, ok := got[key]; !ok || prior.Team == nil || lb.Team != nil {
					got[key] = lb
				}
			}
		}
		return d.IssueLabels.PageInfo.next(), nil
	})
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.labels = got
	l.mu.Unlock()
	return nil
}

// labelIDs is the ids of names; a missing label is created on the team when
// create is set, else KindNotFound. Labels are read once and again when a
// name is missing, since another writer may have made it.
func (l *Linear) labelIDs(ctx context.Context, names []string, create bool) ([]string, error) {
	names = uniq(names)
	if len(names) == 0 {
		return nil, nil
	}
	missing := func() []string {
		l.mu.Lock()
		defer l.mu.Unlock()
		var out []string
		for _, n := range names {
			if _, ok := l.labels[labelKey(linearLabelRule, n)]; !ok {
				out = append(out, n)
			}
		}
		return out
	}
	l.mu.Lock()
	loaded := l.labels != nil
	l.mu.Unlock()
	if !loaded || len(missing()) > 0 {
		if err := l.loadLabels(ctx); err != nil {
			return nil, err
		}
	}
	for _, n := range missing() {
		if !create {
			return nil, &Error{Kind: KindNotFound, Code: 1, Message: fmt.Sprintf("Linear label %q does not exist for team %s", n, l.team)}
		}
		var d struct {
			IssueLabelCreate struct {
				Success    bool        `json:"success"`
				IssueLabel linearLabel `json:"issueLabel"`
			} `json:"issueLabelCreate"`
		}
		in := map[string]any{"name": n, "teamId": l.teamID}
		if lb, ok := labelMetadata(n, l.labelEntries); ok {
			in["description"], in["color"] = lb.Description, "#"+labels.NormalizeColor(lb.Color)
		}
		if err := l.mutate(ctx, "LabelCreate", `($input: IssueLabelCreateInput!) { issueLabelCreate(input: $input) { success issueLabel { id name } } }`,
			map[string]any{"input": in}, &d); err != nil {
			return nil, err
		}
		if err := succeeded("LabelCreate", d.IssueLabelCreate.Success); err != nil {
			return nil, err
		}
		l.mu.Lock()
		l.labels[labelKey(linearLabelRule, n)] = d.IssueLabelCreate.IssueLabel
		l.mu.Unlock()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, l.labels[labelKey(linearLabelRule, n)].ID)
	}
	return out, nil
}

// ---- issues ------------------------------------------------------------------

// linearIssueFields is the selection every issue read asks for; the first
// page of attachments usually holds the fields block.
const linearIssueFields = `id identifier title description url completedAt canceledAt state { type } ` +
	`labels(first: 50) { nodes { name } pageInfo { hasNextPage endCursor } } assignee { id name displayName } ` +
	`attachments(first: 50) { nodes { id url metadata } pageInfo { hasNextPage endCursor } }`

type linearAttachment struct {
	ID       string       `json:"id"`
	URL      string       `json:"url"`
	Metadata linearState0 `json:"metadata"`
}

// linearState0 is the metadata of a state attachment: format version V
// (missing reads as 1) and the body. A version this rota does not know is
// not read, so a newer format is never misread as the body.
type linearState0 struct {
	V    int    `json:"v"`
	Body string `json:"body"`
}

// linearStateVersion is the state attachment format rota writes.
const linearStateVersion = 1

// body is the stored body; ok is false for an unknown format version.
func (m linearState0) body() (string, bool) {
	return m.Body, m.V <= linearStateVersion
}

type linearAttachments struct {
	Nodes    []linearAttachment `json:"nodes"`
	PageInfo pageInfo           `json:"pageInfo"`
}

type linearIssueLabels struct {
	Nodes []struct {
		Name string `json:"name"`
	} `json:"nodes"`
	PageInfo pageInfo `json:"pageInfo"`
}

type linearIssue struct {
	ID          string `json:"id"`
	Identifier  string `json:"identifier"`
	Title       string `json:"title"`
	Description string `json:"description"`
	URL         string `json:"url"`
	CompletedAt string `json:"completedAt"`
	CanceledAt  string `json:"canceledAt"`
	State       struct {
		Type string `json:"type"`
	} `json:"state"`
	Labels      linearIssueLabels `json:"labels"`
	Assignee    *linearUser       `json:"assignee"`
	Attachments linearAttachments `json:"attachments"`
}

func (d linearIssue) closed() bool { return d.State.Type == "completed" || d.State.Type == "canceled" }

// state is rota's attachments of the issue by URL.
func (d linearIssue) state() map[string]linearAttachment {
	out := map[string]linearAttachment{}
	for _, a := range d.Attachments.Nodes {
		if strings.HasPrefix(a.URL, linearStateURL) {
			out[a.URL] = a
		}
	}
	return out
}

func (l *Linear) norm(d linearIssue) Issue {
	body := d.Description
	if f, ok := d.state()[linearStateURL+"fields"]; ok {
		if block, known := f.Metadata.body(); known {
			body = marker.JoinFields(body, block)
		}
	}
	is := Issue{Key: IssueKey(d.Identifier), Title: d.Title, Body: body, Labels: []string{}, State: "open",
		URL: d.URL, Assignees: []string{}}
	for _, lb := range d.Labels.Nodes {
		is.Labels = append(is.Labels, lb.Name)
	}
	switch d.State.Type {
	case "completed":
		is.State, is.StateReason, is.ClosedAt = "closed", CloseCompleted, d.CompletedAt
	case "canceled":
		is.State, is.StateReason, is.ClosedAt = "closed", CloseNotPlanned, d.CanceledAt
	}
	if d.Assignee != nil {
		is.Assignees = append(is.Assignees, d.Assignee.label())
	}
	return is
}

// ident is key as Linear's issue(id:) takes it; the key is checked first, so
// a number or a stray string never reaches the API.
func (l *Linear) ident(key IssueKey) (string, error) {
	k, ok := ParseKey(string(key))
	if _, numbered := k.Number(); !ok || numbered {
		return "", &Error{Kind: KindNotFound, Code: 1, Message: "not a Linear issue identifier: " + fmt.Sprintf("%q", string(key))}
	}
	k, err := projectKey(k, l.team, "Linear")
	return string(k), err
}

// issue reads key with every label and attachment of rota's state.
func (l *Linear) issue(ctx context.Context, key IssueKey) (linearIssue, error) {
	var d struct {
		Issue *linearIssue `json:"issue"`
	}
	id, err := l.ident(key)
	if err != nil {
		return linearIssue{}, err
	}
	if err := l.query(ctx, "Issue", `($id: String!) { issue(id: $id) { `+linearIssueFields+` } }`, map[string]any{"id": id}, &d); err != nil {
		return linearIssue{}, err
	}
	if d.Issue == nil {
		return linearIssue{}, &Error{Kind: KindNotFound, Code: 1, Message: "Linear issue " + id + " not found"}
	}
	if err := l.moreLabels(ctx, d.Issue); err != nil {
		return linearIssue{}, err
	}
	if err := l.moreAttachments(ctx, d.Issue); err != nil {
		return linearIssue{}, err
	}
	l.mu.Lock()
	l.ids[IssueKey(d.Issue.Identifier)] = d.Issue.ID
	l.mu.Unlock()
	return *d.Issue, nil
}

// moreLabels reads the issue label pages after the first one.
func (l *Linear) moreLabels(ctx context.Context, d *linearIssue) error {
	cursor := d.Labels.PageInfo.next()
	if cursor == "" {
		return nil
	}
	return Pages(ctx, func(string) (string, error) {
		var p struct {
			Issue struct {
				Labels linearIssueLabels `json:"labels"`
			} `json:"issue"`
		}
		if err := l.query(ctx, "IssueLabels", `($id: String!, $after: String) { issue(id: $id) { labels(first: 50, after: $after) { nodes { name } pageInfo { hasNextPage endCursor } } } }`,
			map[string]any{"id": d.ID, "after": cursor}, &p); err != nil {
			return "", err
		}
		d.Labels.Nodes = append(d.Labels.Nodes, p.Issue.Labels.Nodes...)
		cursor = p.Issue.Labels.PageInfo.next()
		return cursor, nil
	})
}

// moreAttachments reads the attachment pages after the first one.
func (l *Linear) moreAttachments(ctx context.Context, d *linearIssue) error {
	cursor := d.Attachments.PageInfo.next()
	if cursor == "" {
		return nil
	}
	return Pages(ctx, func(string) (string, error) {
		var p struct {
			Issue struct {
				Attachments linearAttachments `json:"attachments"`
			} `json:"issue"`
		}
		if err := l.query(ctx, "Attachments", `($id: String!, $after: String) { issue(id: $id) { attachments(first: 50, after: $after) { nodes { id url metadata } pageInfo { hasNextPage endCursor } } } }`,
			map[string]any{"id": d.ID, "after": cursor}, &p); err != nil {
			return "", err
		}
		d.Attachments.Nodes = append(d.Attachments.Nodes, p.Issue.Attachments.Nodes...)
		cursor = p.Issue.Attachments.PageInfo.next()
		return cursor, nil
	})
}

// issueID is key's Linear id, read once per adapter.
func (l *Linear) issueID(ctx context.Context, key IssueKey) (string, error) {
	k, err := l.ident(key)
	if err != nil {
		return "", err
	}
	l.mu.Lock()
	id := l.ids[IssueKey(k)]
	l.mu.Unlock()
	if id != "" {
		return id, nil
	}
	d, err := l.issue(ctx, IssueKey(k))
	return d.ID, err
}

func (l *Linear) Get(ctx context.Context, key IssueKey, withComments bool) (Issue, error) {
	d, err := l.issue(ctx, key)
	if err != nil {
		return Issue{}, err
	}
	is := l.norm(d)
	if withComments {
		if is.Comments, err = l.comments(ctx, d.ID, d.state()); err != nil {
			return Issue{}, err
		}
	}
	return is, nil
}

func (l *Linear) Create(ctx context.Context, title, body string, labels []string, milestone string) (IssueKey, error) {
	if milestone != "" {
		return "", l.noMilestonesErr()
	}
	teamID, err := l.teamInfo(ctx)
	if err != nil {
		return "", err
	}
	ids, err := l.labelIDs(ctx, labels, true)
	if err != nil {
		return "", err
	}
	text, fields := fieldsProperty(body)
	if err := stateFits("fields", fields.Block); err != nil {
		return "", err
	}
	in := map[string]any{"teamId": teamID, "title": title, "description": text}
	if len(ids) > 0 {
		in["labelIds"] = ids
	}
	var d struct {
		IssueCreate struct {
			Success bool `json:"success"`
			Issue   struct {
				ID         string `json:"id"`
				Identifier string `json:"identifier"`
			} `json:"issue"`
		} `json:"issueCreate"`
	}
	if err := l.mutate(ctx, "IssueCreate", `($input: IssueCreateInput!) { issueCreate(input: $input) { success issue { id identifier } } }`,
		map[string]any{"input": in}, &d); err != nil {
		return "", err
	}
	c := d.IssueCreate
	if err := succeeded("IssueCreate", c.Success && c.Issue.ID != ""); err != nil {
		return "", err
	}
	if fields.Block != "" {
		if err := l.putState(ctx, c.Issue.ID, "fields", fields.Block); err != nil {
			if derr := l.mutate(ctx, "IssueDelete", `($id: String!) { issueDelete(id: $id) { success } }`, map[string]any{"id": c.Issue.ID}, nil); derr != nil {
				return "", failed("%v; deleting the half-made issue %s also failed (%v): delete it in Linear", err, c.Issue.Identifier, derr)
			}
			return "", err
		}
	}
	key := IssueKey(c.Issue.Identifier)
	l.mu.Lock()
	l.ids[key] = c.Issue.ID
	l.mu.Unlock()
	return key, nil
}

func (l *Linear) Edit(ctx context.Context, key IssueKey, e IssueEdit) error {
	if e.Milestone != "" {
		return l.noMilestonesErr()
	}
	id, err := l.issueID(ctx, key)
	if err != nil {
		return err
	}
	in := map[string]any{}
	if e.Title != nil {
		in["title"] = *e.Title
	}
	var fields fieldsProp
	if e.Body != nil {
		var text string
		text, fields = fieldsProperty(*e.Body)
		in["description"] = text
		if err := stateFits("fields", fields.Block); err != nil {
			return err
		}
	}
	add, err := l.labelIDs(ctx, e.AddLabels, !e.NoCreateLabels)
	if err != nil {
		return err
	}
	if len(add) > 0 {
		in["addedLabelIds"] = add
	}
	drop, err := l.knownLabelIDs(ctx, e.RemoveLabels)
	if err != nil {
		return err
	}
	if len(drop) > 0 {
		in["removedLabelIds"] = drop
	}
	if len(in) > 0 {
		if err := l.update(ctx, id, in); err != nil {
			return err
		}
	}
	if e.Body == nil {
		return nil
	}
	if fields.Block == "" {
		return l.dropState(ctx, key, "fields")
	}
	return l.putState(ctx, id, "fields", fields.Block)
}

// knownLabelIDs is the ids of the names that exist; removing a label no one
// made changes nothing. Any other failure to read the labels is returned,
// never taken for "nothing to remove".
func (l *Linear) knownLabelIDs(ctx context.Context, names []string) ([]string, error) {
	ids, err := l.labelIDs(ctx, names, false)
	if !IsKind(err, KindNotFound) {
		return ids, err
	}
	// labelIDs refreshed the whole list before reporting a missing name.
	// Keep the known names from that snapshot, skipping all absent names.
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, n := range uniq(names) {
		if lb, ok := l.labels[labelKey(linearLabelRule, n)]; ok {
			out = append(out, lb.ID)
		}
	}
	return out, nil
}

func (l *Linear) update(ctx context.Context, id string, in map[string]any) error {
	var d struct {
		IssueUpdate struct {
			Success bool `json:"success"`
		} `json:"issueUpdate"`
	}
	if err := l.mutate(ctx, "IssueUpdate", `($id: String!, $input: IssueUpdateInput!) { issueUpdate(id: $id, input: $input) { success } }`,
		map[string]any{"id": id, "input": in}, &d); err != nil {
		return err
	}
	return succeeded("IssueUpdate", d.IssueUpdate.Success)
}

// EnsureLabels creates the missing labels on the team when autoCreate is set;
// without it a missing label is KindNotFound.
func (l *Linear) EnsureLabels(ctx context.Context, names []string, autoCreate bool) error {
	_, err := l.labelIDs(ctx, names, autoCreate)
	return err
}

func (l *Linear) AddLabels(ctx context.Context, key IssueKey, labels []string, autoCreate bool) error {
	return editLabels(ctx, l.Edit, key, IssueEdit{AddLabels: labels, NoCreateLabels: !autoCreate})
}

func (l *Linear) RemoveLabels(ctx context.Context, key IssueKey, labels []string) error {
	return editLabels(ctx, l.Edit, key, IssueEdit{RemoveLabels: labels})
}

// filter is the IssueFilter of f on the team.
func (l *Linear) filter(f ListFilter) map[string]any {
	closed := []string{"completed", "canceled"}
	flt := map[string]any{"team": map[string]any{"key": map[string]any{"eq": l.team}}}
	switch f.State {
	case "", "open":
		flt["state"] = map[string]any{"type": map[string]any{"nin": closed}}
	case "closed":
		flt["state"] = map[string]any{"type": map[string]any{"in": closed}}
	}
	var and []any
	for _, lb := range uniq(f.Labels) {
		and = append(and, map[string]any{"labels": map[string]any{"some": map[string]any{"name": map[string]any{"eqIgnoreCase": lb}}}})
	}
	if len(and) > 0 {
		flt["and"] = and
	}
	return flt
}

// List reads every page of the team's issues and orders them by number like
// Jira's keys, so the result never depends on the order Linear pages in.
func (l *Linear) List(ctx context.Context, f ListFilter) ([]Issue, error) {
	if f.Milestone != "" {
		return nil, l.noMilestonesErr()
	}
	var got []linearIssue
	err := Pages(ctx, func(cursor string) (string, error) {
		var d struct {
			Issues struct {
				Nodes    []linearIssue `json:"nodes"`
				PageInfo pageInfo      `json:"pageInfo"`
			} `json:"issues"`
		}
		if err := l.query(ctx, "Issues", `($filter: IssueFilter, $after: String) { issues(filter: $filter, first: 50, after: $after) { nodes { `+linearIssueFields+` } pageInfo { hasNextPage endCursor } } }`,
			map[string]any{"filter": l.filter(f), "after": after(cursor)}, &d); err != nil {
			return "", err
		}
		got = append(got, d.Issues.Nodes...)
		return d.Issues.PageInfo.next(), nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]Issue, 0, len(got))
	for i := range got {
		if err := l.moreLabels(ctx, &got[i]); err != nil {
			return nil, err
		}
		if err := l.moreAttachments(ctx, &got[i]); err != nil {
			return nil, err
		}
		out = append(out, l.norm(got[i]))
	}
	slices.SortStableFunc(out, func(a, b Issue) int { return CompareKeys(a.Key, b.Key) })
	return out, nil
}

// ---- status ------------------------------------------------------------------

// moveTo puts the issue in the team's state of the first type in want; an
// issue already in a state of any of them is left alone.
func (l *Linear) moveTo(ctx context.Context, d linearIssue, want ...string) error {
	if slices.Contains(want, d.State.Type) {
		return nil
	}
	state, err := l.stateOf(ctx, want...)
	if err != nil {
		return err
	}
	return l.update(ctx, d.ID, map[string]any{"stateId": state})
}

// Close posts comment, then moves the issue to a completed state, or a
// canceled one for not_planned (the Adapter.Close order: state last).
func (l *Linear) Close(ctx context.Context, key IssueKey, reason, comment string) error {
	d, err := l.issue(ctx, key)
	if err != nil {
		return err
	}
	want := CloseCompleted
	if reason == CloseNotPlanned {
		want = "canceled"
	}
	if comment != "" {
		if _, err := l.AddComment(ctx, key, comment); err != nil {
			return err
		}
	}
	return l.moveTo(ctx, d, want)
}

// CloseAfterMerge closes the issue a merged PR names: rota relies on no
// Linear integration to do it.
func (l *Linear) CloseAfterMerge(ctx context.Context, key IssueKey, pr string) error {
	return closeAfterMerge(ctx, key, pr, l.Close, func() (bool, error) {
		d, err := l.issue(ctx, key)
		return d.closed(), err
	})
}

// Reopen moves a closed issue to an unstarted state, else a started one.
func (l *Linear) Reopen(ctx context.Context, key IssueKey) error {
	d, err := l.issue(ctx, key)
	if err != nil || !d.closed() {
		return err
	}
	return l.moveTo(ctx, d, "unstarted", "started")
}

// AssignSelf makes the authenticated user the assignee; Linear has one.
func (l *Linear) AssignSelf(ctx context.Context, key IssueKey) error {
	me, err := l.viewer(ctx)
	if err != nil {
		return err
	}
	id, err := l.issueID(ctx, key)
	if err != nil {
		return err
	}
	return l.update(ctx, id, map[string]any{"assigneeId": me.ID})
}

// ---- comments ----------------------------------------------------------------

type linearComment struct {
	ID        string      `json:"id"`
	Body      string      `json:"body"`
	CreatedAt string      `json:"createdAt"`
	User      *linearUser `json:"user"`
}

func (l *Linear) Comments(ctx context.Context, key IssueKey) ([]Comment, error) {
	d, err := l.issue(ctx, key)
	if err != nil {
		return nil, err
	}
	return l.comments(ctx, d.ID, d.state())
}

// comments pages the issue's comments, each rota comment with the body its
// attachment holds, oldest first by the server's time, then id.
func (l *Linear) comments(ctx context.Context, issueID string, state map[string]linearAttachment) ([]Comment, error) {
	out := []Comment{}
	store := markedComments{stored: func(id string) (string, bool) {
		if a, ok := state[linearStateURL+"comment/"+id]; ok {
			return a.Metadata.body()
		}
		return "", false
	}}
	err := Pages(ctx, func(cursor string) (string, error) {
		var d struct {
			Issue struct {
				Comments struct {
					Nodes    []linearComment `json:"nodes"`
					PageInfo pageInfo        `json:"pageInfo"`
				} `json:"comments"`
			} `json:"issue"`
		}
		if err := l.query(ctx, "Comments", `($id: String!, $after: String) { issue(id: $id) { comments(first: 50, after: $after) { nodes { id body createdAt user { id name displayName } } pageInfo { hasNextPage endCursor } } } }`,
			map[string]any{"id": issueID, "after": after(cursor)}, &d); err != nil {
			return "", err
		}
		for _, c := range d.Issue.Comments.Nodes {
			out = append(out, Comment{ID: c.ID, Body: store.Body(c.ID, c.Body), Author: c.User.label(), AuthorID: c.User.id(), CreatedAt: parseTime(c.CreatedAt)})
		}
		return d.Issue.Comments.PageInfo.next(), nil
	})
	slices.SortStableFunc(out, func(a, b Comment) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out, err
}

// marked is Linear's storage for the markedComments rule: the full body of a
// rota comment lives in an attachment on the issue.
func (l *Linear) marked(key IssueKey, issueID string) markedComments {
	return markedComments{
		read: func(ctx context.Context, id string) (string, error) {
			comments, err := l.comments(ctx, issueID, nil)
			if err != nil {
				return "", err
			}
			c, err := issueComment(comments, id, "Linear")
			return c.Body, err
		},
		post: func(ctx context.Context, shown string) (string, error) {
			var d struct {
				CommentCreate struct {
					Success bool          `json:"success"`
					Comment linearComment `json:"comment"`
				} `json:"commentCreate"`
			}
			if err := l.mutate(ctx, "CommentCreate", `($input: CommentCreateInput!) { commentCreate(input: $input) { success comment { id } } }`,
				map[string]any{"input": map[string]any{"issueId": issueID, "body": shown}}, &d); err != nil {
				return "", err
			}
			id := d.CommentCreate.Comment.ID
			if err := succeeded("CommentCreate", d.CommentCreate.Success && id != ""); err != nil {
				return "", err
			}
			return id, nil
		},
		edit: func(ctx context.Context, id, shown string) error {
			var d struct {
				CommentUpdate struct {
					Success bool `json:"success"`
				} `json:"commentUpdate"`
			}
			if err := l.mutate(ctx, "CommentUpdate", `($id: String!, $input: CommentUpdateInput!) { commentUpdate(id: $id, input: $input) { success } }`,
				map[string]any{"id": id, "input": map[string]any{"body": shown}}, &d); err != nil {
				return err
			}
			return succeeded("CommentUpdate", d.CommentUpdate.Success)
		},
		remove: l.deleteComment,
		put: func(ctx context.Context, id, body string, _ bool) error {
			return l.putState(ctx, issueID, "comment/"+id, body)
		},
		drop: func(ctx context.Context, id string) error {
			return l.dropState(ctx, key, "comment/"+id)
		},
		fits: stateFits,
		rollbackFailed: func(id string, putErr, removeErr error) error {
			return failed("%v; deleting the half-made comment %s on %s also failed (%v): delete it in Linear", putErr, id, key.Ref(), removeErr)
		},
	}
}

// AddComment posts body; a body with a rota marker is posted without it and
// kept whole in its comment's attachment. An attachment that cannot be
// written takes the comment back down, so no half-written state is left.
func (l *Linear) AddComment(ctx context.Context, key IssueKey, body string) (string, error) {
	issueID, err := l.issueID(ctx, key)
	if err != nil {
		return "", err
	}
	return l.marked(key, issueID).Add(ctx, body)
}

func (l *Linear) EditComment(ctx context.Context, key IssueKey, commentID, body string) error {
	issueID, err := l.issueID(ctx, key)
	if err != nil {
		return err
	}
	return l.marked(key, issueID).Edit(ctx, commentID, body)
}

func (l *Linear) DeleteComment(ctx context.Context, key IssueKey, commentID string) error {
	issueID, err := l.issueID(ctx, key)
	if err != nil {
		return err
	}
	if _, err := l.marked(key, issueID).read(ctx, commentID); err != nil {
		return err
	}
	if err := l.deleteComment(ctx, commentID); err != nil {
		return err
	}
	return l.dropState(ctx, key, "comment/"+commentID)
}

func (l *Linear) deleteComment(ctx context.Context, id string) error {
	var d struct {
		CommentDelete struct {
			Success bool `json:"success"`
		} `json:"commentDelete"`
	}
	if err := l.mutate(ctx, "CommentDelete", `($id: String!) { commentDelete(id: $id) { success } }`, map[string]any{"id": id}, &d); err != nil {
		return err
	}
	return succeeded("CommentDelete", d.CommentDelete.Success)
}

// CommentURL is the comment's own link, as Linear reports it.
func (l *Linear) CommentURL(ctx context.Context, key IssueKey, commentID string) (string, error) {
	if _, err := l.ident(key); err != nil {
		return "", err
	}
	var d struct {
		Comment *struct {
			URL string `json:"url"`
		} `json:"comment"`
	}
	if err := l.query(ctx, "CommentURL", `($id: String!) { comment(id: $id) { url } }`, map[string]any{"id": commentID}, &d); err != nil {
		return "", err
	}
	if d.Comment == nil {
		return "", &Error{Kind: KindNotFound, Code: 1, Message: "Linear comment " + commentID + " not found"}
	}
	return d.Comment.URL, nil
}

// stateFits refuses a state body over linearStateMax. Writers check it before
// their first write, so an oversized body leaves nothing behind.
func stateFits(name, body string) error {
	if len(body) > linearStateMax {
		return failed("rota state for %s is %d bytes, over the %d a Linear attachment takes here (Linear documents no metadata limit, so rota caps it): shorten the note or fields block", name, len(body), linearStateMax)
	}
	return nil
}

// putState writes body into the issue's state attachment of name (fields, or
// comment/<id>): attachmentCreate replaces an attachment with the same URL on
// the same issue.
func (l *Linear) putState(ctx context.Context, issueID, name, body string) error {
	if err := stateFits(name, body); err != nil {
		return err
	}
	var d struct {
		AttachmentCreate struct {
			Success bool `json:"success"`
		} `json:"attachmentCreate"`
	}
	in := map[string]any{"issueId": issueID, "url": linearStateURL + name, "title": "rota state",
		"subtitle": "Kept by rota; do not edit or remove.", "metadata": map[string]any{"v": linearStateVersion, "body": body}}
	if err := l.mutate(ctx, "AttachmentCreate", `($input: AttachmentCreateInput!) { attachmentCreate(input: $input) { success } }`,
		map[string]any{"input": in}, &d); err != nil {
		return err
	}
	return succeeded("AttachmentCreate", d.AttachmentCreate.Success)
}

// dropState deletes the issue's state attachment of name; none is a no-op.
func (l *Linear) dropState(ctx context.Context, key IssueKey, name string) error {
	d, err := l.issue(ctx, key)
	if err != nil {
		return err
	}
	a, found := d.state()[linearStateURL+name]
	if !found {
		return nil
	}
	var out struct {
		AttachmentDelete struct {
			Success bool `json:"success"`
		} `json:"attachmentDelete"`
	}
	if err := l.mutate(ctx, "AttachmentDelete", `($id: String!) { attachmentDelete(id: $id) { success } }`, map[string]any{"id": a.ID}, &out); err != nil {
		if IsKind(err, KindNotFound) {
			return nil
		}
		return err
	}
	return succeeded("AttachmentDelete", out.AttachmentDelete.Success)
}

// ---- claims (plain comments) ------------------------------------------------------

// claimStore is the shared claim-comment rule over Linear's comments.
func (l *Linear) claimStore() claimComments {
	return claimComments{
		list: l.Comments,
		add: func(ctx context.Context, key IssueKey, body string) error {
			_, err := l.AddComment(ctx, key, body)
			return err
		},
		delete: func(ctx context.Context, _ IssueKey, commentID string) error { return l.deleteComment(ctx, commentID) },
	}
}

// Claims lists the claim ids on key, earliest first, each once.
func (l *Linear) Claims(ctx context.Context, key IssueKey) ([]string, error) {
	return l.claimStore().Claims(ctx, key)
}

// PutClaim posts id's plain claim comment; the earliest one of an id holds
// its place.
func (l *Linear) PutClaim(ctx context.Context, key IssueKey, id string) error {
	return l.claimStore().PutClaim(ctx, key, id)
}

// DropClaim records the release and deletes every claim comment of id; none is a no-op.
func (l *Linear) DropClaim(ctx context.Context, key IssueKey, id string, byHand bool) error {
	return l.claimStore().DropClaim(ctx, key, id, byHand)
}

// ClaimState returns claim times and history from the shared comment store.
func (l *Linear) ClaimState(ctx context.Context, key IssueKey) (ClaimState, error) {
	return l.claimStore().ClaimState(ctx, key)
}

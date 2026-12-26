package app

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/prospecting"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/internal/tracing"
)

// apiRoutes holds the one route the spec doesn't: MCP, a protocol of its own.
func (a *App) apiRoutes(mux *http.ServeMux) {
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return a.MCPServer(reqOf(r))
	}, nil)
	// The SDK ties each session to this id, so one key can't drive another key's session,
	// and a key whose scopes change can't keep a session holding the old scopes' tools.
	sameKey := auth.RequireBearerToken(func(_ context.Context, _ string, r *http.Request) (*auth.TokenInfo, error) {
		k := reqOf(r).Key
		return &auth.TokenInfo{UserID: strconv.FormatInt(k.ID, 10) + " " + k.Scopes}, nil
	}, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})
	mux.Handle("/o/{org}/mcp", a.agent("", streaming(sameKey(mcpHandler))))
}

type ok struct {
	OK bool `json:"ok"`
}

type tasksOut struct {
	Tasks      []research.TaskBrief `json:"tasks"`
	NextCursor string               `json:"next_cursor,omitempty" jsonschema:"set when there are more open tasks than are listed: pass it as cursor for the rest"`
}

type taskRef struct {
	ID int64 `json:"id" jsonschema:"the task's number"`
	paging.Page
}

type factAdded struct {
	OK      bool `json:"ok"`
	Existed bool `json:"existed" jsonschema:"true if the company already had this fact from this page"`
}

type builtMCP struct {
	scopes string
	*mcp.Server
}

// mcpServer is built once per API key, with only the tools its scopes allow. The
// key is checked again on every request, so revoking it cuts off its sessions, and
// a session answers only to the key that opened it.
func (a *App) MCPServer(q *request.Req) *mcp.Server {
	a.mu.Lock()
	defer a.mu.Unlock()
	if b, found := a.mcp[q.Key.ID]; found && b.scopes == q.Key.Scopes {
		return b.Server
	}
	org, actor, k := q.Org, q.Agent(), q.Key
	// Each session holds its own claims, so two clients sharing a key take different requests.
	sessionOf := func(r *mcp.CallToolRequest) store.Actor {
		who := actor
		if r != nil && r.Session != nil {
			who.Session = r.Session.ID()
		}
		return who
	}
	// Settings saved while a session is open (waits, the never-contact list) apply to its next call.
	current := func(ctx context.Context) (*store.Org, error) { return a.s.OrgByID(ctx, org.ID) }
	s := mcp.NewServer(&mcp.Implementation{Name: "prospector", Title: "Prospector: " + org.Name, Version: "1"},
		&mcp.ServerOptions{Instructions: agents.Instructions(org, k)})
	s.AddReceivingMiddleware(a.seatStandingCalls(org.ID), a.traceCalls)
	if k.Has("read") {
		addTool(s, &mcp.Tool{Name: "guidance", Description: "How to research and draft for this organisation: the same text as the server instructions. Read it first if your client doesn't show those."},
			func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, *GuidanceOut, error) {
				return nil, &GuidanceOut{Guidance: agents.Instructions(org, k)}, nil
			})
		addTool(s, &mcp.Tool{Name: "search", Description: "Find companies and contacts by name, domain, email or notes, a page at a time. Each company says which agent last changed it."},
			func(ctx context.Context, req *mcp.CallToolRequest, in SearchIn) (*mcp.CallToolResult, SearchOut, error) {
				hits, next, err := a.s.AgentSearch(ctx, org.ID, sessionOf(req), in.Query, in.Page)
				return nil, SearchOut{hits, next}, err
			})
		addTool(s, &mcp.Tool{Name: "get_company", Description: "A company's details, facts with sources, people, and its history: what people and agents did here, newest first. Read the history before researching, so you don't redo work or suggest what a person rejected."},
			func(ctx context.Context, req *mcp.CallToolRequest, in struct {
				Company string `json:"company" jsonschema:"company id or exact name"`
				paging.Page
			}) (*mcp.CallToolResult, *research.CompanyDetail, error) {
				c, err := a.s.AgentCompany(ctx, org.ID, sessionOf(req), in.Company, in.Page)
				return nil, c, err
			})
		addTool(s, &mcp.Tool{Name: "list_due", Description: "What is due on Today, and whether its text is written yet, a page at a time."},
			func(ctx context.Context, req *mcp.CallToolRequest, in paging.Page) (*mcp.CallToolResult, *research.DueOut, error) {
				o, err := current(ctx)
				if err != nil {
					return nil, nil, err
				}
				due, err := a.s.AgentDue(ctx, o, in)
				return nil, due, err
			})
		addTool(s, &mcp.Tool{Name: "list_tasks", Description: "The open tasks people have written for agents, newest first and a page at a time: what each asks for, what is still unfinished, and whether another agent is on it now."},
			func(ctx context.Context, req *mcp.CallToolRequest, in paging.Page) (*mcp.CallToolResult, tasksOut, error) {
				tasks, next, err := a.s.AgentTasks(ctx, org.ID, sessionOf(req), in)
				return nil, tasksOut{tasks, next}, err
			})
		addTool(s, &mcp.Tool{Name: "get_task", Description: "Everything needed to carry a task on: the brief in the person's words, what has been asked since, the companies and people already found, and the notes other agents left. Read it before working a task; people see that you picked it up. With a key that can add research, it also keeps an open request for you (claimed_request): work that one. If other agents hold every open request, leave the task to them."},
			func(ctx context.Context, req *mcp.CallToolRequest, in taskRef) (*mcp.CallToolResult, *research.TaskOut, error) {
				out, err := a.s.AgentTask(ctx, org.ID, sessionOf(req), in.ID, in.Page)
				return nil, out, err
			})
		s.AddPrompt(&mcp.Prompt{Name: "work_task", Description: "Start on a task a person wrote in Prospector.",
			Arguments: []*mcp.PromptArgument{{Name: "id", Description: "the task's number, from its page or list_tasks", Required: true}}},
			func(ctx context.Context, r *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				id, _ := strconv.ParseInt(strings.TrimSpace(r.Params.Arguments["id"]), 10, 64)
				t, err := a.s.Task(ctx, org.ID, id, time.Now())
				if err != nil {
					_, text := telling("prompt work_task", err, statusOf(err))
					return nil, errors.New(text.Error())
				}
				return &mcp.GetPromptResult{Description: t.Title, Messages: []*mcp.PromptMessage{
					{Role: "user", Content: &mcp.TextContent{Text: research.TaskPrompt(org, t.Task)}}}}, nil
			})
	}
	if k.Has("research:write") {
		addTool(s, &mcp.Tool{Name: "task_note", Description: "Leave a short working note on a task or a company for whoever comes next: what you skipped and why, where you found nothing, or what you would do next. Not a fact, and not for naming people."},
			func(ctx context.Context, req *mcp.CallToolRequest, in research.NoteIn) (*mcp.CallToolResult, ok, error) {
				_, err := a.s.AgentNote(ctx, org.ID, sessionOf(req), in)
				return nil, ok{err == nil}, err
			})
		addTool(s, &mcp.Tool{Name: "finish_request", Description: "Say that an open request on a task is done. A person can reopen it."},
			func(ctx context.Context, req *mcp.CallToolRequest, in research.FinishIn) (*mcp.CallToolResult, ok, error) {
				err := a.s.AgentFinish(ctx, org.ID, sessionOf(req), in)
				return nil, ok{err == nil}, err
			})
		addTool(s, &mcp.Tool{Name: "add_company", Description: "Add a company to Research for a person to review, with facts and their sources. If its name or domain is already known, the facts it lacks are added to that company."},
			func(ctx context.Context, req *mcp.CallToolRequest, in research.AddCompanyIn) (*mcp.CallToolResult, *research.AddCompanyOut, error) {
				out, err := a.s.AgentAddCompany(ctx, org.ID, sessionOf(req), in)
				return nil, out, err
			})
		addTool(s, &mcp.Tool{Name: "add_fact", Description: "Add one fact about a company, with the page that shows it. A fact the company already has from that page isn't added twice."},
			func(ctx context.Context, req *mcp.CallToolRequest, in research.AddFactIn) (*mcp.CallToolResult, factAdded, error) {
				out, err := a.s.AgentAddFact(ctx, org.ID, sessionOf(req), in)
				return nil, factAdded{OK: err == nil, Existed: err == nil && out.Existed}, err
			})
		addTool(s, &mcp.Tool{Name: "add_role", Description: "Add a role open at a company, such as a contract, for a task whose offering has roles. Add the company first. A person pursues or junks each role; one junked before is refused with why, so don't add it again."},
			func(ctx context.Context, req *mcp.CallToolRequest, in research.AddRoleIn) (*mcp.CallToolResult, *research.AddRoleOut, error) {
				out, err := a.s.AgentAddRole(ctx, org.ID, sessionOf(req), in)
				return nil, out, err
			})
		addTool(s, &mcp.Tool{Name: "add_contact", Description: "Suggest a person at a company. They wait in Research until a person picks them. Someone already at the company comes back as existed: an email, phone or profile you send that they lack isn't filled in, it waits for a person to accept and is listed in suggested. Never scrape LinkedIn; use links found by search."},
			func(ctx context.Context, req *mcp.CallToolRequest, in prospecting.AddContactIn) (*mcp.CallToolResult, *research.AddContactOut, error) {
				o, err := current(ctx)
				if err != nil {
					return nil, nil, err
				}
				out, err := a.s.AgentAddContact(ctx, o, sessionOf(req), in)
				return nil, out, err
			})
	}
	if k.Has("enrich:spend") {
		addTool(s, &mcp.Tool{Name: "enrich_contact", Description: "Ask the organisation's paid data vendors for an email, phone or profile someone already here lacks. It costs the organisation money, so call it only after your own research found nothing. What is found waits for a person to accept, like a detail you suggest."},
			func(ctx context.Context, req *mcp.CallToolRequest, in research.EnrichIn) (*mcp.CallToolResult, *research.EnrichOut, error) {
				o, err := current(ctx)
				if err != nil {
					return nil, nil, err
				}
				results, err := a.enrichment.Enrich(ctx, o, sessionOf(req), in)
				return nil, &research.EnrichOut{Results: results}, err
			})
	}
	if k.Has("drafts:write") {
		addTool(s, &mcp.Tool{Name: "draft_message", Description: "Write the LinkedIn note (300 characters at most), LinkedIn message, email or follow-up for a contact. It shows as written by an agent; a person edits and sends it. Text a person has edited, or that has already gone out, is refused."},
			func(ctx context.Context, req *mcp.CallToolRequest, in research.DraftIn) (*mcp.CallToolResult, ok, error) {
				err := a.s.AgentDraft(ctx, org.ID, sessionOf(req), in)
				return nil, ok{err == nil}, err
			})
	}
	if k.Has("outcomes:write") {
		addTool(s, &mcp.Tool{Name: "mark", Description: "Record an outcome for a contact in outreach: LinkedIn request sent, accepted, email or follow-up sent, called, replied, declined or on hold. It shows as yours, with your note."},
			func(ctx context.Context, req *mcp.CallToolRequest, in research.MarkIn) (*mcp.CallToolResult, ok, error) {
				err := a.s.AgentMark(ctx, org.ID, sessionOf(req), in)
				return nil, ok{err == nil}, err
			})
	}
	if a.mcp == nil {
		a.mcp = map[int64]builtMCP{}
	}
	a.mcp[k.ID] = builtMCP{k.Scopes, s}
	return s
}

// DropMCPServers makes new sessions pick up changed settings; open sessions keep
// the instructions they were given when they connected.
func (a *App) DropMCPServers() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mcp = nil
}

type SearchIn struct {
	Query string `json:"query" jsonschema:"words in a company, person, email or notes"`
	paging.Page
}

// SearchOut is what a search answers with.
type SearchOut struct {
	Hits       []research.SearchHit `json:"hits"`
	NextCursor string               `json:"next_cursor,omitempty" jsonschema:"set when more matched than are listed: pass it as cursor for the rest before concluding a company or person isn't here"`
}

type GuidanceOut struct {
	Guidance string `json:"guidance"`
}

// traceCalls gives each call on an MCP session a span of its own, named by its method
// and, for a tool, the tool.
func (a *App) traceCalls(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		name := method
		if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok {
			name += " " + p.Name
			// A tool that changes something finishes once begun, as a request that does
			// (finishedOnceBegun), whatever becomes of its session.
			ctx = context.WithoutCancel(ctx)
		}
		ctx, span := tracing.Call(ctx, a.tracer, name)
		defer span.End()
		return next(ctx, method, req)
	}
}

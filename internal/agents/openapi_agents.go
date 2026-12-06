package agents

import (
	"context"

	"github.com/shutthegoatup/prospector/api"
	"github.com/shutthegoatup/prospector/internal/paging"
	"github.com/shutthegoatup/prospector/internal/request"
	"github.com/shutthegoatup/prospector/internal/research"
	"github.com/shutthegoatup/prospector/internal/say"
	"github.com/shutthegoatup/prospector/internal/slicesx"
	"github.com/shutthegoatup/prospector/internal/store"
)

// AgentsAPI is the operations on an organisation's agents and their runs.
type AgentsAPI struct {
	Runner *Runner
}

// agentOut is an agent with its card worked out as the Agents page shows it; all is
// every agent of the organisation, the ones it could fall back to among them.
func agentOut(c store.Agent, all []store.Agent, lang string) api.Agent {
	v := agentView(c, all)
	st := v.State()
	tools := []api.Tool{}
	for _, t := range c.ToolList() {
		tools = append(tools, api.Tool{Name: t.Name, Description: t.Description})
	}
	return api.Agent{Id: c.ID, Name: c.Name, Kind: api.AgentKind(c.Kind), BaseUrl: c.BaseURL, Model: c.Model, ToolsUrl: c.ToolsURL, SearchUrl: c.SearchURL,
		Models: slicesx.NonNil(c.ModelList()), Tools: tools, AllowedTools: slicesx.NonNil(c.AllowedTools()), Fallback: c.FallbackID, FallbackMinutes: c.FallbackMinutes,
		ThinkingOff: c.ThinkingOff, Problem: c.Problem, CheckedAt: c.CheckedAt, HasKey: c.APIKey != "", Ready: c.Ready(), UpdatedBy: c.UpdatedBy, UpdatedAt: c.UpdatedAt,
		State: api.AgentState{Rail: api.AgentStateRail(st.Rail), Line: st.Line.In(lang), Todo: st.Todo.In(lang)}, Searches: c.Searches(), SearchText: v.SearchText().In(lang),
		ToolsText: v.ToolsText().In(lang), FallbackText: v.FallbackText().In(lang)}
}

// oneAgentOut is agentOut for an agent read on its own.
func (s AgentsAPI) oneAgentOut(ctx context.Context, org int64, c store.Agent) (api.Agent, error) {
	all, err := s.Runner.Store.Agents(ctx, org)
	return agentOut(c, all, request.LanguageFrom(ctx)), err
}

func settingsIn(id int64, b *api.AgentSettings) (AgentSettingsIn, error) {
	if b == nil {
		return AgentSettingsIn{}, say.New("send the agent's settings")
	}
	return AgentSettingsIn{ID: id, Name: b.Name, Kind: b.Kind, BaseURL: b.BaseUrl, APIKey: b.ApiKey, Model: b.Model, ToolsURL: b.ToolsUrl, SearchURL: b.SearchUrl,
		Tools: slicesx.NonNil(b.Tools), Fallback: b.Fallback, FallbackMinutes: b.FallbackMinutes, ThinkingOff: b.ThinkingOff}, nil
}

// savedMessage says how a save went, for a person.
func savedMessage(c *store.Agent) string {
	switch {
	case c.Problem != "":
		return c.Name + " saved, but " + c.Problem
	case !c.Ready():
		return c.Name + " saved. Pick a model to finish."
	}
	return c.Name + " saved."
}

func (s AgentsAPI) ListAgents(ctx context.Context, in api.ListAgentsRequestObject) (api.ListAgentsResponseObject, error) {
	all, err := s.Runner.Store.Agents(ctx, request.ReqFrom(ctx).Org.ID)
	if err != nil {
		return nil, err
	}
	list, next, err := paging.ListPage(all, in.Params.Limit, in.Params.Cursor)
	if err != nil {
		return nil, err
	}
	out := api.ListAgents200JSONResponse{Headers: api.ListAgents200ResponseHeaders{Link: request.NextLink(ctx, next)}}
	out.Body.Items, out.Body.NextCursor = []api.Agent{}, next
	for _, c := range list {
		out.Body.Items = append(out.Body.Items, agentOut(c, all, request.LanguageFrom(ctx)))
	}
	return out, nil
}

func (s AgentsAPI) GetAgent(ctx context.Context, in api.GetAgentRequestObject) (api.GetAgentResponseObject, error) {
	org := request.ReqFrom(ctx).Org.ID
	c, err := s.Runner.Store.AgentByID(ctx, org, in.Id)
	if err != nil {
		return nil, err
	}
	out, err := s.oneAgentOut(ctx, org, *c)
	return api.GetAgent200JSONResponse(out), err
}

func (s AgentsAPI) CreateAgent(ctx context.Context, in api.CreateAgentRequestObject) (api.CreateAgentResponseObject, error) {
	settings, err := settingsIn(0, in.Body)
	if err != nil {
		return nil, err
	}
	q := request.ReqFrom(ctx)
	c, err := s.Runner.SaveAgent(ctx, q.Org.ID, settings, q.Actor())
	if err != nil {
		return nil, err
	}
	out, err := s.oneAgentOut(ctx, q.Org.ID, *c)
	return api.CreateAgent201JSONResponse{Agent: out, Message: savedMessage(c)}, err
}

func (s AgentsAPI) UpdateAgent(ctx context.Context, in api.UpdateAgentRequestObject) (api.UpdateAgentResponseObject, error) {
	settings, err := settingsIn(in.Id, in.Body)
	if err != nil {
		return nil, err
	}
	q := request.ReqFrom(ctx)
	c, err := s.Runner.SaveAgent(ctx, q.Org.ID, settings, q.Actor())
	if err != nil {
		return nil, err
	}
	out, err := s.oneAgentOut(ctx, q.Org.ID, *c)
	return api.UpdateAgent200JSONResponse{Agent: out, Message: savedMessage(c)}, err
}

func (s AgentsAPI) DeleteAgent(ctx context.Context, in api.DeleteAgentRequestObject) (api.DeleteAgentResponseObject, error) {
	q := request.ReqFrom(ctx)
	if err := s.Runner.DeleteAgent(ctx, q.Org.ID, in.Id, q.Actor()); err != nil {
		return nil, err
	}
	return api.DeleteAgent204Response{}, nil
}

func (s AgentsAPI) StartRun(ctx context.Context, in api.StartRunRequestObject) (api.StartRunResponseObject, error) {
	if in.Body == nil {
		return nil, say.New("say which agent: {\"agent\": id}")
	}
	q := request.ReqFrom(ctx)
	run, err := s.Runner.StartRun(ctx, q.Org.ID, in.Task, in.Body.Agent, q.Actor())
	if err != nil {
		return nil, err
	}
	return api.StartRun201JSONResponse(research.RunOut(*run)), nil
}

func (s AgentsAPI) StopRun(ctx context.Context, in api.StopRunRequestObject) (api.StopRunResponseObject, error) {
	if err := s.Runner.StopRun(ctx, request.ReqFrom(ctx).Org.ID, in.Id); err != nil {
		return nil, err
	}
	return api.StopRun204Response{}, nil
}

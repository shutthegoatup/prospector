package app

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/shutthegoatup/prospector/internal/agents"
	"github.com/shutthegoatup/prospector/internal/store"
)

func TestAWaitingAgentHandsItsTaskToItsFallback(t *testing.T) {
	r, claude, gateway := claudeSetup(t)
	ctx := context.Background()
	claudeID := r.agent
	first := must(r.s.AgentNamed(ctx, r.o.ID, "Prospector"))
	in := agents.AgentSettingsIn{ID: first.ID, Name: first.Name, BaseURL: first.BaseURL, Model: first.Model, ToolsURL: first.ToolsURL,
		Tools: first.AllowedTools(), Fallback: claudeID}
	if got := must(r.a.runs.SaveAgent(ctx, r.o.ID, in, "Ada Lovelace")); got.FallbackID != claudeID || got.FallbackMinutes != 15 {
		t.Fatalf("a fallback should be kept, waiting 15 minutes unless told: %+v", got)
	}

	// The gateway's day is spent, an hour off; Claude is free.
	gateway.chat = func(int, map[string]any) (int, string) {
		return http.StatusTooManyRequests, `{"error":{"message":"daily limit"}}`
	}
	claude.reply = func(int) (int, string) {
		return 200, claudeTurn("finish_request", fmt.Sprintf(`{"request":%d}`, r.brief))
	}
	// A full server still lets a run hand over: its own place goes to the fallback.
	was := agents.MaxRunning
	agents.MaxRunning = 1
	t.Cleanup(func() { agents.MaxRunning = was })
	run := r.finished(t, must(r.a.runs.StartRun(ctx, r.o.ID, r.task.ID, first.ID, "Ada Lovelace")).ID)
	if run.Status != agents.RunStopped || !strings.Contains(run.StopReason, "handed the task to Claude") || len(r.sleeps) != 0 {
		t.Fatalf("a run facing an hour's wait should hand over at once: %+v, waited %v", run, r.sleeps)
	}
	var next store.AgentRun
	if err := r.s.DB.Where("task_id = ? and agent_id = ?", r.task.ID, claudeID).First(&next).Error; err != nil {
		t.Fatalf("the fallback should have been started: %v", err)
	}
	if next = r.finished(t, next.ID); next.Status != agents.RunFinished || next.StopReason != "the request is done" || next.StartedBy != "Prospector (fallback)" {
		t.Fatalf("the fallback's run: %+v", next)
	}

	agents.MaxRunning = was
	export := must(r.s.ExportOrg(ctx, r.o.ID, "Ada Lovelace"))
	for _, e := range export.Agents {
		if e.Name == "Prospector" && (e.FallsBackTo != "Claude" || e.FallbackMinutes != 15) {
			t.Fatalf("an export should say which agent takes over: %+v", e)
		}
	}

	// An hour's wait inside a two-hour allowance is waited out.
	if err := r.s.SetRequestDone(ctx, r.o.ID, r.brief, false, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	in.FallbackMinutes = 120
	must(r.a.runs.SaveAgent(ctx, r.o.ID, in, "Ada Lovelace"))
	gateway.chat = func(n int, _ map[string]any) (int, string) {
		if n == 0 {
			return http.StatusTooManyRequests, `{"error":{"message":"daily limit"}}`
		}
		return 200, chatTools("finish_request", fmt.Sprintf(`{"request":%d}`, r.brief))
	}
	gateway.mu.Lock()
	gateway.chats = 0
	gateway.mu.Unlock()
	r.sleeps = nil
	if run := r.finished(t, must(r.a.runs.StartRun(ctx, r.o.ID, r.task.ID, first.ID, "Ada Lovelace")).ID); run.Status != agents.RunFinished || len(r.sleeps) != 1 {
		t.Fatalf("a wait inside the allowance should be waited out: %+v, waited %v", run, r.sleeps)
	}

	if err := r.a.runs.DeleteAgent(ctx, r.o.ID, claudeID, "Ada Lovelace"); err != nil {
		t.Fatal(err)
	}
	if got := must(r.s.AgentByID(ctx, r.o.ID, first.ID)); got.FallbackID != 0 {
		t.Fatalf("deleting the fallback should leave the agent without one: %+v", got)
	}
}

func TestAFallbackIsAnotherOfTheOrganisationsAgents(t *testing.T) {
	t.Parallel()
	r, _, _ := claudeSetup(t)
	c := must(r.s.AgentByID(t.Context(), r.o.ID, r.agent))
	first := must(r.s.AgentNamed(t.Context(), r.o.ID, "Prospector"))
	must(r.a.runs.SaveAgent(context.Background(), r.o.ID, agents.AgentSettingsIn{ID: first.ID, Name: first.Name, BaseURL: first.BaseURL, Model: first.Model,
		ToolsURL: first.ToolsURL, Tools: first.AllowedTools(), Fallback: c.ID}, "Ada Lovelace"))
	base := agents.AgentSettingsIn{ID: c.ID, Name: c.Name, BaseURL: c.BaseURL, Model: c.Model, ToolsURL: c.ToolsURL, Tools: []string{searchTool}}
	for _, bad := range []struct {
		fallback int64
		minutes  int
	}{{c.ID, 0}, {first.ID, 0}, {999, 0}, {0, -5}, {0, 7*24*60 + 1}} {
		in := base
		in.Fallback, in.FallbackMinutes = bad.fallback, bad.minutes
		if _, err := r.a.runs.SaveAgent(context.Background(), r.o.ID, in, "Ada Lovelace"); err == nil {
			t.Fatalf("fallback %d after %d minutes was taken", bad.fallback, bad.minutes)
		}
	}
}

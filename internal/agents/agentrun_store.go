package agents

import (
	"context"
	"fmt"
	"time"

	"github.com/shutthegoatup/drover"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/shutthegoatup/prospector/internal/store"
)

var runGoing = []string{store.RunWorking, store.RunWaiting}

func (s *AgentStore) TaskOpen(ctx context.Context, org, task int64) error {
	_, err := store.OpenTask(s.DB.WithContext(ctx), org, task)
	return err
}

// RunsOn counts the runs of one agent working or waiting on a task.
func (s *AgentStore) RunsOn(ctx context.Context, org, task, agent int64) (int64, error) {
	var n int64
	return n, s.InOrg(ctx, org).Model(&store.AgentRun{}).Where("task_id = ? and agent_id = ? and status in ?", task, agent, runGoing).Count(&n).Error
}

// AddRun adds a run and its job, in one transaction. It fails if the agent already has
// a run going on the task, which an index keeps.
func (s *AgentStore) AddRun(ctx context.Context, org int64, run store.AgentRun) (*store.AgentRun, error) {
	run.ID, run.OrgID = 0, org
	return &run, s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&run).Error; err != nil {
			return err
		}
		return store.SendJobs(tx, store.RunJob(org, run.ID))
	})
}

func (s *AgentStore) RunByID(ctx context.Context, org, id int64) (*store.AgentRun, error) {
	var run store.AgentRun
	if err := s.InOrg(ctx, org).First(&run, id).Error; err != nil {
		return nil, store.Missing(err, "no run %d in this organisation", id)
	}
	return &run, nil
}

// AskRunStop reports whether the run was still going; one that has ended is as
// stopped as it will get.
func (s *AgentStore) AskRunStop(ctx context.Context, org, id int64) (going bool, err error) {
	res := s.InOrg(ctx, org).Model(&store.AgentRun{}).Where("id = ? and status in ?", id, runGoing).Update("stop_asked", true)
	if res.Error != nil || res.RowsAffected > 0 {
		return res.RowsAffected > 0, res.Error
	}
	_, err = s.RunByID(ctx, org, id)
	return false, err
}

// The rest change a run only while the attempt named as its owner still holds it, each
// in one statement, so of two attempts at a run's job only the last drives it.

// TakeRun makes owner, an attempt at the run's job, the one driving it, and reads it;
// nil once it has ended or a person has asked it to stop. A run taken from an attempt
// before is carried on, which it counts.
func (s *AgentStore) TakeRun(ctx context.Context, org, id int64, owner string) (*store.AgentRun, error) {
	var took []store.AgentRun
	res := s.InOrg(ctx, org).Model(&took).Clauses(clause.Returning{}).Where("id = ? and status in ? and stop_asked = ?", id, runGoing, false).
		Updates(map[string]any{"owner": owner, "status": store.RunWorking, "resumes": gorm.Expr("resumes + case when owner = '' then 0 else 1 end")})
	if res.Error != nil || len(took) == 0 {
		return nil, res.Error
	}
	return &took[0], nil
}

// HoldsRun reports false once a person has stopped the run or a later attempt took it.
func (s *AgentStore) HoldsRun(ctx context.Context, org, id int64, owner string) (bool, error) {
	var n int64
	err := s.InOrg(ctx, org).Model(&store.AgentRun{}).Where("id = ? and owner = ? and stop_asked = ? and status in ?", id, owner, false, runGoing).Count(&n).Error
	return n > 0, err
}

// HoldRun keeps the run's status and counts while its owner still holds it.
func (s *AgentStore) HoldRun(ctx context.Context, org int64, run store.AgentRun, status string, waitUntil *time.Time) (bool, error) {
	res := s.InOrg(ctx, org).Model(&store.AgentRun{}).Where("id = ? and owner = ? and stop_asked = ? and status in ?", run.ID, run.Owner, false, runGoing).
		Updates(map[string]any{"status": status, "wait_until": waitUntil,
			"turns": run.Turns, "episodes": run.Episodes, "tool_calls": run.ToolCalls, "added": run.Added,
			"tokens_in": run.TokensIn, "tokens_out": run.TokensOut, "request_id": run.RequestID})
	return res.RowsAffected == 1, res.Error
}

func (s *AgentStore) EndRun(ctx context.Context, org int64, run store.AgentRun, status, reason string, at time.Time) error {
	return s.InOrg(ctx, org).Model(&store.AgentRun{}).Where("id = ? and owner = ? and status in ?", run.ID, run.Owner, runGoing).
		Updates(map[string]any{"status": status, "stop_reason": reason, "ended_at": &at, "wait_until": nil,
			"turns": run.Turns, "episodes": run.Episodes, "tool_calls": run.ToolCalls, "added": run.Added,
			"tokens_in": run.TokensIn, "tokens_out": run.TokensOut, "request_id": run.RequestID}).Error
}

// EndStoppedRun ends a run a person asked to stop that nothing is driving, as one asked
// while it waited for its job.
func (s *AgentStore) EndStoppedRun(ctx context.Context, org, id int64, at time.Time) error {
	return s.InOrg(ctx, org).Model(&store.AgentRun{}).Where("id = ? and status in ? and stop_asked = ?", id, runGoing, true).
		Updates(map[string]any{"status": RunStopped, "stop_reason": "stopped by a person", "ended_at": &at, "wait_until": nil}).Error
}

// EndQueuedStoppedRun ends a run a person asked to stop that no attempt has taken yet,
// as one waiting for a place on its server.
func (s *AgentStore) EndQueuedStoppedRun(ctx context.Context, org, id int64, at time.Time) error {
	return s.InOrg(ctx, org).Model(&store.AgentRun{}).Where("id = ? and status in ? and stop_asked = ? and owner = ''", id, runGoing, true).
		Updates(map[string]any{"status": RunStopped, "stop_reason": "stopped by a person", "ended_at": &at, "wait_until": nil}).Error
}

// AbandonRun ends a run still going whose job ran out of attempts, each cut short:
// failed, or stopped if a person had asked.
func (s *AgentStore) AbandonRun(ctx context.Context, org, id int64, at time.Time) error {
	return s.InOrg(ctx, org).Model(&store.AgentRun{}).Where("id = ? and status in ?", id, runGoing).
		Updates(map[string]any{
			"status":      gorm.Expr("case when stop_asked then ? else ? end", RunStopped, RunFailed),
			"stop_reason": gorm.Expr("case when stop_asked then ? else ? end", "stopped by a person", "every attempt to drive it was cut short"),
			"ended_at":    &at, "wait_until": nil}).Error
}

// QueuePendingRuns sends a job, in every organisation, for each run still going: those
// an older release was driving, and any whose job is gone. One that has its job already
// is left alone.
func (s *AgentStore) QueuePendingRuns(ctx context.Context) error {
	var going []store.AgentRun
	if err := s.DB.WithContext(ctx).Select("id, org_id").Where("status in ?", runGoing).Find(&going).Error; err != nil {
		return err
	}
	msgs := make([]drover.Message, len(going))
	for i, run := range going {
		msgs[i] = store.RunJob(run.OrgID, run.ID)
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return store.SendJobs(tx, msgs...) })
}

// DropKeyClaims lets go of the requests a key holds on a task, under any session.
func (s *AgentStore) DropKeyClaims(ctx context.Context, org, task, key int64) error {
	mine := fmt.Sprintf("key:%d", key)
	return s.InOrg(ctx, org).Where("task_id = ? and (holder = ? or holder like ?)", task, mine, mine+" %").Delete(&store.RequestClaim{}).Error
}

func (s *AgentStore) KeyRevoked(ctx context.Context, org, id int64) (bool, error) {
	var revoked int64
	err := s.InOrg(ctx, org).Model(&store.APIKey{}).Where("id = ? and revoked_at is not null", id).Count(&revoked).Error
	return revoked > 0, err
}

func (s *AgentStore) RequestDone(ctx context.Context, org, id int64) (bool, error) {
	var r store.TaskRequest
	err := s.InOrg(ctx, org).Where("id = ?", id).Limit(1).Find(&r).Error
	return r.DoneAt != nil, err
}

// AgentKey is the agent as an API key that no request can present: its hash is
// nothing a secret could be looked up as. One revoked is replaced, so a deleted
// agent's runs stop while a new one called the same starts clean.
func (s *AgentStore) AgentKey(ctx context.Context, org int64, c *store.Agent) (*store.APIKey, error) {
	var k store.APIKey
	if c.KeyID != 0 {
		if err := s.InOrg(ctx, org).Where("id = ?", c.KeyID).Limit(1).Find(&k).Error; err != nil {
			return nil, err
		}
		if k.ID != 0 && k.RevokedAt == nil {
			return &k, nil
		}
	}
	k = store.APIKey{OrgID: org, Name: store.BuiltinKeyName(c.Name), Prefix: store.BuiltinPrefix, Hash: "builtin:" + store.RandomToken(24),
		Scopes: "read research:write", CreatedBy: "prospector"}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&k).Error; err != nil {
			return err
		}
		res := tx.Model(&store.Agent{}).Where("org_id = ? and id = ?", org, c.ID).Update("key_id", k.ID)
		if res.Error == nil && res.RowsAffected == 0 {
			return store.NoSuch("no agent %d in this organisation", c.ID)
		}
		return res.Error
	})
	if err != nil {
		return nil, err
	}
	c.KeyID = k.ID
	return &k, nil
}

// AgentRuns are a task's runs, newest first: every one going, however old, so each
// can be stopped, and the latest that ended, up to limit.
// AgentRuns is a task's runs still going, then the latest limit that ended; every one
// that ended when limit is 0.
func (s *AgentStore) AgentRuns(ctx context.Context, org, task int64, limit int) ([]store.AgentRun, error) {
	going := []string{store.RunWorking, store.RunWaiting}
	var out, ended []store.AgentRun
	if err := s.DB.WithContext(ctx).Where("org_id = ? and task_id = ? and status in ?", org, task, going).Order("id desc").Find(&out).Error; err != nil {
		return nil, err
	}
	q := s.DB.WithContext(ctx).Where("org_id = ? and task_id = ? and status not in ?", org, task, going).Order("id desc")
	if limit > 0 {
		q = q.Limit(limit)
	}
	if err := q.Find(&ended).Error; err != nil {
		return nil, err
	}
	return append(out, ended...), nil
}

const RunStopped = "stopped"

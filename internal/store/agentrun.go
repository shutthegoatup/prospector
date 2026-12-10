package store

import "time"

// AgentRun is one go of Prospector's own agent at a task. It keeps counts, never what
// was said: the task and what its events point at are the record, as for any agent.
type AgentRun struct {
	ID        int64  `gorm:"primaryKey"`
	OrgID     int64  `gorm:"index;not null"`
	TaskID    int64  `gorm:"index;not null"`
	AgentID   int64  `gorm:"index;not null;default:0"`
	AgentName string `gorm:"not null;default:''"`
	RequestID int64  `gorm:"not null;default:0"`
	StartedBy string `gorm:"not null"`
	Model     string `gorm:"not null"`
	Status    string `gorm:"index;not null"`
	StopAsked bool   `gorm:"not null;default:false"`
	// Owner is the attempt at the run's job driving it, which fences off any attempt
	// before. LeaseUntil was how long the server driving it held it, before runs were
	// drover jobs. Never written or read, so a release without it can drop the column;
	// a release rolled back to sees every run as lapsed and takes it over.
	Owner      string `gorm:"not null;default:''"`
	LeaseUntil int64  `gorm:"<-:false;not null;default:0"`
	StartedAt  time.Time
	EndedAt    *time.Time
	WaitUntil  *time.Time
	Turns      int    `gorm:"not null;default:0"`
	Episodes   int    `gorm:"not null;default:0"`
	ToolCalls  int    `gorm:"not null;default:0"`
	Added      int    `gorm:"not null;default:0"`
	Resumes    int    `gorm:"not null;default:0"`
	TokensIn   int64  `gorm:"not null;default:0"`
	TokensOut  int64  `gorm:"not null;default:0"`
	StopReason string `gorm:"not null;default:''"`
}

const (
	RunWorking = "running"
	RunWaiting = "waiting"
)

func (r AgentRun) Going() bool { return r.Status == RunWorking || r.Status == RunWaiting }

const BuiltinPrefix = "builtin"

// BuiltinKeyName is an agent's name as its key carries it into the record, marked so
// it isn't taken for a key someone made for an agent of their own.
func BuiltinKeyName(agent string) string { return agent + " (built in)" }

func (who Actor) Did(e Event) bool {
	if e.KeyID != 0 && who.KeyID != 0 {
		return e.KeyID == who.KeyID
	}
	return e.User == who.Name
}

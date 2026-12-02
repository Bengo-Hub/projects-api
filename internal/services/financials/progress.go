package financials

import (
	"context"
	"math"

	"github.com/Bengo-Hub/httpware/money"
	"github.com/google/uuid"
)

// Progress is a project's delivery progress without any money: the task counts and the earned and
// planned share of the work, by the same weights as earned value (TaskWeights). It never calls
// treasury, so a status report shows it to readers without financial access.
type Progress struct {
	TasksTotal      int     `json:"tasks_total"`
	TasksDone       int     `json:"tasks_done"`
	TasksOverdue    int     `json:"tasks_overdue"`
	PercentComplete float64 `json:"percent_complete"`
	PercentPlanned  float64 `json:"percent_planned"`
	// ScheduleIndex is earned over planned work (the SPI without the budget); nil while nothing is
	// planned yet.
	ScheduleIndex *float64 `json:"schedule_index,omitempty"`
}

// ProgressFromWeights builds Progress from task counts and weights.
func ProgressFromWeights(total, done, overdue int, w Weights) Progress {
	p := Progress{TasksTotal: total, TasksDone: done, TasksOverdue: overdue}
	if w.Total > 0 {
		p.PercentComplete = money.Round2(w.Earned / w.Total * 100)
		p.PercentPlanned = money.Round2(w.Planned / w.Total * 100)
	}
	if w.Planned > 0 {
		si := math.Round(w.Earned/w.Planned*100) / 100
		p.ScheduleIndex = &si
	}
	return p
}

// ProjectProgress returns one project's progress, summed in SQL (one grouped query).
func (s *Service) ProjectProgress(ctx context.Context, tenantID, projectID uuid.UUID) (Progress, error) {
	stats, err := s.loadTaskStats(ctx, tenantID, []uuid.UUID{projectID}, s.now())
	if err != nil {
		return Progress{}, err
	}
	st := stats[projectID]
	return ProgressFromWeights(st.Total, st.Done, st.Overdue, st.weights()), nil
}

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata" // schedule time zones must resolve even on hosts without tzdata

	taskpkg "anvil/internal/task"

	"github.com/robfig/cron/v3"
)

// Schedule runs a task on a recurring cron schedule.
type Schedule struct {
	ID         string            `json:"id"`
	OwnerID    string            `json:"ownerId,omitempty"`
	Name       string            `json:"name"`
	Cron       string            `json:"cron"`
	Timezone   string            `json:"timezone,omitempty"`
	Enabled    bool              `json:"enabled"`
	Task       CreateTaskRequest `json:"task"`
	CreatedAt  time.Time         `json:"createdAt"`
	UpdatedAt  time.Time         `json:"updatedAt"`
	NextRunAt  time.Time         `json:"nextRunAt,omitempty"`
	LastRunAt  time.Time         `json:"lastRunAt,omitempty"`
	LastTaskID string            `json:"lastTaskId,omitempty"`
	LastError  string            `json:"lastError,omitempty"`
	// FollowUp says what happens while the previous run's pull request is
	// still open: follow-up (default) continues it, skip waits, fresh opens a new one.
	FollowUp    string `json:"followUp,omitempty"`
	LastSkipped string `json:"lastSkipped,omitempty"`
}

type ScheduleStore interface {
	LoadSchedules(ctx context.Context) ([]*Schedule, error)
	SaveSchedule(ctx context.Context, schedule *Schedule) error
	DeleteSchedule(ctx context.Context, id string) error
}

type scheduleRequest struct {
	Name     string            `json:"name"`
	Cron     string            `json:"cron"`
	Timezone string            `json:"timezone"`
	Enabled  *bool             `json:"enabled"`
	Task     CreateTaskRequest `json:"task"`
	FollowUp *string           `json:"followUp"`
}

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// nextScheduleRun returns the first run after `after`, in the schedule's time zone.
func nextScheduleRun(expression string, timezone string, after time.Time) (time.Time, error) {
	location := time.UTC
	if timezone = strings.TrimSpace(timezone); timezone != "" {
		loaded, err := time.LoadLocation(timezone)
		if err != nil {
			return time.Time{}, fmt.Errorf("unknown time zone %q", timezone)
		}
		location = loaded
	}
	parsed, err := cronParser.Parse(strings.TrimSpace(expression))
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid cron expression: %w", err)
	}
	next := parsed.Next(after.In(location))
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("cron expression never runs")
	}
	return next.UTC(), nil
}

// normalizeScheduledTask removes values that must not be stored with a
// schedule (tokens come from server configuration) and validates the rest.
func normalizeScheduledTask(req CreateTaskRequest) (CreateTaskRequest, error) {
	req.ForgejoToken = ""
	req.ExternalID = ""
	if _, err := taskRunConfig(req); err != nil {
		return req, err
	}
	return req, nil
}

func (s *Server) SetScheduleStore(store ScheduleStore) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scheduleStore = store
}

func (s *Server) LoadSchedules(ctx context.Context, store ScheduleStore) error {
	schedules, err := store.LoadSchedules(ctx)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, schedule := range schedules {
		// Runs missed while Anvil was down are skipped rather than replayed.
		if next, err := nextScheduleRun(schedule.Cron, schedule.Timezone, now); err == nil {
			schedule.NextRunAt = next
		}
		s.schedules[schedule.ID] = schedule
	}
	return nil
}

// RunScheduler starts due schedules until ctx is cancelled.
func (s *Server) RunScheduler(ctx context.Context) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		s.runDueSchedules(time.Now().UTC())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) runDueSchedules(now time.Time) {
	s.mu.RLock()
	var due []string
	for id, schedule := range s.schedules {
		if schedule.Enabled && !schedule.NextRunAt.IsZero() && !schedule.NextRunAt.After(now) {
			due = append(due, id)
		}
	}
	s.mu.RUnlock()
	for _, id := range due {
		s.runSchedule(id, now, false)
	}
}

// runSchedule starts the schedule's task. A run is skipped while the previous
// one is still queued or running, so a slow task never piles up copies.
func (s *Server) runSchedule(id string, now time.Time, manual bool) (*Task, error) {
	s.mu.RLock()
	schedule := s.schedules[id]
	var req CreateTaskRequest
	var lastTask *Task
	var ownerID string
	if schedule != nil {
		req = schedule.Task
		ownerID = schedule.OwnerID
		lastTask = s.tasks[schedule.LastTaskID]
	}
	s.mu.RUnlock()
	if schedule == nil {
		return nil, fmt.Errorf("schedule not found")
	}
	var runErr error
	var task *Task
	skipped := ""
	if lastTask != nil && (lastTask.Status == "queued" || lastTask.Status == "running") {
		runErr = fmt.Errorf("previous run %s is still %s", lastTask.ID, lastTask.Status)
	} else {
		scheduleCopy := *schedule
		scheduleCopy.OwnerID = ownerID
		prepared, followUpOf, skip := s.prepareScheduledRun(context.Background(), &scheduleCopy, req, lastTask)
		if skip {
			skipped = "Skipped: the merge request from the last run is still open (" + lastTask.PullRequestURL + ")"
		} else {
			task, _, runErr = s.submitTaskFor(prepared, id, ownerID)
			if runErr == nil {
				s.updateTask(task.ID, func(current *Task) { current.ScheduleName = scheduleCopy.Name })
				task.ScheduleName = scheduleCopy.Name
			}
			if runErr == nil && followUpOf != "" {
				s.updateTask(task.ID, func(current *Task) { current.FollowUpOf = followUpOf })
				task.FollowUpOf = followUpOf
			}
		}
	}
	s.updateSchedule(id, func(current *Schedule) {
		if !manual {
			if next, err := nextScheduleRun(current.Cron, current.Timezone, now); err == nil {
				current.NextRunAt = next
			}
		}
		if runErr != nil {
			current.LastError = runErr.Error()
			return
		}
		current.LastError = ""
		current.LastSkipped = skipped
		current.LastRunAt = now
		if task != nil {
			current.LastTaskID = task.ID
		}
	})
	if runErr != nil {
		s.logger.Warn("scheduled task not started", "schedule_id", id, "error", runErr)
	}
	return task, runErr
}

func (s *Server) updateSchedule(id string, fn func(*Schedule)) *Schedule {
	s.mu.Lock()
	defer s.mu.Unlock()
	schedule := s.schedules[id]
	if schedule == nil {
		return nil
	}
	fn(schedule)
	s.saveScheduleLocked(schedule)
	copy := *schedule
	return &copy
}

func (s *Server) saveScheduleLocked(schedule *Schedule) {
	if s.scheduleStore == nil {
		return
	}
	if err := s.scheduleStore.SaveSchedule(context.Background(), schedule); err != nil {
		s.logger.Warn("save schedule", "schedule_id", schedule.ID, "error", err)
	}
}

func (s *Server) schedulesSnapshot() []Schedule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	schedules := make([]Schedule, 0, len(s.schedules))
	for _, schedule := range s.schedules {
		schedules = append(schedules, *schedule)
	}
	return schedules
}

func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	schedules := []Schedule{}
	for _, schedule := range s.schedulesSnapshot() {
		if s.canSee(r, schedule.OwnerID) {
			schedules = append(schedules, schedule)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": schedules})
}

func (s *Server) getSchedule(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	schedule := s.schedules[r.PathValue("id")]
	var copy Schedule
	if schedule != nil {
		copy = *schedule
	}
	s.mu.RUnlock()
	if schedule == nil {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	writeJSON(w, http.StatusOK, copy)
}

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	var req scheduleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	now := time.Now().UTC()
	next, err := nextScheduleRun(req.Cron, req.Timezone, now)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	task, err := normalizeScheduledTask(req.Task)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.requireGitAccess(w, r, task.RepositoryURL) {
		return
	}
	id, err := taskpkg.NewID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create schedule id")
		return
	}
	followUp := ""
	if req.FollowUp != nil {
		followUp = *req.FollowUp
	}
	followUp, err = normalizeFollowUp(followUp)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	schedule := &Schedule{
		ID:        "sched-" + id,
		OwnerID:   ownerOf(r),
		FollowUp:  followUp,
		Name:      strings.TrimSpace(req.Name),
		Cron:      strings.TrimSpace(req.Cron),
		Timezone:  strings.TrimSpace(req.Timezone),
		Enabled:   req.Enabled == nil || *req.Enabled,
		Task:      task,
		CreatedAt: now,
		UpdatedAt: now,
		NextRunAt: next,
	}
	if schedule.Name == "" {
		schedule.Name = firstLine(task.Task, 80)
	}
	s.mu.Lock()
	s.schedules[schedule.ID] = schedule
	s.saveScheduleLocked(schedule)
	copy := *schedule
	s.mu.Unlock()
	writeJSON(w, http.StatusCreated, copy)
}

func (s *Server) updateScheduleHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name     *string            `json:"name"`
		Cron     *string            `json:"cron"`
		Timezone *string            `json:"timezone"`
		Enabled  *bool              `json:"enabled"`
		Task     *CreateTaskRequest `json:"task"`
		FollowUp *string            `json:"followUp"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json")
		return
	}
	s.mu.RLock()
	existing := s.schedules[id]
	var candidate Schedule
	if existing != nil {
		candidate = *existing
	}
	s.mu.RUnlock()
	if existing == nil {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	if req.Name != nil {
		candidate.Name = strings.TrimSpace(*req.Name)
	}
	if req.Cron != nil {
		candidate.Cron = strings.TrimSpace(*req.Cron)
	}
	if req.Timezone != nil {
		candidate.Timezone = strings.TrimSpace(*req.Timezone)
	}
	if req.Enabled != nil {
		candidate.Enabled = *req.Enabled
	}
	if req.FollowUp != nil {
		mode, err := normalizeFollowUp(*req.FollowUp)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		candidate.FollowUp = mode
	}
	if req.Task != nil {
		task, err := normalizeScheduledTask(*req.Task)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		candidate.Task = task
	}
	now := time.Now().UTC()
	next, err := nextScheduleRun(candidate.Cron, candidate.Timezone, now)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	updated := s.updateSchedule(id, func(current *Schedule) {
		current.Name, current.Cron, current.Timezone, current.Enabled, current.Task = candidate.Name, candidate.Cron, candidate.Timezone, candidate.Enabled, candidate.Task
		current.FollowUp = candidate.FollowUp
		current.NextRunAt = next
		current.UpdatedAt = now
	})
	if updated == nil {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	_, ok := s.schedules[id]
	delete(s.schedules, id)
	store := s.scheduleStore
	s.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	if store != nil {
		if err := store.DeleteSchedule(r.Context(), id); err != nil {
			writeError(w, http.StatusInternalServerError, "delete schedule: "+err.Error())
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) runScheduleNow(w http.ResponseWriter, r *http.Request) {
	task, err := s.runSchedule(r.PathValue("id"), time.Now().UTC(), true)
	if err != nil {
		status := http.StatusConflict
		if err.Error() == "schedule not found" {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	if task == nil {
		schedule := s.updateSchedule(r.PathValue("id"), func(*Schedule) {})
		writeJSON(w, http.StatusOK, map[string]any{"skipped": true, "message": schedule.LastSkipped})
		return
	}
	writeJSON(w, http.StatusAccepted, task)
}

func firstLine(text string, limit int) string {
	text = strings.TrimSpace(text)
	if index := strings.IndexByte(text, '\n'); index >= 0 {
		text = text[:index]
	}
	if len([]rune(text)) > limit {
		text = string([]rune(text)[:limit-1]) + "…"
	}
	return text
}

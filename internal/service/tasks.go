package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/nickquirk/life-dashboard-server/internal/domain"
	"google.golang.org/api/tasks/v1"
	"gorm.io/gorm/clause"
)

// READ: Fast, Database only
func (s *service) GetTaskLists(req domain.GetTaskListsRequest) (domain.GetTaskListsResponse, error) {
	lists, err := s.taskRepo.GetTaskLists(req.UserID)
	if err != nil {
		return domain.GetTaskListsResponse{}, err
	}

	return domain.GetTaskListsResponse{
		TaskLists: lists,
	}, nil
}

// Google pages its lists (20 per page unless asked for up to 100), so every
// page must be read: a sync that only saw the first page would treat the rest
// as deleted.
func listTaskLists(ctx context.Context, srv *tasks.Service) ([]*tasks.TaskList, error) {
	var items []*tasks.TaskList
	err := srv.Tasklists.List().MaxResults(100).Pages(ctx, func(page *tasks.TaskLists) error {
		items = append(items, page.Items...)
		return nil
	})
	return items, err
}

// listActiveTasks reads every page of a list's open tasks (see listTaskLists).
func listActiveTasks(ctx context.Context, srv *tasks.Service, taskListID string) ([]*tasks.Task, error) {
	var items []*tasks.Task
	err := srv.Tasks.List(taskListID).ShowCompleted(false).ShowHidden(true).MaxResults(100).
		Pages(ctx, func(page *tasks.Tasks) error {
			items = append(items, page.Items...)
			return nil
		})
	return items, err
}

// SYNC: Fetch from Google, Save to DB
func (s *service) SyncTaskLists(ctx context.Context, req domain.SyncTaskListsRequest) (domain.SyncTaskListsResponse, error) {
	userID := req.UserID

	srv, err := s.getGoogleTaskService(ctx, userID)
	if err != nil {
		slog.Error("failed to get Google Task service for sync task lists", "error", err, "userID", userID)
		return domain.SyncTaskListsResponse{}, err
	}

	// Fetch
	gLists, err := listTaskLists(ctx, srv)
	if err != nil {
		if s.isTokenError(err) {
			slog.Warn("unauthorized token during task list sync", "userID", userID)
			return domain.SyncTaskListsResponse{}, errors.New("unauthorized: refresh token invalid")
		}
		slog.Error("failed to fetch task lists from Google", "error", err, "userID", userID)
		return domain.SyncTaskListsResponse{}, err
	}

	// Map
	var domainLists []domain.TaskList
	for _, item := range gLists {
		domainLists = append(domainLists, domain.TaskList{
			ID:      item.Id,
			UserID:  userID,
			Title:   item.Title,
			Updated: item.Updated,
		})
	}

	// Save (Command only, returns error)
	if err := s.taskRepo.UpsertTaskLists(domainLists); err != nil {
		slog.Error("failed to upsert task lists", "error", err, "userID", userID)
		return domain.SyncTaskListsResponse{}, err
	}

	// Fetch the fresh lists from the DB and return them
	freshLists, err := s.taskRepo.GetTaskLists(userID)
	if err != nil {
		return domain.SyncTaskListsResponse{}, err
	}

	return domain.SyncTaskListsResponse{TaskLists: freshLists}, nil
}

func (s *service) CreateTask(ctx context.Context, req domain.CreateTaskRequest) (domain.CreateTaskResponse, error) {
	userID := req.UserID
	taskListID := req.TaskListID

	if err := s.taskRepo.VerifyTaskListOwner(userID, taskListID); err != nil {
		return domain.CreateTaskResponse{}, fmt.Errorf("task list not found: %w", err)
	}

	srv, err := s.getGoogleTaskService(ctx, userID)
	if err != nil {
		return domain.CreateTaskResponse{}, err
	}

	googleTask := &tasks.Task{
		Title: req.Title,
	}

	// Prepare the Insert call
	insertCall := srv.Tasks.Insert(taskListID, googleTask)

	// Use the .Parent() method to set the query parameter
	if req.Parent != "" {
		insertCall = insertCall.Parent(req.Parent)
	}

	// If it's a subtask, set the parent
	if req.Parent != "" {
		googleTask.Parent = req.Parent
	}

	// Call Google API
	createdGTask, err := insertCall.Do()
	if err != nil {
		if s.isTokenError(err) {
			slog.Warn("unauthorized token during task create", "userID", userID, "taskListID", taskListID)
			return domain.CreateTaskResponse{}, errors.New("unauthorized: refresh token invalid")
		}
		slog.Error("Google API task insert failed", "error", err, "userID", userID, "taskListID", taskListID)
		return domain.CreateTaskResponse{}, fmt.Errorf("google api insert failed: %w", err)
	}

	// Map response to Domain Model
	newTask := domain.Task{
		ID:         createdGTask.Id,
		TaskListID: taskListID,
		Title:      createdGTask.Title,
		Status:     createdGTask.Status, // Usually "needsAction"
		Updated:    createdGTask.Updated,
		Notes:      createdGTask.Notes,
	}

	// Map local fields
	if req.Quadrant != nil {
		newTask.Quadrant = *req.Quadrant
	}
	if req.DurationMins != nil {
		newTask.DurationMins = *req.DurationMins
	}
	if req.Date != nil {
		newTask.Date = req.Date
	}
	if req.Position != nil {
		newTask.Position = *req.Position
	}

	// If Google returned it, use it. If not, use what we requested.
	if createdGTask.Parent != "" {
		parent := createdGTask.Parent
		newTask.Parent = &parent
	} else if req.Parent != "" {
		// Fallback: Google didn't echo it, but we know it belongs to this parent
		parent := req.Parent
		newTask.Parent = &parent
	}
	// Save to DB
	if err := s.taskRepo.CreateTask(newTask); err != nil {
		return domain.CreateTaskResponse{}, err
	}

	return domain.CreateTaskResponse{
		ID:           newTask.ID,
		Parent:       newTask.Parent,
		TaskListID:   newTask.TaskListID,
		Title:        newTask.Title,
		Status:       newTask.Status,
		Due:          newTask.Due,
		Notes:        newTask.Notes,
		Updated:      newTask.Updated,
		DurationMins: newTask.DurationMins,
		Date:         newTask.Date,
		Quadrant:     newTask.Quadrant,
		Position:     newTask.Position,
	}, nil
}

func (s *service) GetTasks(ctx context.Context, req domain.GetTasksRequest) (domain.GetTasksResponse, error) {
	if err := s.taskRepo.VerifyTaskListOwner(req.UserID, req.TaskListID); err != nil {
		return domain.GetTasksResponse{}, fmt.Errorf("task list not found: %w", err)
	}

	tasks, err := s.taskRepo.GetTasks(req.TaskListID)
	if err != nil {
		return domain.GetTasksResponse{}, err
	}

	return domain.GetTasksResponse{
		Tasks: tasks,
	}, nil
}

func (s *service) SyncTasks(ctx context.Context, req domain.SyncTasksRequest) (domain.SyncTasksResponse, error) {
	userID := req.UserID
	taskListID := req.TaskListID

	if err := s.taskRepo.VerifyTaskListOwner(userID, taskListID); err != nil {
		return domain.SyncTasksResponse{}, fmt.Errorf("task list not found: %w", err)
	}

	// Connect to Google
	srv, err := s.getGoogleTaskService(ctx, userID)
	if err != nil {
		return domain.SyncTasksResponse{}, err
	}

	// A task created after this moment can be missing from the read below
	// without being completed. A minute's margin covers clock drift with
	// Google; a task edited in that minute and then completed waits a Sync.
	readAt := time.Now().Add(-time.Minute).UTC().Format(googleTimeLayout)

	// Fetch ONLY active tasks (ShowCompleted = false)
	gTasks, err := listActiveTasks(ctx, srv, taskListID)
	if err != nil {
		if s.isTokenError(err) {
			slog.Warn("unauthorized token during task sync", "userID", userID, "taskListID", taskListID)
			return domain.SyncTasksResponse{}, errors.New("unauthorized: refresh token invalid")
		}
		slog.Error("failed to fetch tasks from Google", "error", err, "userID", userID, "taskListID", taskListID)
		return domain.SyncTasksResponse{}, err
	}

	// Map to Domain Models & Collect Active IDs
	var domainTasks []domain.Task
	var activeIDs []string
	pendingMap := make(map[string]domain.Task) // NEW: Map for sorting

	for _, item := range gTasks {
		// Catch if Google sends a stray completed one
		if item.Status != "needsAction" {
			continue
		}

		var dueDate *time.Time
		if item.Due != "" {
			parsed, err := time.Parse(time.RFC3339, item.Due)
			if err == nil {
				dueDate = &parsed
			}
		}

		var parent *string
		if item.Parent != "" {
			val := item.Parent
			parent = &val
		}

		task := domain.Task{
			ID:         item.Id,
			Parent:     parent,
			TaskListID: taskListID,
			Title:      item.Title,
			Status:     "needsAction",
			Notes:      item.Notes,
			Updated:    item.Updated,
			Due:        dueDate,
		}

		domainTasks = append(domainTasks, task)
		pendingMap[task.ID] = task // Add to our map for sorting
		activeIDs = append(activeIDs, item.Id)
	}

	// Topological Sort (Parents First)
	var sortedTasks []domain.Task

	for len(pendingMap) > 0 {
		progress := false
		for id, t := range pendingMap {
			// A task is ready to be inserted if it has no parent,
			// OR if its parent is NO LONGER in the pending map (meaning it was already sorted or isn't in this batch)
			if t.Parent == nil {
				sortedTasks = append(sortedTasks, t)
				delete(pendingMap, id)
				progress = true
			} else if _, parentStillPending := pendingMap[*t.Parent]; !parentStillPending {
				sortedTasks = append(sortedTasks, t)
				delete(pendingMap, id)
				progress = true
			}
		}

		// Fallback for infinite loops (e.g. Google sends a child but the parent is completely missing)
		if !progress {
			for id, t := range pendingMap {
				// To strictly prevent FK errors on orphaned tasks, nullify the parent
				t.Parent = nil
				sortedTasks = append(sortedTasks, t)
				delete(pendingMap, id)
			}
		}
	}

	if err := s.saveSyncedTasks(ctx, taskListID, sortedTasks, activeIDs, readAt); err != nil {
		return domain.SyncTasksResponse{}, err
	}

	// Fetch the fresh tasks from the DB and return them
	freshTasks, err := s.taskRepo.GetTasks(taskListID)
	if err != nil {
		return domain.SyncTasksResponse{}, err
	}

	return domain.SyncTasksResponse{Tasks: freshTasks}, nil
}

const maxSyncAttempts = 3

// The form of Google's task timestamps, which sort as strings
const googleTimeLayout = "2006-01-02T15:04:05.000Z"

// saveSyncedTasks saves a list's sync, retrying when it deadlocks with another
// list's: the client syncs every list at once. Each attempt is all or nothing.
func (s *service) saveSyncedTasks(ctx context.Context, taskListID string, tasks []domain.Task, activeIDs []string, readAt string) error {
	for attempt := 1; ; attempt++ {
		err := s.trySaveSyncedTasks(taskListID, tasks, activeIDs, readAt)
		if !isDeadlock(err) || attempt == maxSyncAttempts {
			return err
		}
		slog.Warn("task sync deadlocked, retrying", "taskListID", taskListID, "attempt", attempt)
		// A random wait, so syncs that collided don't collide again
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt)*20*time.Millisecond + rand.N(50*time.Millisecond)):
		}
	}
}

func (s *service) trySaveSyncedTasks(taskListID string, tasks []domain.Task, activeIDs []string, readAt string) error {
	tx := s.taskRepo.BeginTx()
	if tx.Error != nil {
		return tx.Error
	}
	defer tx.Rollback() // does nothing once committed

	// Create a specialized repo that uses this transaction
	txRepo := s.taskRepo.WithTx(tx)

	if err := txRepo.UpsertTasks(tasks); err != nil {
		return err
	}

	// Mark local tasks as 'completed' if they are missing from Google's active list
	if err := txRepo.MarkTasksCompletedExcluding(taskListID, activeIDs, readAt); err != nil {
		slog.Error("failed to mark tasks completed", "error", err, "taskListID", taskListID)
		return err
	}

	// Update Sync Time
	if err := txRepo.UpdateListLastSync(taskListID, time.Now()); err != nil {
		return err
	}

	return tx.Commit().Error
}

func isDeadlock(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1213
}

func (s *service) UpdateTask(ctx context.Context, req domain.UpdateTaskRequest) (domain.UpdateTaskResponse, error) {
	userID := req.UserID
	taskID := req.TaskID

	taskListID, err := s.taskRepo.GetTaskListIDForTask(taskID)
	if err != nil {
		return domain.UpdateTaskResponse{}, err
	}

	// Verify the task belongs to this user (via its task list)
	if err := s.taskRepo.VerifyTaskListOwner(userID, taskListID); err != nil {
		return domain.UpdateTaskResponse{}, fmt.Errorf("task not found: %w", err)
	}

	// DETECT MOVE: If TaskListID is present and different, trigger the Move logic
	if req.TaskListID != nil && *req.TaskListID != taskListID {
		task, err := s.taskRepo.GetTaskByID(taskID)
		if err != nil {
			return domain.UpdateTaskResponse{}, err
		}
		if err := s.moveTask(ctx, userID, task, *req.TaskListID, req); err != nil {
			return domain.UpdateTaskResponse{}, err
		}
		return domain.UpdateTaskResponse{ID: taskID}, nil
	}

	updates := make(map[string]interface{})

	// Handle Standard Fields
	if req.Quadrant != nil {
		updates["quadrant"] = *req.Quadrant
	}
	if req.DurationMins != nil {
		updates["duration_mins"] = *req.DurationMins
	}

	// Handle Date/Time Logic, set or clear the date
	if req.Date != nil {
		if req.Date.Valid {
			updates["date"] = req.Date.Time
		} else {
			updates["date"] = nil
		}
	}

	// Local-only sibling order for subtasks; no Google sync.
	if req.Position != nil {
		updates["position"] = *req.Position
	}

	// Handle Google Sync
	googleTask := &tasks.Task{}
	shouldPatch := false

	if req.Title != nil {
		googleTask.Title = *req.Title
		updates["title"] = *req.Title
		shouldPatch = true
	}
	if req.Notes != nil {
		googleTask.Notes = *req.Notes
		updates["notes"] = *req.Notes
		shouldPatch = true

		// Force send an empty string if the notes field has been cleared otherwise 'omitempty' will remove it
		if *req.Notes == "" {
			googleTask.ForceSendFields = append(googleTask.ForceSendFields, "Notes")
		}
	}

	if req.Status != nil {
		googleTask.Status = *req.Status
		updates["status"] = *req.Status
		shouldPatch = true
	}
	if req.Due != nil {
		googleTask.Due = req.Due.Format(time.RFC3339)
		updates["due"] = *req.Due
		shouldPatch = true
	}

	if shouldPatch {
		srv, err := s.getGoogleTaskService(ctx, userID)
		if err != nil {
			return domain.UpdateTaskResponse{}, fmt.Errorf("failed to get Google client: %w", err)
		}

		// Capture the response to get the official 'Updated' timestamp
		updatedGTask, err := srv.Tasks.Patch(taskListID, taskID, googleTask).Do()
		if err != nil {
			if s.isTokenError(err) {
				slog.Warn("unauthorized token during task update", "userID", userID, "taskID", taskID)
				return domain.UpdateTaskResponse{}, errors.New("unauthorized: refresh token invalid")
			}
			slog.Error("failed to patch task on Google", "error", err, "taskID", taskID, "taskListID", taskListID)
			return domain.UpdateTaskResponse{}, fmt.Errorf("failed to sync to Google: %w", err)
		}

		// Update the local timestamp to match Google's server time immediately
		updates["updated"] = updatedGTask.Updated
	}

	if err := s.taskRepo.UpdateTask(taskID, updates); err != nil {
		return domain.UpdateTaskResponse{}, err
	}

	return domain.UpdateTaskResponse{ID: taskID}, nil
}

func (s *service) DeleteTask(ctx context.Context, req domain.DeleteTaskRequest) (domain.DeleteTaskResponse, error) {
	userID := req.UserID
	taskID := req.TaskID

	// Get just the task list ID for authorization
	taskListID, err := s.taskRepo.GetTaskListIDForTask(taskID)
	if err != nil {
		return domain.DeleteTaskResponse{}, fmt.Errorf("task not found: %w", err)
	}

	// Verify the task belongs to this user (via its task list)
	if err := s.taskRepo.VerifyTaskListOwner(userID, taskListID); err != nil {
		return domain.DeleteTaskResponse{}, fmt.Errorf("task not found: %w", err)
	}

	// Fetch all tasks in the list to find subtasks that need to be cascaded
	allTasks, err := s.taskRepo.GetTasks(taskListID)
	if err != nil {
		return domain.DeleteTaskResponse{}, fmt.Errorf("failed to fetch tasks for list: %w", err)
	}

	var subtaskIDs []string

	// Identify subtasks
	for _, t := range allTasks {
		if t.Parent != nil && *t.Parent == taskID {
			subtaskIDs = append(subtaskIDs, t.ID)
		}
	}

	// Delete from Google Tasks API (Google doesn't care about order, but doing children first is safe)
	srv, err := s.getGoogleTaskService(ctx, userID)
	if err != nil {
		return domain.DeleteTaskResponse{}, fmt.Errorf("failed to get Google client: %w", err)
	}

	for _, id := range subtaskIDs {
		_ = srv.Tasks.Delete(taskListID, id).Do() // Ignore errors if already deleted
	}
	_ = srv.Tasks.Delete(taskListID, taskID).Do()

	// Delete from local database: explicitly delete CHILDREN FIRST to satisfy MySQL constraints
	if len(subtaskIDs) > 0 {
		if err := s.taskRepo.DeleteTasks(subtaskIDs); err != nil {
			return domain.DeleteTaskResponse{}, fmt.Errorf("failed to delete subtasks from database: %w", err)
		}
	}

	// Now it is safe to delete the PARENT
	if err := s.taskRepo.DeleteTask(taskID); err != nil {
		return domain.DeleteTaskResponse{}, fmt.Errorf("failed to delete parent task from database: %w", err)
	}

	return domain.DeleteTaskResponse{ID: taskID}, nil
}

func (s *service) DeleteTasks(ctx context.Context, req domain.DeleteTasksRequest) (domain.DeleteTasksResponse, error) {
	userID := req.UserID

	if len(req.TaskIDs) == 0 {
		return domain.DeleteTasksResponse{IDs: []string{}}, nil
	}

	// Group tasks by task list for ownership verification
	taskListMap := make(map[string][]string) // taskListID -> []taskID
	for _, taskID := range req.TaskIDs {
		taskListID, err := s.taskRepo.GetTaskListIDForTask(taskID)
		if err != nil {
			return domain.DeleteTasksResponse{}, fmt.Errorf("task not found: %s: %w", taskID, err)
		}
		taskListMap[taskListID] = append(taskListMap[taskListID], taskID)
	}

	var childIDs []string
	var parentIDs = req.TaskIDs

	// Verify ownership and find subtasks for each task list
	for taskListID, taskIDs := range taskListMap {
		if err := s.taskRepo.VerifyTaskListOwner(userID, taskListID); err != nil {
			return domain.DeleteTasksResponse{}, fmt.Errorf("task not found: %w", err)
		}

		// Fetch all tasks to locate subtasks to cascade delete
		allListTasks, err := s.taskRepo.GetTasks(taskListID)
		if err == nil {
			deletingMap := make(map[string]bool)
			for _, id := range taskIDs {
				deletingMap[id] = true
			}

			// Identify subtasks of the tasks we are deleting
			for _, t := range allListTasks {
				if t.Parent != nil && deletingMap[*t.Parent] {
					if !deletingMap[t.ID] { // Add if not already included
						childIDs = append(childIDs, t.ID)
						deletingMap[t.ID] = true
						// Also track this for Google API deletion
						taskListMap[taskListID] = append(taskListMap[taskListID], t.ID)
					}
				}
			}
		}
	}

	// Delete from Google Tasks API
	srv, err := s.getGoogleTaskService(ctx, userID)
	if err != nil {
		return domain.DeleteTasksResponse{}, fmt.Errorf("failed to get Google client: %w", err)
	}

	for taskListID, taskIDs := range taskListMap {
		for _, taskID := range taskIDs {
			_ = srv.Tasks.Delete(taskListID, taskID).Do()
		}
	}

	// Delete from local database: CHILDREN FIRST
	if len(childIDs) > 0 {
		if err := s.taskRepo.DeleteTasks(childIDs); err != nil {
			return domain.DeleteTasksResponse{}, fmt.Errorf("failed to delete subtasks from database: %w", err)
		}
	}

	// Delete from local database: PARENTS LAST
	if len(parentIDs) > 0 {
		if err := s.taskRepo.DeleteTasks(parentIDs); err != nil {
			return domain.DeleteTasksResponse{}, fmt.Errorf("failed to delete parent tasks from database: %w", err)
		}
	}

	// Combine IDs so the frontend knows exactly what was removed
	finalTasksToDelete := append(parentIDs, childIDs...)
	return domain.DeleteTasksResponse{IDs: finalTasksToDelete}, nil
}

// Private helper to handle the "Delete Old + Create New" dance
func (s *service) moveTask(ctx context.Context, userID uint, currentTask domain.Task, newListID string, req domain.UpdateTaskRequest) error {
	// Verify the user owns the destination list
	if err := s.taskRepo.VerifyTaskListOwner(userID, newListID); err != nil {
		return fmt.Errorf("destination task list not found: %w", err)
	}

	srv, err := s.getGoogleTaskService(ctx, userID)
	if err != nil {
		return err
	}

	// Merge current data with any updates in the request
	title := currentTask.Title
	if req.Title != nil {
		title = *req.Title
	}

	notes := currentTask.Notes
	if req.Notes != nil {
		notes = *req.Notes
	}

	// Default to CURRENT status, not "needsAction"
	// This ensures that if you just move a task without changing status, it stays completed/active
	status := currentTask.Status
	if req.Status != nil {
		status = *req.Status
	}

	// Create Google Object
	googleTask := &tasks.Task{
		Title:  title,
		Notes:  notes,
		Status: status,
	}
	if req.Due != nil {
		googleTask.Due = req.Due.Format(time.RFC3339)
	}

	// Insert into NEW List on Google
	newGTask, err := srv.Tasks.Insert(newListID, googleTask).Do()
	if err != nil {
		return fmt.Errorf("failed to create task in new list: %w", err)
	}

	// Delete from OLD List on Google
	// We do this after successful insert to prevent data loss if insert fails
	_ = srv.Tasks.Delete(currentTask.TaskListID, currentTask.ID).Do()

	// Update Database (Atomic Swap)
	// We delete the old record and create a new one because the Primary Key (Google ID) has changed.

	// Prepare new domain task
	newTask := domain.Task{
		ID:         newGTask.Id,
		TaskListID: newListID,
		Title:      newGTask.Title,
		Status:     newGTask.Status,
		Updated:    newGTask.Updated,
		Notes:      newGTask.Notes,
		// Carry over local-only fields
		Quadrant:     currentTask.Quadrant,
		DurationMins: currentTask.DurationMins,
		Date:         currentTask.Date, // Default to old date
	}

	// Apply overrides for local fields from request
	if req.Quadrant != nil {
		newTask.Quadrant = *req.Quadrant
	}
	if req.Date != nil {
		if req.Date.Valid {
			newTask.Date = &req.Date.Time
		} else {
			newTask.Date = nil
		}
	}

	// Transaction to swap them
	tx := s.taskRepo.BeginTx()

	// Delete the old task ID
	if err := tx.Where("id = ?", currentTask.ID).Delete(&domain.Task{}).Error; err != nil {
		tx.Rollback()
		return err
	}

	// Use Upsert (OnConflict) instead of Create
	// If 'newTask.ID' happens to collide with an existing record (zombie data/race condition),
	// this will overwrite it safely instead of crashing with UNIQUE constraint failed.
	if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&newTask).Error; err != nil {
		tx.Rollback()
		return err
	}

	return tx.Commit().Error
}

func (s *service) ReorderSubtasks(req domain.ReorderSubtasksRequest) (domain.ReorderSubtasksResponse, error) {
	if err := s.taskRepo.ReorderSubtasks(req.UserID, req.ParentTaskID, req.TaskIDs); err != nil {
		return domain.ReorderSubtasksResponse{}, err
	}
	return domain.ReorderSubtasksResponse{ParentTaskID: req.ParentTaskID}, nil
}

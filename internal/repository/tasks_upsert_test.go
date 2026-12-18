package repository

import (
	"testing"
	"time"

	"github.com/nickquirk/life-dashboard-server/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUpsertTasks_KeepsANewerEditOverAnOlderSync(t *testing.T) {
	repo, _ := newTaskRepo(t)
	// Ticked off here after the sync had already read Google
	require.NoError(t, repo.UpsertTasks([]domain.Task{{
		ID: "t1", TaskListID: "l1", Title: "Renamed", Status: "completed",
		Updated: "2026-12-18T10:00:05.000Z",
	}}))

	require.NoError(t, repo.UpsertTasks([]domain.Task{{
		ID: "t1", TaskListID: "l1", Title: "Old", Status: "needsAction",
		Updated: "2026-12-18T10:00:00.000Z",
	}}))

	got, err := repo.GetTaskByID("t1")
	require.NoError(t, err)
	assert.Equal(t, "Renamed", got.Title)
	assert.Equal(t, "completed", got.Status)
	assert.Equal(t, "2026-12-18T10:00:05.000Z", got.Updated)
}

func TestUpsertTasks_TakesANewerGoogleCopy(t *testing.T) {
	repo, _ := newTaskRepo(t)
	require.NoError(t, repo.UpsertTasks([]domain.Task{{
		ID: "t1", TaskListID: "l1", Title: "Old", Status: "needsAction",
		Updated: "2026-12-18T10:00:00.000Z",
	}}))

	require.NoError(t, repo.UpsertTasks([]domain.Task{{
		ID: "t1", TaskListID: "l1", Title: "Edited on phone", Status: "needsAction",
		Updated: "2026-12-18T11:00:00.000Z",
	}}))

	got, err := repo.GetTaskByID("t1")
	require.NoError(t, err)
	assert.Equal(t, "Edited on phone", got.Title)
	assert.Equal(t, "2026-12-18T11:00:00.000Z", got.Updated)
}

func TestMarkTasksCompletedExcluding_SparesTasksCreatedAfterTheRead(t *testing.T) {
	repo, _ := newTaskRepo(t)
	require.NoError(t, repo.UpsertTasks([]domain.Task{
		// Created and edited just now, then completed in Google: still marked
		{ID: "gone", TaskListID: "l1", Status: "needsAction", Updated: "2026-12-18T10:00:00.000Z"},
	}))
	readAt := time.Now()
	// Created here while the sync was reading Google
	require.NoError(t, repo.UpsertTasks([]domain.Task{
		{ID: "new", TaskListID: "l1", Status: "needsAction", Updated: "2026-12-18T10:00:01.000Z"},
	}))

	require.NoError(t, repo.MarkTasksCompletedExcluding("l1", nil, readAt))

	gone, err := repo.GetTaskByID("gone")
	require.NoError(t, err)
	assert.Equal(t, "completed", gone.Status)
	fresh, err := repo.GetTaskByID("new")
	require.NoError(t, err)
	assert.Equal(t, "needsAction", fresh.Status)
}

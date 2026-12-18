package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/nickquirk/life-dashboard-server/internal/testutil/mocks"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestSaveSyncedTasks_Retries(t *testing.T) {
	deadlock := &mysql.MySQLError{Number: 1213, Message: "Deadlock found"}
	other := errors.New("boom")

	tests := []struct {
		name         string
		errs         []error // one per attempt
		wantErr      error
		wantAttempts int
	}{
		{"deadlock then success", []error{deadlock, nil}, nil, 2},
		{"gives up after the last attempt", []error{deadlock, deadlock, deadlock}, deadlock, maxSyncAttempts},
		{"other errors aren't retried", []error{other}, other, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			require.NoError(t, err)
			// One connection, so an attempt that didn't roll back would block the next
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)

			attempts := 0
			repo := &mocks.MockTaskRepository{
				BeginTxFunc: func() *gorm.DB { return db.Begin() },
				MarkTasksCompletedExcludingFunc: func(string, []string, time.Time) error {
					attempts++
					return tt.errs[attempts-1]
				},
			}
			s := &service{taskRepo: repo}

			err = s.saveSyncedTasks(context.Background(), "list", nil, nil, time.Now())
			assert.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantAttempts, attempts)
		})
	}
}

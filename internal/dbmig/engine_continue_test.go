package dbmig

import (
	"context"
	"errors"
	"testing"

	"auto-dba/internal/store"
)

func TestSkipOnContinue(t *testing.T) {
	if !skipOnContinue(store.StatusCompleted) || !skipOnContinue(store.StatusFailed) {
		t.Fatal("completed and failed should be skipped")
	}
	if skipOnContinue(store.StatusPending) || skipOnContinue(store.StatusRunning) {
		t.Fatal("pending and running should continue")
	}
	objs := []store.MigrationObject{
		{Status: store.StatusCompleted},
		{Status: store.StatusFailed},
	}
	if hasContinuableMigrationObjects(objs) {
		t.Fatal("only finished objects")
	}
	objs = append(objs, store.MigrationObject{Status: store.StatusPending})
	if !hasContinuableMigrationObjects(objs) {
		t.Fatal("pending object should be continuable")
	}
	failedN, doneN := migrationObjectCounts(objs)
	if failedN != 1 || doneN != 1 {
		t.Fatalf("counts failed=%d done=%d", failedN, doneN)
	}
}

func TestMigrationInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if migrationInterrupted(context.DeadlineExceeded, ctx) {
		t.Fatal("table timeout is a failure of that table")
	}
	if !migrationInterrupted(context.Canceled, context.Background()) {
		t.Fatal("cancel should stop without blaming the SQL")
	}
	if migrationInterrupted(errors.New("目标表已存在"), context.Background()) {
		t.Fatal("sql error is not an interrupt")
	}
}

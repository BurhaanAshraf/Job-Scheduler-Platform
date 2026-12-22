package repository

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/BurhaanAshraf/job-scheduler-platform/internal/apikey"
	"github.com/google/uuid"
)

func testCronTemplate(t *testing.T) json.RawMessage {
	t.Helper()
	cb := "https://example.com/hook"
	tpl, _ := json.Marshal(map[string]any{
		"type":         "cron-coverage",
		"payload":      map[string]any{"a": 1},
		"max_attempts": 2,
		"callback_url": cb,
	})
	return tpl
}

func stubNextRun(_ string, from time.Time) (time.Time, error) {
	return from.Add(time.Minute), nil
}

func TestCronCreateAndListDue(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	repo := NewCronJobRepository(pool)
	var cronIDs []int64
	t.Cleanup(func() {
		for _, id := range cronIDs {
			_, _ = pool.Exec(context.Background(), `DELETE FROM jobs WHERE idempotency_key LIKE 'cron:' || $1 || ':%'`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM cron_jobs WHERE id = $1`, id)
		}
	})

	due, err := repo.Create(ctx, CreateCronJobInput{
		CronExpression: "*/1 * * * *",
		JobTemplate:    testCronTemplate(t),
		NextRunAt:      time.Now().UTC().Add(-time.Minute),
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	cronIDs = append(cronIDs, due.ID)
	if due.ID == 0 || !due.Enabled {
		t.Fatalf("bad created job: %+v", due)
	}

	// Future + disabled jobs are not due.
	future, err := repo.Create(ctx, CreateCronJobInput{
		CronExpression: "*/1 * * * *",
		JobTemplate:    testCronTemplate(t),
		NextRunAt:      time.Now().UTC().Add(time.Hour),
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("Create future: %v", err)
	}
	cronIDs = append(cronIDs, future.ID)
	disabled, err := repo.Create(ctx, CreateCronJobInput{
		CronExpression: "*/1 * * * *",
		JobTemplate:    testCronTemplate(t),
		NextRunAt:      time.Now().UTC().Add(-time.Minute),
		Enabled:        false,
	})
	if err != nil {
		t.Fatalf("Create disabled: %v", err)
	}
	cronIDs = append(cronIDs, disabled.ID)

	listed, err := repo.ListDue(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("ListDue: %v", err)
	}
	seenDue, seenDisabled := false, false
	for _, c := range listed {
		if c.ID == due.ID {
			seenDue = true
		}
		if c.ID == disabled.ID {
			seenDisabled = true
		}
	}
	if !seenDue {
		t.Fatal("due job missing from ListDue")
	}
	if seenDisabled {
		t.Fatal("disabled job must not be listed as due")
	}

	// Disable the due job: disappears + UpdateEnabled path covered.
	if err := repo.UpdateEnabled(ctx, due.ID, false); err != nil {
		t.Fatalf("UpdateEnabled: %v", err)
	}
	if err := repo.UpdateEnabled(ctx, 987654321, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestCreateDueInstance(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	repo := NewCronJobRepository(pool)
	var cronIDs []int64
	t.Cleanup(func() {
		for _, id := range cronIDs {
			_, _ = pool.Exec(context.Background(), `DELETE FROM jobs WHERE idempotency_key LIKE 'cron:' || $1 || ':%'`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM cron_jobs WHERE id = $1`, id)
		}
	})

	cron, err := repo.Create(ctx, CreateCronJobInput{
		CronExpression: "*/1 * * * *",
		JobTemplate:    testCronTemplate(t),
		NextRunAt:      time.Now().UTC().Add(-time.Minute),
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	cronIDs = append(cronIDs, cron.ID)

	inst, created, err := repo.CreateDueInstance(ctx, cron.ID, time.Now().UTC(), stubNextRun)
	if err != nil {
		t.Fatalf("CreateDueInstance: %v", err)
	}
	if !created {
		t.Fatal("expected instance creation")
	}
	if inst.Type != "cron-coverage" || inst.MaxAttempts != 2 {
		t.Fatalf("bad instance: %+v", inst)
	}

	// Second tick immediately: next_run_at advanced, nothing due.
	if _, created, err := repo.CreateDueInstance(ctx, cron.ID, time.Now().UTC(), stubNextRun); err != nil || created {
		t.Fatalf("expected skip, got created=%v err=%v", created, err)
	}

	// Unknown id: clean skip.
	if _, created, err := repo.CreateDueInstance(ctx, 987654321, time.Now().UTC(), stubNextRun); err != nil || created {
		t.Fatalf("expected skip for unknown id, got created=%v err=%v", created, err)
	}
}

func TestCreateDueInstanceBadTemplate(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	repo := NewCronJobRepository(pool)
	var cronIDs []int64
	t.Cleanup(func() {
		for _, id := range cronIDs {
			_, _ = pool.Exec(context.Background(), `DELETE FROM jobs WHERE idempotency_key LIKE 'cron:' || $1 || ':%'`, id)
			_, _ = pool.Exec(context.Background(), `DELETE FROM cron_jobs WHERE id = $1`, id)
		}
	})

	cron, err := repo.Create(ctx, CreateCronJobInput{
		CronExpression: "*/1 * * * *",
		JobTemplate:    json.RawMessage(`{"type":"","payload":null,"max_attempts":0}`),
		NextRunAt:      time.Now().UTC().Add(-time.Minute),
		Enabled:        true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	cronIDs = append(cronIDs, cron.ID)
	if _, _, err := repo.CreateDueInstance(ctx, cron.ID, time.Now().UTC(), stubNextRun); err == nil {
		t.Fatal("expected template validation error, got nil")
	}
}

func TestCronJobPropagatesAPIKeyIDToSpawnedJob(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	cronRepo := NewCronJobRepository(pool)
	jobRepo := NewJobRepository(pool)

	_, hashed, err := apikey.Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	apiKeyID := uuid.New()
	if _, err := pool.Exec(
		ctx,
		`INSERT INTO api_keys (id, client_name, hashed_key, created_at) VALUES ($1, $2, $3, now())`,
		apiKeyID,
		"cron-owner-test",
		hashed,
	); err != nil {
		t.Fatalf("insert api key: %v", err)
	}

	var cronID int64
	t.Cleanup(func() {
		if cronID != 0 {
			_, _ = pool.Exec(context.Background(), `DELETE FROM jobs WHERE idempotency_key LIKE 'cron:' || $1 || ':%'`, cronID)
			_, _ = pool.Exec(context.Background(), `DELETE FROM cron_jobs WHERE id = $1`, cronID)
		}
		_, _ = pool.Exec(context.Background(), `DELETE FROM api_keys WHERE id = $1`, apiKeyID)
	})

	createdCron, err := cronRepo.Create(ctx, CreateCronJobInput{
		CronExpression: "*/1 * * * *",
		JobTemplate:    testCronTemplate(t),
		NextRunAt:      time.Now().UTC().Add(-time.Minute),
		Enabled:        true,
		APIKeyID:       &apiKeyID,
	})
	if err != nil {
		t.Fatalf("Create cron: %v", err)
	}
	cronID = createdCron.ID
	if createdCron.APIKeyID == nil || *createdCron.APIKeyID != apiKeyID {
		t.Fatalf("created cron APIKeyID = %v, want %s", createdCron.APIKeyID, apiKeyID)
	}

	inst, created, err := cronRepo.CreateDueInstance(ctx, cronID, time.Now().UTC(), stubNextRun)
	if err != nil {
		t.Fatalf("CreateDueInstance: %v", err)
	}
	if !created {
		t.Fatal("expected due instance to be created")
	}
	if inst.APIKeyID == nil || *inst.APIKeyID != apiKeyID {
		t.Fatalf("instance APIKeyID = %v, want %s", inst.APIKeyID, apiKeyID)
	}

	job, err := jobRepo.GetByID(ctx, inst.ID)
	if err != nil {
		t.Fatalf("GetByID spawned job: %v", err)
	}
	if job.APIKeyID == nil || *job.APIKeyID != apiKeyID {
		t.Fatalf("spawned job APIKeyID = %v, want %s", job.APIKeyID, apiKeyID)
	}

	// Ensure Job JSON serialization omits api_key_id to preserve public API schema.
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatalf("marshal job: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal job: %v", err)
	}
	if _, exists := m["api_key_id"]; exists {
		t.Fatalf("Job JSON must not expose api_key_id: %s", string(raw))
	}
}

package worker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BurhaanAshraf/job-scheduler-platform/internal/apikey"
	"github.com/BurhaanAshraf/job-scheduler-platform/internal/crypto"
	"github.com/BurhaanAshraf/job-scheduler-platform/internal/executor"
	"github.com/BurhaanAshraf/job-scheduler-platform/internal/repository"
	"github.com/BurhaanAshraf/job-scheduler-platform/internal/stream"
	"github.com/BurhaanAshraf/job-scheduler-platform/internal/validator"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

func setupSigningTestDeps(t *testing.T) (*pgxpool.Pool, *redis.Client, *crypto.Cipher) {
	t.Helper()

	dsn := os.Getenv("JOB_SCHEDULER_DB_DSN")
	if dsn == "" {
		t.Fatal("JOB_SCHEDULER_DB_DSN is required")
	}
	redisAddr := os.Getenv("REDIS_ADDR")
	if redisAddr == "" {
		t.Fatal("REDIS_ADDR is required")
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("db ping: %v", err)
	}

	redisClient := redis.NewClient(&redis.Options{Addr: redisAddr})
	t.Cleanup(func() { _ = redisClient.Close() })
	if err := redisClient.Ping(ctx).Err(); err != nil {
		t.Fatalf("redis ping: %v", err)
	}

	if err := redisClient.Del(
		ctx,
		stream.ReadyStream,
		stream.ScheduledSet,
		stream.ScheduledPayloads,
		stream.DeadLetterStream,
	).Err(); err != nil {
		t.Fatalf("clean redis: %v", err)
	}
	if err := stream.EnsureConsumerGroup(ctx, redisClient); err != nil {
		t.Fatalf("EnsureConsumerGroup: %v", err)
	}

	cipher, err := crypto.NewCipherFromHex(strings.Repeat("42", crypto.KeySize))
	if err != nil {
		t.Fatalf("NewCipherFromHex: %v", err)
	}

	return pool, redisClient, cipher
}

func insertSigningTestAPIKey(
	t *testing.T,
	pool *pgxpool.Pool,
	clientName string,
	encryptedSecret []byte,
	revokedAt *time.Time,
) uuid.UUID {
	t.Helper()

	_, hashed, err := apikey.Generate()
	if err != nil {
		t.Fatalf("apikey.Generate: %v", err)
	}
	keyID := uuid.New()
	_, err = pool.Exec(
		context.Background(),
		`INSERT INTO api_keys (id, client_name, hashed_key, encrypted_signing_secret, created_at, revoked_at)
		 VALUES ($1, $2, $3, $4, now(), $5)`,
		keyID,
		clientName,
		hashed,
		encryptedSecret,
		revokedAt,
	)
	if err != nil {
		t.Fatalf("insert api key: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM api_keys WHERE id = $1`, keyID)
	})
	return keyID
}

func cleanupTestJob(t *testing.T, pool *pgxpool.Pool, jobID uuid.UUID) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM job_executions WHERE job_id = $1`, jobID)
		_, _ = pool.Exec(context.Background(), `DELETE FROM jobs WHERE id = $1`, jobID)
	})
}

func TestProcessor_Process_PerKeyExactByteHMACSigningAndIsolation(t *testing.T) {
	ctx := context.Background()
	pool, redisClient, cipher := setupSigningTestDeps(t)

	secretA, err := apikey.GenerateSigningSecret()
	if err != nil {
		t.Fatalf("GenerateSigningSecret A: %v", err)
	}
	secretB, err := apikey.GenerateSigningSecret()
	if err != nil {
		t.Fatalf("GenerateSigningSecret B: %v", err)
	}

	encA, err := cipher.Encrypt([]byte(secretA))
	if err != nil {
		t.Fatalf("Encrypt A: %v", err)
	}
	encB, err := cipher.Encrypt([]byte(secretB))
	if err != nil {
		t.Fatalf("Encrypt B: %v", err)
	}

	keyA := insertSigningTestAPIKey(t, pool, "tenant-a", encA, nil)
	keyB := insertSigningTestAPIKey(t, pool, "tenant-b", encB, nil)

	type captured struct {
		body []byte
		ts   string
		sig  string
	}
	var (
		mu       sync.Mutex
		captures []captured
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		mu.Lock()
		captures = append(captures, captured{
			body: body,
			ts:   r.Header.Get(executor.HeaderSchedulerTimestamp),
			sig:  r.Header.Get(executor.HeaderSchedulerSignature),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	jobRepo := repository.NewJobRepository(pool)
	execRepo := repository.NewJobExecutionRepository(pool)
	apiKeyRepo := repository.NewAPIKeyRepository(pool)

	fixedNow := time.Unix(1766388100, 0).UTC()
	processor := NewProcessor(
		jobRepo,
		execRepo,
		redisClient,
		executor.NewHTTPExecutor(),
		validator.Config{AllowPrivateIPs: true},
	).WithAPIKeyRepository(apiKeyRepo).
		WithSigningCipher(cipher).
		WithClock(func() time.Time { return fixedNow })

	// Deliberately non-canonical whitespace JSON to verify exact wire bytes are signed.
	rawPayloadA := []byte(`{  "job_id": "job_a",   "tenant": "A" }`)
	rawPayloadB := []byte(`{  "job_id": "job_b",   "tenant": "B" }`)
	cbURL := server.URL

	jobIDA, err := jobRepo.Create(ctx, repository.CreateJobInput{
		Type:           "replay",
		Payload:        json.RawMessage(rawPayloadA),
		RunAt:          fixedNow,
		MaxAttempts:    3,
		IdempotencyKey: "sig-iso-a-" + uuid.NewString(),
		CallbackURL:    &cbURL,
		APIKeyID:       &keyA,
	})
	if err != nil {
		t.Fatalf("create job A: %v", err)
	}
	cleanupTestJob(t, pool, jobIDA)

	jobIDB, err := jobRepo.Create(ctx, repository.CreateJobInput{
		Type:           "replay",
		Payload:        json.RawMessage(rawPayloadB),
		RunAt:          fixedNow,
		MaxAttempts:    3,
		IdempotencyKey: "sig-iso-b-" + uuid.NewString(),
		CallbackURL:    &cbURL,
		APIKeyID:       &keyB,
	})
	if err != nil {
		t.Fatalf("create job B: %v", err)
	}
	cleanupTestJob(t, pool, jobIDB)

	for _, tc := range []struct {
		jobID   uuid.UUID
		payload []byte
	}{
		{jobIDA, rawPayloadA},
		{jobIDB, rawPayloadB},
	} {
		if _, err := stream.EnqueueDue(ctx, redisClient, tc.jobID.String(), tc.payload, 1); err != nil {
			t.Fatalf("EnqueueDue %s: %v", tc.jobID, err)
		}
		msgs, err := stream.ReadNext(ctx, redisClient, "sig-worker-"+uuid.NewString())
		if err != nil || len(msgs) != 1 {
			t.Fatalf("ReadNext %s: msgs=%d err=%v", tc.jobID, len(msgs), err)
		}
		if err := processor.Process(ctx, msgs[0]); err != nil {
			t.Fatalf("Process %s: %v", tc.jobID, err)
		}
	}

	if len(captures) != 2 {
		t.Fatalf("expected 2 deliveries, got %d", len(captures))
	}

	// Capture 0 (tenant A): exact bytes, valid under secretA, rejected under secretB.
	if string(captures[0].body) != string(rawPayloadA) {
		t.Fatalf("capture A body = %q, want %q", captures[0].body, rawPayloadA)
	}
	if err := executor.VerifyWebhookSignature([]byte(secretA), captures[0].ts, captures[0].sig, captures[0].body, fixedNow, executor.DefaultMaxWebhookSkew); err != nil {
		t.Fatalf("tenant A signature failed under secretA: %v", err)
	}
	if err := executor.VerifyWebhookSignature([]byte(secretB), captures[0].ts, captures[0].sig, captures[0].body, fixedNow, executor.DefaultMaxWebhookSkew); err == nil {
		t.Fatal("tenant A signature unexpectedly verified under secretB")
	}

	// Capture 1 (tenant B): exact bytes, valid under secretB, rejected under secretA.
	if string(captures[1].body) != string(rawPayloadB) {
		t.Fatalf("capture B body = %q, want %q", captures[1].body, rawPayloadB)
	}
	if err := executor.VerifyWebhookSignature([]byte(secretB), captures[1].ts, captures[1].sig, captures[1].body, fixedNow, executor.DefaultMaxWebhookSkew); err != nil {
		t.Fatalf("tenant B signature failed under secretB: %v", err)
	}
	if err := executor.VerifyWebhookSignature([]byte(secretA), captures[1].ts, captures[1].sig, captures[1].body, fixedNow, executor.DefaultMaxWebhookSkew); err == nil {
		t.Fatal("tenant B signature unexpectedly verified under secretA")
	}
}

func TestProcessor_Process_FreshTimestampPerRetry(t *testing.T) {
	ctx := context.Background()
	pool, redisClient, cipher := setupSigningTestDeps(t)

	secret, err := apikey.GenerateSigningSecret()
	if err != nil {
		t.Fatalf("GenerateSigningSecret: %v", err)
	}
	encSecret, err := cipher.Encrypt([]byte(secret))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	keyID := insertSigningTestAPIKey(t, pool, "retry-ts-tenant", encSecret, nil)

	var (
		mu         sync.Mutex
		timestamps []string
		signatures []string
		bodies     [][]byte
		attemptNum atomic.Int32
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		timestamps = append(timestamps, r.Header.Get(executor.HeaderSchedulerTimestamp))
		signatures = append(signatures, r.Header.Get(executor.HeaderSchedulerSignature))
		bodies = append(bodies, body)
		mu.Unlock()

		if attemptNum.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	jobRepo := repository.NewJobRepository(pool)
	execRepo := repository.NewJobExecutionRepository(pool)
	apiKeyRepo := repository.NewAPIKeyRepository(pool)

	clockTime := time.Unix(1766388200, 0).UTC()
	var clockMu sync.Mutex

	processor := NewProcessor(
		jobRepo,
		execRepo,
		redisClient,
		executor.NewHTTPExecutor(),
		validator.Config{AllowPrivateIPs: true},
	).WithAPIKeyRepository(apiKeyRepo).
		WithSigningCipher(cipher).
		WithClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return clockTime
		})

	payload := []byte(`{"job_id":"retry_ts_1"}`)
	cbURL := server.URL
	jobID, err := jobRepo.Create(ctx, repository.CreateJobInput{
		Type:           "replay",
		Payload:        json.RawMessage(payload),
		RunAt:          clockTime,
		MaxAttempts:    3,
		IdempotencyKey: "fresh-ts-" + uuid.NewString(),
		CallbackURL:    &cbURL,
		APIKeyID:       &keyID,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	cleanupTestJob(t, pool, jobID)

	// Attempt 1 (fails with 500 -> schedules retry with generation 2).
	if _, err := stream.EnqueueDue(ctx, redisClient, jobID.String(), payload, 1); err != nil {
		t.Fatalf("EnqueueDue attempt 1: %v", err)
	}
	msgs, err := stream.ReadNext(ctx, redisClient, "fresh-ts-w1-"+uuid.NewString())
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ReadNext attempt 1: msgs=%d err=%v", len(msgs), err)
	}
	if err := processor.Process(ctx, msgs[0]); err == nil {
		t.Fatal("expected attempt 1 to fail")
	}

	// Advance clock by 30 seconds before retry attempt 2.
	t2 := clockTime.Add(30 * time.Second)
	clockMu.Lock()
	clockTime = t2
	clockMu.Unlock()

	if _, err := stream.EnqueueDue(ctx, redisClient, jobID.String(), payload, 2); err != nil {
		t.Fatalf("EnqueueDue attempt 2: %v", err)
	}
	msgs, err = stream.ReadNext(ctx, redisClient, "fresh-ts-w2-"+uuid.NewString())
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ReadNext attempt 2: msgs=%d err=%v", len(msgs), err)
	}
	if err := processor.Process(ctx, msgs[0]); err != nil {
		t.Fatalf("Process attempt 2: %v", err)
	}

	if len(timestamps) != 2 {
		t.Fatalf("expected 2 callback deliveries, got %d", len(timestamps))
	}
	if timestamps[0] == timestamps[1] {
		t.Fatalf("expected fresh timestamp on retry, both were %q", timestamps[0])
	}
	if timestamps[0] != "1766388200" || timestamps[1] != "1766388230" {
		t.Fatalf("unexpected timestamps: %v", timestamps)
	}
	if signatures[0] == signatures[1] {
		t.Fatal("expected distinct signatures for distinct timestamps")
	}
	if err := executor.VerifyWebhookSignature([]byte(secret), timestamps[0], signatures[0], bodies[0], time.Unix(1766388200, 0).UTC(), executor.DefaultMaxWebhookSkew); err != nil {
		t.Fatalf("attempt 1 signature invalid: %v", err)
	}
	if err := executor.VerifyWebhookSignature([]byte(secret), timestamps[1], signatures[1], bodies[1], t2, executor.DefaultMaxWebhookSkew); err != nil {
		t.Fatalf("attempt 2 signature invalid: %v", err)
	}
}

func TestProcessor_Process_RevokedAPIKeyFailsClosedPermanently(t *testing.T) {
	ctx := context.Background()
	pool, redisClient, cipher := setupSigningTestDeps(t)

	// Store intentionally corrupted ciphertext as well to prove revoked key
	// short-circuits BEFORE any decryption attempt occurs.
	corruptedCiphertext := []byte{0x01, 0x00, 0x00}
	revokedAt := time.Now().UTC().Add(-time.Minute)
	revokedKeyID := insertSigningTestAPIKey(t, pool, "revoked-tenant", corruptedCiphertext, &revokedAt)

	var callbackHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callbackHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	jobRepo := repository.NewJobRepository(pool)
	execRepo := repository.NewJobExecutionRepository(pool)
	apiKeyRepo := repository.NewAPIKeyRepository(pool)

	processor := NewProcessor(
		jobRepo,
		execRepo,
		redisClient,
		executor.NewHTTPExecutor(),
		validator.Config{AllowPrivateIPs: true},
	).WithAPIKeyRepository(apiKeyRepo).WithSigningCipher(cipher)

	payload := []byte(`{"job_id":"revoked_job_1"}`)
	cbURL := server.URL
	jobID, err := jobRepo.Create(ctx, repository.CreateJobInput{
		Type:           "replay",
		Payload:        json.RawMessage(payload),
		RunAt:          time.Now().UTC(),
		MaxAttempts:    4, // Must NOT retry despite remaining attempts!
		IdempotencyKey: "revoked-key-test-" + uuid.NewString(),
		CallbackURL:    &cbURL,
		APIKeyID:       &revokedKeyID,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	cleanupTestJob(t, pool, jobID)

	if _, err := stream.EnqueueDue(ctx, redisClient, jobID.String(), payload, 1); err != nil {
		t.Fatalf("EnqueueDue: %v", err)
	}
	msgs, err := stream.ReadNext(ctx, redisClient, "revoked-worker-"+uuid.NewString())
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ReadNext: msgs=%d err=%v", len(msgs), err)
	}

	err = processor.Process(ctx, msgs[0])
	if err == nil {
		t.Fatal("expected error for revoked API key")
	}
	if !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("expected revoked error message, got %v", err)
	}
	if callbackHits.Load() != 0 {
		t.Fatalf("expected 0 callback hits for revoked key, got %d", callbackHits.Load())
	}

	// Job must be permanently dead-lettered immediately on attempt 1 (not rescheduled).
	job, err := jobRepo.GetByID(ctx, jobID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if job.Status != repository.StatusDead {
		t.Fatalf("job status = %q, want %q", job.Status, repository.StatusDead)
	}
	if job.Attempts != 1 {
		t.Fatalf("job attempts = %d, want 1 (non-retryable)", job.Attempts)
	}
	if job.LastError == nil || !strings.Contains(*job.LastError, "revoked") {
		t.Fatalf("expected last_error mentioning revoked, got %v", job.LastError)
	}

	if _, err := redisClient.ZScore(ctx, stream.ScheduledSet, jobID.String()).Result(); err != redis.Nil {
		t.Fatalf("revoked job must not be scheduled for retry; ZScore err=%v", err)
	}
}

func TestProcessor_Process_FailsClosedWhenCipherMissingOrWrongKey(t *testing.T) {
	ctx := context.Background()
	pool, redisClient, cipher := setupSigningTestDeps(t)

	secret, err := apikey.GenerateSigningSecret()
	if err != nil {
		t.Fatalf("GenerateSigningSecret: %v", err)
	}
	encSecret, err := cipher.Encrypt([]byte(secret))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	keyID := insertSigningTestAPIKey(t, pool, "missing-cipher-tenant", encSecret, nil)

	var callbackHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callbackHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	jobRepo := repository.NewJobRepository(pool)
	execRepo := repository.NewJobExecutionRepository(pool)
	apiKeyRepo := repository.NewAPIKeyRepository(pool)

	wrongCipher, err := crypto.NewCipherFromHex(strings.Repeat("99", crypto.KeySize))
	if err != nil {
		t.Fatalf("NewCipherFromHex wrong: %v", err)
	}

	for _, tc := range []struct {
		name   string
		cipher *crypto.Cipher
	}{
		{name: "nil cipher", cipher: nil},
		{name: "wrong cipher key", cipher: wrongCipher},
	} {
		t.Run(tc.name, func(t *testing.T) {
			processor := NewProcessor(
				jobRepo,
				execRepo,
				redisClient,
				executor.NewHTTPExecutor(),
				validator.Config{AllowPrivateIPs: true},
			).WithAPIKeyRepository(apiKeyRepo).WithSigningCipher(tc.cipher)

			payload := []byte(`{"job_id":"fail_closed"}`)
			cbURL := server.URL
			jobID, err := jobRepo.Create(ctx, repository.CreateJobInput{
				Type:           "replay",
				Payload:        json.RawMessage(payload),
				RunAt:          time.Now().UTC(),
				MaxAttempts:    1,
				IdempotencyKey: "fail-closed-" + uuid.NewString(),
				CallbackURL:    &cbURL,
				APIKeyID:       &keyID,
			})
			if err != nil {
				t.Fatalf("create job: %v", err)
			}
			cleanupTestJob(t, pool, jobID)

			if _, err := stream.EnqueueDue(ctx, redisClient, jobID.String(), payload, 1); err != nil {
				t.Fatalf("EnqueueDue: %v", err)
			}
			msgs, err := stream.ReadNext(ctx, redisClient, "fc-worker-"+uuid.NewString())
			if err != nil || len(msgs) != 1 {
				t.Fatalf("ReadNext: msgs=%d err=%v", len(msgs), err)
			}

			if err := processor.Process(ctx, msgs[0]); err == nil {
				t.Fatal("expected Process to fail closed")
			}
			if callbackHits.Load() != 0 {
				t.Fatalf("must never downgrade to unsigned callback; hits=%d", callbackHits.Load())
			}
		})
	}
}

func TestProcessor_Process_LegacyUnsignedAPIKeyDeliversWithoutSignature(t *testing.T) {
	ctx := context.Background()
	pool, redisClient, _ := setupSigningTestDeps(t)

	// Legacy API key without encrypted_signing_secret (NULL).
	legacyKeyID := insertSigningTestAPIKey(t, pool, "legacy-unsigned-tenant", nil, nil)

	var (
		gotTS  string
		gotSig string
		hits   atomic.Int32
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotTS = r.Header.Get(executor.HeaderSchedulerTimestamp)
		gotSig = r.Header.Get(executor.HeaderSchedulerSignature)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	jobRepo := repository.NewJobRepository(pool)
	execRepo := repository.NewJobExecutionRepository(pool)
	apiKeyRepo := repository.NewAPIKeyRepository(pool)

	processor := NewProcessor(
		jobRepo,
		execRepo,
		redisClient,
		executor.NewHTTPExecutor(),
		validator.Config{AllowPrivateIPs: true},
	).WithAPIKeyRepository(apiKeyRepo)

	payload := []byte(`{"job_id":"legacy_1"}`)
	cbURL := server.URL
	jobID, err := jobRepo.Create(ctx, repository.CreateJobInput{
		Type:           "email",
		Payload:        json.RawMessage(payload),
		RunAt:          time.Now().UTC(),
		MaxAttempts:    2,
		IdempotencyKey: "legacy-unsigned-" + uuid.NewString(),
		CallbackURL:    &cbURL,
		APIKeyID:       &legacyKeyID,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	cleanupTestJob(t, pool, jobID)

	if _, err := stream.EnqueueDue(ctx, redisClient, jobID.String(), payload, 1); err != nil {
		t.Fatalf("EnqueueDue: %v", err)
	}
	msgs, err := stream.ReadNext(ctx, redisClient, "legacy-worker-"+uuid.NewString())
	if err != nil || len(msgs) != 1 {
		t.Fatalf("ReadNext: msgs=%d err=%v", len(msgs), err)
	}

	if err := processor.Process(ctx, msgs[0]); err != nil {
		t.Fatalf("Process legacy key: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 callback hit, got %d", hits.Load())
	}
	if gotTS != "" || gotSig != "" {
		t.Fatalf("expected unsigned callback for legacy key, got ts=%q sig=%q", gotTS, gotSig)
	}
}

package repository

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/BurhaanAshraf/job-scheduler-platform/internal/apikey"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("JOB_SCHEDULER_DB_DSN")
	if dsn == "" {
		t.Skip("JOB_SCHEDULER_DB_DSN is required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	return pool
}

func TestGetAPIKeyByHash(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	repo := &JobRepository{pool: pool}

	raw, hashed, err := apikey.Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if raw == "" || hashed == "" {
		t.Fatal("empty key material")
	}

	var id string
	err = pool.QueryRow(ctx, `INSERT INTO api_keys (id, client_name, hashed_key, created_at) VALUES (gen_random_uuid(), $1, $2, now()) RETURNING id`,
		"coverage-test", hashed).Scan(&id)
	if err != nil {
		t.Fatalf("insert: %v", err)
	}

	got, err := repo.GetAPIKeyByHash(ctx, hashed)
	if err != nil {
		t.Fatalf("GetAPIKeyByHash: %v", err)
	}
	if got.ClientName != "coverage-test" || got.HashedKey != hashed {
		t.Fatalf("unexpected key: %+v", got)
	}

	if _, err := repo.GetAPIKeyByHash(ctx, "no-such-hash"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	_, _ = pool.Exec(ctx, `DELETE FROM api_keys WHERE id = $1`, id)
}

func TestAPIKeyRepository_GetAPIKeyByIDAndEncryptedSecret(t *testing.T) {
	ctx := context.Background()
	pool := testPool(t)
	apiKeyRepo := NewAPIKeyRepository(pool)

	_, hashed, err := apikey.Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	encryptedSecret := []byte{0x01, 0x02, 0x03, 0x04, 0x05}
	keyID := uuid.New()

	_, err = pool.Exec(
		ctx,
		`INSERT INTO api_keys (id, client_name, hashed_key, encrypted_signing_secret, created_at)
		 VALUES ($1, $2, $3, $4, now())`,
		keyID,
		"signing-secret-test",
		hashed,
		encryptedSecret,
	)
	if err != nil {
		t.Fatalf("insert api key: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM api_keys WHERE id = $1`, keyID)
	})

	byID, err := apiKeyRepo.GetAPIKeyByID(ctx, keyID)
	if err != nil {
		t.Fatalf("GetAPIKeyByID: %v", err)
	}
	if byID.ID != keyID || byID.ClientName != "signing-secret-test" {
		t.Fatalf("unexpected key: %+v", byID)
	}
	if !bytes.Equal(byID.EncryptedSigningSecret, encryptedSecret) {
		t.Fatalf("EncryptedSigningSecret = %x, want %x", byID.EncryptedSigningSecret, encryptedSecret)
	}

	byHash, err := apiKeyRepo.GetAPIKeyByHash(ctx, hashed)
	if err != nil {
		t.Fatalf("GetAPIKeyByHash: %v", err)
	}
	if !bytes.Equal(byHash.EncryptedSigningSecret, encryptedSecret) {
		t.Fatalf("GetAPIKeyByHash EncryptedSigningSecret = %x, want %x", byHash.EncryptedSigningSecret, encryptedSecret)
	}

	if _, err := apiKeyRepo.GetAPIKeyByID(ctx, uuid.New()); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for unknown ID, got %v", err)
	}
}

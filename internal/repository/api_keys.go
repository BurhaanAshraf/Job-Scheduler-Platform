package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type APIKey struct {
	ID                     uuid.UUID  `json:"id"`
	ClientName             string     `json:"client_name"`
	HashedKey              string     `json:"-"`
	EncryptedSigningSecret []byte     `json:"-"`
	CreatedAt              time.Time  `json:"created_at"`
	RevokedAt              *time.Time `json:"revoked_at,omitempty"`
}

// APIKeyRepository manages reads against the api_keys table.
type APIKeyRepository struct {
	pool *pgxpool.Pool
}

// NewAPIKeyRepository constructs an APIKeyRepository backed by pool.
func NewAPIKeyRepository(pool *pgxpool.Pool) *APIKeyRepository {
	return &APIKeyRepository{pool: pool}
}

func (r *APIKeyRepository) GetAPIKeyByHash(ctx context.Context, hashedKey string) (*APIKey, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var key APIKey

	err := r.pool.QueryRow(
		ctx,
		`SELECT id, client_name, hashed_key, encrypted_signing_secret, created_at, revoked_at
		 FROM api_keys
		 WHERE hashed_key = $1`,
		hashedKey,
	).Scan(
		&key.ID,
		&key.ClientName,
		&key.HashedKey,
		&key.EncryptedSigningSecret,
		&key.CreatedAt,
		&key.RevokedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("failed to retrieve API key: %w", err)
	}

	return &key, nil
}

func (r *APIKeyRepository) GetAPIKeyByID(ctx context.Context, id uuid.UUID) (*APIKey, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	var key APIKey

	err := r.pool.QueryRow(
		ctx,
		`SELECT id, client_name, hashed_key, encrypted_signing_secret, created_at, revoked_at
		 FROM api_keys
		 WHERE id = $1`,
		id,
	).Scan(
		&key.ID,
		&key.ClientName,
		&key.HashedKey,
		&key.EncryptedSigningSecret,
		&key.CreatedAt,
		&key.RevokedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("failed to retrieve API key by ID: %w", err)
	}

	return &key, nil
}

// GetAPIKeyByHash preserves JobRepository's satisfaction of api.APIKeyStore.
func (r *JobRepository) GetAPIKeyByHash(ctx context.Context, hashedKey string) (*APIKey, error) {
	return NewAPIKeyRepository(r.pool).GetAPIKeyByHash(ctx, hashedKey)
}

// GetAPIKeyByID delegates to APIKeyRepository using the JobRepository's pool.
func (r *JobRepository) GetAPIKeyByID(ctx context.Context, id uuid.UUID) (*APIKey, error) {
	return NewAPIKeyRepository(r.pool).GetAPIKeyByID(ctx, id)
}

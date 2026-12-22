package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/BurhaanAshraf/job-scheduler-platform/internal/apikey"
	"github.com/BurhaanAshraf/job-scheduler-platform/internal/config"
	"github.com/BurhaanAshraf/job-scheduler-platform/internal/crypto"
	"github.com/BurhaanAshraf/job-scheduler-platform/internal/db"
	"github.com/google/uuid"
)

func main() {
	clientName := flag.String("client-name", "", "name of the API key client")
	withSigningSecret := flag.Bool("with-signing-secret", false, "generate and store an encrypted webhook signing secret for outbound HMAC signing")
	flag.Parse()

	if *clientName == "" {
		fmt.Fprintln(os.Stderr, "error: --client-name is required")
		os.Exit(1)
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error loading configuration: %v\n", err)
		os.Exit(1)
	}

	rawKey, hashedKey, err := apikey.Generate()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error generating API key: %v\n", err)
		os.Exit(1)
	}

	var (
		rawSigningSecret       string
		encryptedSigningSecret []byte
	)
	if *withSigningSecret {
		if cfg.SigningKeyEncryptionKey == "" {
			fmt.Fprintln(os.Stderr, "error: JOB_SCHEDULER_SIGNING_KEY_ENCRYPTION_KEY is required when --with-signing-secret is set")
			os.Exit(1)
		}
		cipher, err := crypto.NewCipherFromHex(cfg.SigningKeyEncryptionKey)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error initializing signing secret cipher: %v\n", err)
			os.Exit(1)
		}
		rawSigningSecret, err = apikey.GenerateSigningSecret()
		if err != nil {
			fmt.Fprintf(os.Stderr, "error generating signing secret: %v\n", err)
			os.Exit(1)
		}
		encryptedSigningSecret, err = cipher.Encrypt([]byte(rawSigningSecret))
		if err != nil {
			fmt.Fprintf(os.Stderr, "error encrypting signing secret: %v\n", err)
			os.Exit(1)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pool, err := db.NewPool(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error connecting to database: %v\n", err)
		os.Exit(1)
	}
	defer pool.Close()

	_, err = pool.Exec(
		ctx,
		`INSERT INTO api_keys (
			id,
			client_name,
			hashed_key,
			encrypted_signing_secret,
			created_at
		) VALUES ($1, $2, $3, $4, $5)`,
		uuid.New(),
		*clientName,
		hashedKey,
		encryptedSigningSecret,
		time.Now().UTC(),
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error storing API key: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("API key: %s\n", rawKey)
	if rawSigningSecret != "" {
		fmt.Printf("Signing secret: %s\n", rawSigningSecret)
	}
}

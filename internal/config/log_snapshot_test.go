package config

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestLogSnapshotRedactsDSN(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))

	cfg := Config{
		DBDSN:                   "postgres://user:s3cr3t-pw@localhost:5432/db?sslmode=disable",
		RedisAddr:               "localhost:6379",
		APIPort:                 "4000",
		LogLevel:                "info",
		DBMaxConns:              10,
		PollInterval:            500 * time.Millisecond,
		SigningKeyEncryptionKey: strings.Repeat("ab", 32),
		AllowPrivateIPs:         true,
		Env:                     "dev",
	}

	LogSnapshot(log, cfg)

	out := buf.String()
	if strings.Contains(out, "s3cr3t-pw") {
		t.Fatalf("snapshot leaked password: %s", out)
	}
	if strings.Contains(out, strings.Repeat("ab", 32)) {
		t.Fatalf("snapshot leaked signing encryption key: %s", out)
	}
	for _, want := range []string{
		"resolved configuration",
		"localhost:6379",
		"4000",
		"info",
		"500ms",
		`"SIGNING_ENCRYPTION_KEY_SET":true`,
		`"ALLOW_PRIVATE_IPS":true`,
		"JOB_SCHEDULER_ALLOW_PRIVATE_IPS is enabled",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("snapshot missing %q: %s", want, out)
		}
	}
}

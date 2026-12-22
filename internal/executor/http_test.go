package executor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/BurhaanAshraf/job-scheduler-platform/internal/validator"
)

func TestHTTPExecutor_ExecutesCallbackWithExactPayload(t *testing.T) {
	payload := []byte(`{"type":"email","to":"test@example.com","message":"hello"}`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}

		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf(
				"expected Content-Type application/json, got %q",
				r.Header.Get("Content-Type"),
			)
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("failed to read request body: %v", err)
			return
		}

		if string(body) != string(payload) {
			t.Errorf(
				"expected body %q, got %q",
				string(payload),
				string(body),
			)
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	executor := NewHTTPExecutor()

	responseCode, err := executor.ExecuteJob(context.Background(), server.URL, payload, "", 0, validator.Config{AllowPrivateIPs: true})
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	if responseCode != http.StatusOK {
		t.Fatalf("expected response code %d, got %d", http.StatusOK, responseCode)
	}
}

func TestHTTPExecutor_TreatsNon2xxAsFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	executor := NewHTTPExecutor()

	responseCode, err := executor.ExecuteJob(
		context.Background(),
		server.URL,
		[]byte(`{"hello":"world"}`),
		"", 0,
		validator.Config{AllowPrivateIPs: true},
	)

	if err == nil {
		t.Fatal("expected Execute to fail")
	}

	if responseCode != http.StatusInternalServerError {
		t.Fatalf(
			"expected response code %d, got %d",
			http.StatusInternalServerError,
			responseCode,
		)
	}
}

func TestSignAndVerifyWebhookSignature(t *testing.T) {
	secret := []byte("test-webhook-signing-secret")
	rawBody := []byte(`{  "z": 1, "a": [2,3]  }`)
	now := time.Unix(1766388000, 0).UTC()

	ts, sig := SignWebhook(secret, now.Unix(), rawBody)
	if ts != "1766388000" {
		t.Fatalf("timestamp = %q, want %q", ts, "1766388000")
	}
	if !strings.HasPrefix(sig, "sha256=") || len(sig) != len("sha256=")+64 {
		t.Fatalf("unexpected signature format: %q", sig)
	}

	if err := VerifyWebhookSignature(secret, ts, sig, rawBody, now, DefaultMaxWebhookSkew); err != nil {
		t.Fatalf("VerifyWebhookSignature valid: %v", err)
	}

	// Wrong secret fails verification.
	if err := VerifyWebhookSignature([]byte("wrong-secret"), ts, sig, rawBody, now, DefaultMaxWebhookSkew); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("wrong secret: want ErrInvalidSignature, got %v", err)
	}

	// Modified raw body (even whitespace change) fails verification.
	if err := VerifyWebhookSignature(secret, ts, sig, []byte(`{"z":1,"a":[2,3]}`), now, DefaultMaxWebhookSkew); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("modified body: want ErrInvalidSignature, got %v", err)
	}

	// Malformed signature fails verification.
	if err := VerifyWebhookSignature(secret, ts, "md5=deadbeef", rawBody, now, DefaultMaxWebhookSkew); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("bad sig prefix: want ErrInvalidSignature, got %v", err)
	}

	// Timestamp outside skew fails verification.
	if err := VerifyWebhookSignature(secret, ts, sig, rawBody, now.Add(6*time.Minute), DefaultMaxWebhookSkew); !errors.Is(err, ErrTimestampSkew) {
		t.Fatalf("expired ts: want ErrTimestampSkew, got %v", err)
	}
	if err := VerifyWebhookSignature(secret, ts, sig, rawBody, now.Add(-6*time.Minute), DefaultMaxWebhookSkew); !errors.Is(err, ErrTimestampSkew) {
		t.Fatalf("future ts: want ErrTimestampSkew, got %v", err)
	}

	// Invalid timestamp format fails verification.
	for _, badTS := range []string{"", "abc", "-1", "0", "1766388000.5"} {
		if err := VerifyWebhookSignature(secret, badTS, sig, rawBody, now, DefaultMaxWebhookSkew); !errors.Is(err, ErrInvalidTimestamp) {
			t.Fatalf("bad ts %q: want ErrInvalidTimestamp, got %v", badTS, err)
		}
	}

	// Empty secret fails closed.
	if err := VerifyWebhookSignature(nil, ts, sig, rawBody, now, DefaultMaxWebhookSkew); !errors.Is(err, ErrMissingSecret) {
		t.Fatalf("empty secret: want ErrMissingSecret, got %v", err)
	}
}

func TestHTTPExecutor_ExecuteJobWithHeaders_ExactBytesAndSameHostRedirect(t *testing.T) {
	secret := []byte("redirect-test-secret")
	// Deliberately non-canonical JSON formatting to verify exact wire bytes are signed and delivered.
	payload := []byte(`{ "job_id": "job_123",   "event_id": "evt_456" }`)
	now := time.Now().UTC()
	ts, sig := SignWebhook(secret, now.Unix(), payload)

	var (
		receivedBody []byte
		receivedTS   string
		receivedSig  string
		hits         int
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusTemporaryRedirect)
			return
		}
		var err error
		receivedBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		receivedTS = r.Header.Get(HeaderSchedulerTimestamp)
		receivedSig = r.Header.Get(HeaderSchedulerSignature)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	exec := NewHTTPExecutor()
	code, err := exec.ExecuteJobWithHeaders(
		context.Background(),
		server.URL+"/start",
		payload,
		"job-uuid-1",
		1,
		validator.Config{AllowPrivateIPs: true},
		map[string]string{
			HeaderSchedulerTimestamp: ts,
			HeaderSchedulerSignature: sig,
		},
	)
	if err != nil {
		t.Fatalf("ExecuteJobWithHeaders: %v", err)
	}
	if code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", code, http.StatusAccepted)
	}
	if hits != 2 {
		t.Fatalf("expected 2 requests (redirect + target), got %d", hits)
	}
	if string(receivedBody) != string(payload) {
		t.Fatalf("body = %q, want %q", receivedBody, payload)
	}
	if err := VerifyWebhookSignature(secret, receivedTS, receivedSig, receivedBody, now, DefaultMaxWebhookSkew); err != nil {
		t.Fatalf("signature failed verification after same-host 307 redirect: %v", err)
	}
}

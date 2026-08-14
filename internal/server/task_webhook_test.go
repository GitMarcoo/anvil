package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestTaskWebhookSignature(t *testing.T) {
	body := []byte(`{"type":"task.completed","taskId":"task-1"}`)
	secret := "secret"
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := taskWebhookSignature(body, secret); got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
}

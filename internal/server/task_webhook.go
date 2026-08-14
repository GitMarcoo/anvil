package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

func (s *Server) deliverTaskWebhook(event TaskEvent) {
	s.mu.RLock()
	endpoint := s.taskWebhookURL
	secret := s.taskWebhookSecret
	s.mu.RUnlock()
	if endpoint == "" {
		return
	}
	go func() {
		body, err := json.Marshal(event)
		if err != nil {
			s.logger.Warn("encode task webhook", "task_id", event.TaskID, "error", err)
			return
		}
		for attempt := 0; attempt < 3; attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			req, requestErr := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
			if requestErr == nil {
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("User-Agent", "anvil-task-webhook")
				req.Header.Set("X-Anvil-Event", event.Type)
				req.Header.Set("X-Anvil-Delivery", event.TaskID+"/"+event.Type)
				if secret != "" {
					req.Header.Set("X-Anvil-Signature", taskWebhookSignature(body, secret))
				}
				resp, doErr := http.DefaultClient.Do(req)
				if doErr == nil {
					_ = resp.Body.Close()
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						cancel()
						return
					}
					doErr = fmt.Errorf("status %s", resp.Status)
				}
				if attempt == 2 {
					s.logger.Warn("task webhook failed", "task_id", event.TaskID, "error", doErr)
				}
			} else if attempt == 2 {
				s.logger.Warn("create task webhook request", "task_id", event.TaskID, "error", requestErr)
			}
			cancel()
			time.Sleep(time.Duration(attempt+1) * 250 * time.Millisecond)
		}
	}()
}

func taskWebhookSignature(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

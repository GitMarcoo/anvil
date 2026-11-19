package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

type openCodeMessageResponse struct {
	Info openCodeMessageInfo `json:"info"`
}

type openCodeMessageInfo struct {
	ID         string              `json:"id"`
	Role       string              `json:"role"`
	Agent      string              `json:"agent"`
	ModelID    string              `json:"modelID"`
	ProviderID string              `json:"providerID"`
	Cost       float64             `json:"cost"`
	Tokens     openCodeTokenCounts `json:"tokens"`
}

type openCodeTokenCounts struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Reasoning int64 `json:"reasoning"`
	Cache     struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

func (s *Server) getSessionUsage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	session := s.sessionSnapshot(id)
	if session == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	report, err := sessionUsageReport(r.Context(), session)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func populateSessionUsage(ctx context.Context, sessions []*Session) {
	for _, session := range sessions {
		report, err := sessionUsageReport(ctx, session)
		if err != nil {
			continue
		}
		session.Usage = &report.Totals
	}
}

// Usage is computed from the full OpenCode message history, which is costly to
// fetch from inside the sandbox. Every open tab polls it, so share recent results.
const usageCacheTTL = 20 * time.Second

type usageCacheEntry struct {
	key       string
	report    UsageReport
	expiresAt time.Time
}

var (
	usageCacheMu sync.Mutex
	usageCache   = map[string]usageCacheEntry{}
)

func sessionUsageReport(ctx context.Context, session *Session) (UsageReport, error) {
	if session == nil || session.Sandbox == nil || strings.TrimSpace(session.Sandbox.WebURL) == "" {
		return UsageReport{}, fmt.Errorf("opencode web session not running")
	}
	key := session.Sandbox.WebURL + "|" + session.Sandbox.OpenCodeSessionID
	now := time.Now()
	usageCacheMu.Lock()
	for id, entry := range usageCache {
		if !entry.expiresAt.After(now) {
			delete(usageCache, id)
		}
	}
	entry, ok := usageCache[session.ID]
	usageCacheMu.Unlock()
	if ok && entry.key == key {
		return entry.report, nil
	}
	report, err := fetchSessionUsageReport(ctx, session)
	if err != nil {
		return UsageReport{}, err
	}
	usageCacheMu.Lock()
	usageCache[session.ID] = usageCacheEntry{key: key, report: report, expiresAt: now.Add(usageCacheTTL)}
	usageCacheMu.Unlock()
	return report, nil
}

func fetchSessionUsageReport(ctx context.Context, session *Session) (UsageReport, error) {
	openCodeSessionID := strings.TrimSpace(session.Sandbox.OpenCodeSessionID)
	if openCodeSessionID == "" {
		summary, err := latestOpenCodeSessionSummary(ctx, session.Sandbox.WebURL, session.WorkspacePath)
		if err != nil {
			return UsageReport{}, err
		}
		openCodeSessionID = summary.ID
	}
	if openCodeSessionID == "" {
		return UsageReport{}, fmt.Errorf("opencode session not found")
	}
	messages, err := fetchOpenCodeMessages(ctx, session.Sandbox.WebURL, openCodeSessionID)
	if err != nil {
		return UsageReport{}, err
	}
	return aggregateUsage(session.ID, openCodeSessionID, messages), nil
}

func fetchOpenCodeMessages(ctx context.Context, webURL string, openCodeSessionID string) ([]openCodeMessageResponse, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	endpoint := strings.TrimRight(webURL, "/") + "/session/" + openCodeSessionID + "/message"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("fetch opencode usage: status %s", resp.Status)
	}
	var messages []openCodeMessageResponse
	if err := json.NewDecoder(resp.Body).Decode(&messages); err != nil {
		return nil, fmt.Errorf("decode opencode usage: %w", err)
	}
	return messages, nil
}

func aggregateUsage(sessionID string, openCodeSessionID string, messages []openCodeMessageResponse) UsageReport {
	report := UsageReport{SessionID: sessionID, OpenCodeSessionID: openCodeSessionID}
	byModel := map[string]*UsageByModel{}
	for _, message := range messages {
		info := message.Info
		if info.Role != "assistant" {
			continue
		}
		usage := usageFromOpenCodeMessage(info)
		if usage.Cost == 0 && usage.Input == 0 && usage.Output == 0 && usage.Reasoning == 0 && usage.CacheRead == 0 && usage.CacheWrite == 0 {
			continue
		}
		addUsage(&report.Totals, usage)
		report.Messages = append(report.Messages, UsageMessage{
			MessageID:  info.ID,
			ProviderID: info.ProviderID,
			ModelID:    info.ModelID,
			Agent:      info.Agent,
			Cost:       usage.Cost,
			Input:      usage.Input,
			Output:     usage.Output,
			Reasoning:  usage.Reasoning,
			CacheRead:  usage.CacheRead,
			CacheWrite: usage.CacheWrite,
		})
		key := info.ProviderID + "/" + info.ModelID + "/" + info.Agent
		current := byModel[key]
		if current == nil {
			current = &UsageByModel{ProviderID: info.ProviderID, ModelID: info.ModelID, Agent: info.Agent}
			byModel[key] = current
		}
		current.Cost += usage.Cost
		current.Input += usage.Input
		current.Output += usage.Output
		current.Reasoning += usage.Reasoning
		current.CacheRead += usage.CacheRead
		current.CacheWrite += usage.CacheWrite
	}
	for _, usage := range byModel {
		report.ByModel = append(report.ByModel, *usage)
	}
	sort.Slice(report.ByModel, func(i, j int) bool {
		left := report.ByModel[i]
		right := report.ByModel[j]
		return left.ProviderID+"/"+left.ModelID+"/"+left.Agent < right.ProviderID+"/"+right.ModelID+"/"+right.Agent
	})
	return report
}

func usageFromOpenCodeMessage(info openCodeMessageInfo) Usage {
	return Usage{
		Cost:       info.Cost,
		Input:      info.Tokens.Input,
		Output:     info.Tokens.Output,
		Reasoning:  info.Tokens.Reasoning,
		CacheRead:  info.Tokens.Cache.Read,
		CacheWrite: info.Tokens.Cache.Write,
	}
}

func addUsage(total *Usage, usage Usage) {
	total.Cost += usage.Cost
	total.Input += usage.Input
	total.Output += usage.Output
	total.Reasoning += usage.Reasoning
	total.CacheRead += usage.CacheRead
	total.CacheWrite += usage.CacheWrite
}

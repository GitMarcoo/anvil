package server

import "testing"

func TestAggregateUsage(t *testing.T) {
	messages := []openCodeMessageResponse{
		{Info: openCodeMessageInfo{ID: "usr", Role: "user"}},
		{Info: openCodeMessageInfo{ID: "msg1", Role: "assistant", Agent: "build", ProviderID: "opencode", ModelID: "gpt-5.6-luna", Cost: 1.25, Tokens: openCodeTokenCounts{Input: 100, Output: 50, Reasoning: 25}}},
		{Info: openCodeMessageInfo{ID: "msg2", Role: "assistant", Agent: "title", ProviderID: "opencode", ModelID: "deepseek-v4-flash-free", Tokens: openCodeTokenCounts{Input: 10, Output: 5}}},
	}
	messages[1].Info.Tokens.Cache.Read = 30
	messages[1].Info.Tokens.Cache.Write = 3

	report := aggregateUsage("anvil-session", "oc-session", messages)
	if report.SessionID != "anvil-session" || report.OpenCodeSessionID != "oc-session" {
		t.Fatalf("report ids = %+v", report)
	}
	if report.Totals.Cost != 1.25 || report.Totals.Input != 110 || report.Totals.Output != 55 || report.Totals.Reasoning != 25 || report.Totals.CacheRead != 30 || report.Totals.CacheWrite != 3 {
		t.Fatalf("totals = %+v", report.Totals)
	}
	if len(report.Messages) != 2 {
		t.Fatalf("messages = %d", len(report.Messages))
	}
	if len(report.ByModel) != 2 {
		t.Fatalf("byModel = %+v", report.ByModel)
	}
}

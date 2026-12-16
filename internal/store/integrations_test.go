package store

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"anvil/internal/integrations"
	"anvil/internal/server"
)

// probeIntegration is a minimal integration for testing how Anvil mounts one.
type probeIntegration struct {
	host integrations.Host
}

func (p *probeIntegration) Name() string                { return "probe" }
func (p *probeIntegration) Start(context.Context) error { return nil }
func (p *probeIntegration) Routes(router integrations.Router) {
	router.Handle(http.MethodGet, "me", func(w http.ResponseWriter, r *http.Request) {
		user := p.host.CurrentUser(r)
		if user == nil {
			http.Error(w, `{"error":"nobody"}`, http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"` + user.ID + `"}`))
	})
	router.HandlePublic(http.MethodPost, "hook", func(w http.ResponseWriter, r *http.Request) {
		signedIn := "no"
		if p.host.CurrentUser(r) != nil {
			signedIn = "yes"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"signedIn":"` + signedIn + `"}`))
	})
}

func TestIntegrationRoutesAndRecords(t *testing.T) {
	probe := &probeIntegration{}
	h := newAuthHarnessWith(t, nil, func(srv *server.Server, db *SQLite) {
		srv.SetIntegrationRecords(db)
		probe.host = srv.IntegrationHost()
		srv.AddIntegration(probe)
	})
	anonymous := h.browser()
	if status, _ := anonymous.do(http.MethodGet, "/integrations/probe/me", nil); status != http.StatusUnauthorized {
		t.Fatalf("signed-in route without a sign-in: status %d", status)
	}
	if _, decoded := anonymous.do(http.MethodPost, "/integrations/probe/hook", nil); decoded["signedIn"] != "no" {
		t.Fatalf("public route: %v", decoded)
	}

	admin := setupAdmin(t, h)
	me := admin.expect(http.StatusOK, http.MethodGet, "/integrations/probe/me", nil)
	if me["id"] == "" || me["id"] == nil {
		t.Fatalf("me = %v", me)
	}
	// A provider redirects the browser back cross-site; public routes don't
	// read the sign-in, so they neither refuse it nor act as the person.
	if status, decoded := admin.do(http.MethodPost, "/integrations/probe/hook", nil, "Origin", "https://linear.app", "Sec-Fetch-Site", "cross-site"); status != http.StatusOK || decoded["signedIn"] != "no" {
		t.Fatalf("cross-site public route: status %d, %v", status, decoded)
	}
	if status, _ := admin.do(http.MethodGet, "/integrations/probe/me", nil, "Origin", "https://linear.app"); status != http.StatusForbidden {
		t.Fatalf("cross-site signed-in route: status %d", status)
	}

	ctx := context.Background()
	records := probe.host.Records("probe")
	record, _ := integrations.NewRecord("link", "lin_1", "usr_1", map[string]string{"name": "Marco"})
	if err := records.Put(ctx, record); err != nil {
		t.Fatal(err)
	}
	got, err := records.Get(ctx, "link", "lin_1")
	if err != nil || got.OwnerID != "usr_1" || string(got.Data) != `{"name":"Marco"}` || got.UpdatedAt.IsZero() {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if _, err := h.srv.IntegrationHost().Records("other").Get(ctx, "link", "lin_1"); !errors.Is(err, integrations.ErrNotFound) {
		t.Fatalf("another provider sees the record: %v", err)
	}
	if list, err := records.List(ctx, "link"); err != nil || len(list) != 1 {
		t.Fatalf("list = %v, %v", list, err)
	}
	if err := records.Delete(ctx, "link", "lin_1"); err != nil {
		t.Fatal(err)
	}
	if _, err := records.Get(ctx, "link", "lin_1"); !errors.Is(err, integrations.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

// After an OAuth sign-in the provider sends the browser back cross-site. The
// pages anyone may load must open (signed out); everything else stays refused.
func TestCrossSiteNavigationBackFromASignInProvider(t *testing.T) {
	h := newAuthHarness(t, nil)
	admin := setupAdmin(t, h)
	crossSite := []string{"Origin", "", "Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate"}
	if status, decoded := admin.do(http.MethodGet, "/auth/status", nil, crossSite...); status != http.StatusOK || decoded["user"] != nil {
		t.Fatalf("public page after a cross-site redirect: status %d, %v", status, decoded)
	}
	if status, _ := admin.do(http.MethodGet, "/sessions", nil, crossSite...); status != http.StatusForbidden {
		t.Fatalf("signed-in page after a cross-site redirect: status %d, want 403", status)
	}
	if status, _ := admin.do(http.MethodPost, "/auth/logout", nil, "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"); status != http.StatusForbidden {
		t.Fatalf("cross-site POST: status %d, want 403", status)
	}
}

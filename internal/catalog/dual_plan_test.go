package catalog

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"opencode-cliproxyapi/internal/config"
)

// dualCatalogClient answers each catalog URL with its own model list so the
// merge path sees genuinely different documents.
type dualCatalogClient struct {
	goModels, zenModels []string
	urls                []string
}

func (c *dualCatalogClient) Do(_ context.Context, req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	c.urls = append(c.urls, req.URL)
	var ids []string
	switch {
	case strings.Contains(req.URL, "/inference/go/"):
		ids = c.goModels
	case strings.Contains(req.URL, "/inference/v1/"):
		ids = c.zenModels
	default:
		ids = c.goModels
	}
	data := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		data = append(data, map[string]any{
			"id":   id,
			"name": id,
			"api":  map[string]any{"chat-completions": map[string]any{"base_url": "https://x/v1/chat/completions"}},
		})
	}
	body, _ := json.Marshal(map[string]any{"data": data})
	return pluginapi.HTTPResponse{StatusCode: 200, Body: body}, nil
}

func zenEnabledConfig() config.Config {
	cfg, err := config.Load([]byte("api-keys:\n  - value: k\nzen:\n  enabled: true\n"))
	if err != nil {
		panic(err)
	}
	return cfg
}

// TestDualPlanSharedModelRoutesToBoth: a model present in both catalogs must
// yield TWO records, and each must resolve to its own plan's endpoint.
func TestDualPlanSharedModelRoutesToBoth(t *testing.T) {
	cfg := zenEnabledConfig()
	client := &dualCatalogClient{
		goModels:  []string{"glm-5.3-flash", "go-only"},
		zenModels: []string{"glm-5.3-flash", "zen-only"},
	}
	m := New(cfg, client)
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}

	// Both catalog URLs are fetched by one refresh.
	if len(client.urls) != 2 {
		t.Fatalf("fetched %d catalogs, want 2: %v", len(client.urls), client.urls)
	}

	// 2 Go + 2 Zen records: the shared ID appears twice with distinct prefixes.
	if got := len(m.Models()); got != 4 {
		t.Fatalf("records = %d, want 4", got)
	}

	for _, tt := range []struct {
		public  string
		plan    config.Plan
		wantURL string
	}{
		{"opencode-go/glm-5.3-flash", config.PlanGo, "/inference/go/"},
		{"opencode-zen/glm-5.3-flash", config.PlanZen, "/inference/"},
		{"opencode-go/go-only", config.PlanGo, "/inference/go/"},
		{"opencode-zen/zen-only", config.PlanZen, "/inference/"},
	} {
		rec, ok := m.Lookup(tt.public)
		if !ok {
			t.Fatalf("missing record %q", tt.public)
		}
		if rec.Plan != tt.plan {
			t.Errorf("%q plan = %q, want %q", tt.public, rec.Plan, tt.plan)
		}
		if !strings.Contains(rec.EndpointURL, tt.wantURL) {
			t.Errorf("%q endpoint = %q, want it to contain %q", tt.public, rec.EndpointURL, tt.wantURL)
		}
	}

	// The Zen route must not land on the Go base: a shared model resolved
	// through the Zen record has to use https://opencode.ai/inference/...
	zenRec, _ := m.Lookup("opencode-zen/glm-5.3-flash")
	goRec, _ := m.Lookup("opencode-go/glm-5.3-flash")
	if strings.Contains(zenRec.EndpointURL, "/inference/go/") {
		t.Fatalf("zen record leaked onto the go base: %s", zenRec.EndpointURL)
	}
	if !strings.Contains(goRec.EndpointURL, "/inference/go/") {
		t.Fatalf("go record lost its base: %s", goRec.EndpointURL)
	}
}

// TestZenDisabledKeepsGoOnly guards backward compatibility: without a zen
// block nothing changes and only one catalog is fetched.
func TestZenDisabledKeepsGoOnly(t *testing.T) {
	cfg, err := config.Load([]byte("api-keys:\n  - value: k\n"))
	if err != nil {
		t.Fatal(err)
	}
	client := &dualCatalogClient{goModels: []string{"glm-5.3-flash"}, zenModels: []string{"zen-only"}}
	m := New(cfg, client)
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if len(client.urls) != 1 {
		t.Fatalf("fetched %d catalogs, want 1: %v", len(client.urls), client.urls)
	}
	if _, ok := m.Lookup("opencode-zen/zen-only"); ok {
		t.Fatal("zen model registered while the plan is disabled")
	}
	if _, ok := m.Lookup("opencode-go/glm-5.3-flash"); !ok {
		t.Fatal("go model missing")
	}
}

// TestZenFailureKeepsGoSnapshot: a Zen outage must not blank the Go catalog.
func TestZenFailureKeepsGoSnapshot(t *testing.T) {
	cfg := zenEnabledConfig()
	client := &failingZenClient{goModels: []string{"glm-5.3-flash"}}
	m := New(cfg, client)
	// First refresh fails on Zen but publishes Go.
	if err := m.Refresh(context.Background(), "k"); err == nil {
		t.Fatal("expected a zen failure to be reported")
	}
	if _, ok := m.Lookup("opencode-go/glm-5.3-flash"); !ok {
		t.Fatal("go catalog lost after zen failure")
	}
}

type failingZenClient struct{ goModels []string }

func (c *failingZenClient) Do(_ context.Context, req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	if strings.Contains(req.URL, "/inference/v1/") {
		return pluginapi.HTTPResponse{StatusCode: 503, Body: []byte("down")}, nil
	}
	data := make([]map[string]any, 0, len(c.goModels))
	for _, id := range c.goModels {
		data = append(data, map[string]any{"id": id, "name": id,
			"api": map[string]any{"chat-completions": map[string]any{"base_url": "https://x/v1"}}})
	}
	body, _ := json.Marshal(map[string]any{"data": data})
	return pluginapi.HTTPResponse{StatusCode: 200, Body: body}, nil
}

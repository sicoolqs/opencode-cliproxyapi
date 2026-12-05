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

// scriptedClient answers each plan with a per-plan scripted result so a test
// can fail one leg independently of the other.
type scriptedClient struct {
	goStatus, zenStatus int
	goBody, zenBody     string
	urls                []string
}

func (c *scriptedClient) Do(_ context.Context, req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	c.urls = append(c.urls, req.URL)
	if strings.Contains(req.URL, "/inference/go/") {
		return pluginapi.HTTPResponse{StatusCode: c.goStatus, Body: []byte(c.goBody)}, nil
	}
	if strings.Contains(req.URL, "/inference/v1/") {
		return pluginapi.HTTPResponse{StatusCode: c.zenStatus, Body: []byte(c.zenBody)}, nil
	}
	return pluginapi.HTTPResponse{StatusCode: 404}, nil
}

const entitlementBody = `{"type":"error","error":{"type":"EntitlementError","message":"OpenCode Go subscription required."}}`

// TestGoSubscriptionLapseWithdrawsGoKeepsZen is the cancellation contract: the
// Go catalog answers 403 for a lapsed subscription, which must withdraw the Go
// models (stale serving would list models that always 403) while leaving the
// pay-as-you-go catalog untouched.
func TestGoSubscriptionLapseWithdrawsGoKeepsZen(t *testing.T) {
	cfg := zenEnabledConfig()
	client := &scriptedClient{
		goStatus: 200, goBody: `{"data":[{"id":"glm-5.3","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
		zenStatus: 200, zenBody: `{"data":[{"id":"zen-only","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
	}
	m := New(cfg, client)
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	if len(m.Models()) != 2 {
		t.Fatalf("prime models = %d, want 2", len(m.Models()))
	}

	client.goStatus, client.goBody = 403, entitlementBody
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatalf("lapse must not be an outage: %v", err)
	}
	if _, ok := m.Lookup("opencode-go/glm-5.3"); ok {
		t.Error("go model survived withdrawal")
	}
	if _, ok := m.Lookup("opencode-zen/zen-only"); !ok {
		t.Error("zen model lost when the go leg 403ed")
	}
	if !m.GoSubscriptionMissing() {
		t.Error("subscription lapse not recorded")
	}
	var warned bool
	for _, d := range m.Diagnostics() {
		if d.Kind == DiagCatalogShape && d.Fields["reason"] == "no-active-subscription" {
			warned = true
		}
	}
	if !warned {
		t.Errorf("no subscription diagnostic in %+v", m.Diagnostics())
	}
}

// TestGoOutageKeepsStaleGoAndRefreshesZen: a genuine Go outage still serves the
// stale Go snapshot (unchanged policy) but no longer blocks the Zen leg.
func TestGoOutageKeepsStaleGoAndRefreshesZen(t *testing.T) {
	cfg := zenEnabledConfig()
	client := &scriptedClient{
		goStatus: 200, goBody: `{"data":[{"id":"glm-5.3","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
		zenStatus: 200, zenBody: `{"data":[{"id":"zen-old","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
	}
	m := New(cfg, client)
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}

	client.goStatus, client.goBody = 503, "down"
	client.zenBody = `{"data":[{"id":"zen-new","api":{"chat-completions":{"base_url":"https://x"}}}]}`
	if err := m.Refresh(context.Background(), "k"); err == nil {
		t.Fatal("go outage must still be reported")
	}
	if _, ok := m.Lookup("opencode-go/glm-5.3"); !ok {
		t.Error("stale go snapshot lost on an outage")
	}
	// The Zen leg must have been fetched and applied despite the Go failure.
	if _, ok := m.Lookup("opencode-zen/zen-new"); !ok {
		t.Errorf("zen leg not refreshed during a go outage: %+v", m.Models())
	}
	if m.GoSubscriptionMissing() {
		t.Error("an outage must not be reported as a subscription lapse")
	}
}

// TestZenFailureRepublishesLastZenSnapshot pins the documented behavior that
// the AGENTS.md claimed but the code did not implement.
func TestZenFailureRepublishesLastZenSnapshot(t *testing.T) {
	cfg := zenEnabledConfig()
	client := &scriptedClient{
		goStatus: 200, goBody: `{"data":[{"id":"glm-5.3","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
		zenStatus: 200, zenBody: `{"data":[{"id":"zen-only","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
	}
	m := New(cfg, client)
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}

	client.zenStatus, client.zenBody = 503, "down"
	if err := m.Refresh(context.Background(), "k"); err == nil {
		t.Fatal("zen outage must be reported")
	}
	if _, ok := m.Lookup("opencode-zen/zen-only"); !ok {
		t.Errorf("previous zen snapshot was dropped on a zen outage: %+v", m.Models())
	}
	if _, ok := m.Lookup("opencode-go/glm-5.3"); !ok {
		t.Error("go models lost on a zen outage")
	}
}

// TestGoLapseColdStartStillServesZen covers the boot path: with no previous
// snapshot and a lapsed subscription the plugin must still publish Zen.
func TestGoLapseColdStartStillServesZen(t *testing.T) {
	cfg := zenEnabledConfig()
	client := &scriptedClient{
		goStatus: 403, goBody: entitlementBody,
		zenStatus: 200, zenBody: `{"data":[{"id":"zen-only","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
	}
	m := New(cfg, client)
	if err := m.Refresh(context.Background(), "k"); err != nil {
		t.Fatalf("cold start after a lapse must not fail: %v", err)
	}
	if _, ok := m.Lookup("opencode-zen/zen-only"); !ok {
		t.Fatalf("zen catalog not published on cold start: %+v", m.Models())
	}
	if len(m.Models()) != 1 {
		t.Errorf("models = %d, want the zen snapshot only", len(m.Models()))
	}
	if len(client.urls) != 2 {
		t.Errorf("fetched %v, want both catalogs", client.urls)
	}
}

// TestSeedFromSeedsZenPlane: a reconfigure during an outage must not drop the
// Zen models for one refresh interval.
func TestSeedFromSeedsZenPlane(t *testing.T) {
	cfg := zenEnabledConfig()
	client := &scriptedClient{
		goStatus: 200, goBody: `{"data":[{"id":"glm-5.3","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
		zenStatus: 200, zenBody: `{"data":[{"id":"zen-only","api":{"chat-completions":{"base_url":"https://x"}}}]}`,
	}
	prev := New(cfg, client)
	if err := prev.Refresh(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}

	fresh := New(cfg, &scriptedClient{goStatus: 503, zenStatus: 503})
	fresh.SeedFrom(prev)
	if _, ok := fresh.Lookup("opencode-zen/zen-only"); !ok {
		t.Errorf("zen plane not seeded: %+v", fresh.Models())
	}
	if _, ok := fresh.Lookup("opencode-go/glm-5.3"); !ok {
		t.Error("go plane not seeded")
	}
}

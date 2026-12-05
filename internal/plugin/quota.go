package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type quotaUpstreamWindow struct {
	Percent  *float64 `json:"percent"`
	ResetsAt string   `json:"resetsAt"`
	Status   string   `json:"status"`
}

// zenBillingResponse is the pay-as-you-go balance document. Amounts arrive as
// strings in micro-cents (1/1,000,000 cent); creditLimitMicroCents is null when
// the workspace has no credit line.
type zenBillingResponse struct {
	BillingMode           string  `json:"billingMode"`
	Mode                  string  `json:"mode"`
	BalanceMicroCents     *string `json:"balanceMicroCents"`
	CreditLimitMicroCents *string `json:"creditLimitMicroCents"`
	AvailableMicroCents   *string `json:"availableMicroCents"`
}

// FetchQuota uses the credential selected by the host, never a default config key.
// One credential backs one auth card, so the response carries BOTH plans as
// separate groups: a single refresh updates the Go meters and the Zen balance
// together.
func (m *Manager) FetchQuota(ctx context.Context, req pluginapi.QuotaFetchRequest) (pluginapi.QuotaFetchResponse, error) {
	empty := pluginapi.QuotaFetchResponse{}
	if req.Provider != ProviderID {
		return empty, fmt.Errorf("unsupported quota provider")
	}
	key := strings.TrimSpace(req.Attributes["api_key"])
	if key == "" {
		return empty, fmt.Errorf("quota credential has no API key")
	}
	m.mu.RLock()
	usageURL, zenEnabled := m.cfg.Endpoints.Usage, m.cfg.Zen.Enabled
	zenURL := m.cfg.Zen.Endpoints.Balance
	timeout := m.cfg.RequestTimeout
	baseURL := m.cfg.BaseURL
	m.mu.RUnlock()
	if m.bridge == nil {
		return empty, fmt.Errorf("quota bridge unavailable")
	}
	if timeout <= 0 || timeout > 20*time.Second {
		timeout = 20 * time.Second
	}
	if usageURL == "" {
		// Configs constructed without endpoints keep the verified legacy
		// location; the URL is never inferred from the inference endpoints.
		usageURL = strings.TrimRight(baseURL, "/") + "/usage"
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	goGroup, goErr := m.fetchGoQuota(ctx, usageURL, key)
	var zenGroup *pluginapi.QuotaGroup
	var zenErr error
	if zenEnabled && zenURL != "" {
		zenGroup, zenErr = m.fetchZenQuota(ctx, zenURL, key)
	}
	groups := make([]pluginapi.QuotaGroup, 0, 2)
	if goErr == nil && goGroup != nil {
		groups = append(groups, *goGroup)
	} else if goErr != nil && errors.Is(goErr, errGoSubscriptionMissing) {
		// A lapsed subscription is a definite state, not an outage: show it
		// instead of an opaque card-level failure, which is indistinguishable
		// from a transient upstream problem.
		groups = append(groups, subscriptionMissingGroup())
	}
	if zenErr == nil && zenGroup != nil {
		groups = append(groups, *zenGroup)
	}
	if len(groups) == 0 {
		// Both legs failed (or Zen is disabled and Go failed): surface a single
		// upstream failure so the card shows an error instead of an empty body.
		return empty, fmt.Errorf("quota upstream request failed")
	}
	return pluginapi.QuotaFetchResponse{Groups: groups}, nil
}

// errGoSubscriptionMissing marks the 403 the Go usage endpoint returns when the
// key is valid but its workspace has no active Go subscription. Only the
// documented EntitlementError/Account.Disabled bodies qualify; any other 403
// (WAF page, revoked key reported as 403 by a proxy) stays a plain outage so a
// transient block cannot be presented as a cancelled plan.
var errGoSubscriptionMissing = errors.New("go subscription required")

// subscriptionMissingGroup renders the withdrawn Go plan as one explanatory
// bucket. RemainingFraction stays 1 because there is no ceiling to measure:
// inventing 0 would render a "quota exhausted" bar for a plan that is simply
// not attached to the workspace.
func subscriptionMissingGroup() pluginapi.QuotaGroup {
	return pluginapi.QuotaGroup{
		DisplayName: "OpenCode Go",
		Buckets: []pluginapi.QuotaBucket{{
			Window:            "subscription",
			RemainingFraction: 1,
			Description:       "订阅未生效（OpenCode Go subscription required）· 续订后自动恢复",
		}},
	}
}

// goSubscriptionMissing reports whether a 403 body says the workspace has no
// active Go subscription.
func goSubscriptionMissing(body []byte) bool {
	lower := strings.ToLower(string(body))
	if !strings.Contains(lower, "opencode go subscription") {
		return false
	}
	return strings.Contains(lower, "required") || strings.Contains(lower, "entitlement") ||
		strings.Contains(lower, "account.disabled")
}

// fetchGoQuota reads the subscription usage meters (rolling/weekly/monthly).
func (m *Manager) fetchGoQuota(ctx context.Context, url, key string) (*pluginapi.QuotaGroup, error) {
	resp, err := m.bridge.Do(ctx, pluginapi.HTTPRequest{Method: http.MethodGet, URL: url, Headers: http.Header{"Authorization": {"Bearer " + key}, "Accept": {"application/json"}}})
	if err != nil {
		return nil, fmt.Errorf("go usage request failed")
	}
	if resp.StatusCode == http.StatusForbidden && goSubscriptionMissing(resp.Body) {
		return nil, errGoSubscriptionMissing
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("go usage request failed")
	}
	group, errNorm := normalizeQuota(resp.Body)
	if errNorm != nil {
		return nil, errNorm
	}
	return &group, nil
}

// fetchZenQuota reads the pay-as-you-go balance. The upstream returns billing
// status (micro-cents), not percentage windows, so it maps to a single bucket.
func (m *Manager) fetchZenQuota(ctx context.Context, url, key string) (*pluginapi.QuotaGroup, error) {
	resp, err := m.bridge.Do(ctx, pluginapi.HTTPRequest{Method: http.MethodGet, URL: url, Headers: http.Header{"Authorization": {"Bearer " + key}, "Accept": {"application/json"}}})
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("zen balance request failed")
	}
	return normalizeZenBalance(resp.Body)
}

// normalizeQuota converts the Go usage document into one group of three
// percentage buckets.
func normalizeQuota(body []byte) (pluginapi.QuotaGroup, error) {
	var decoded struct {
		Usage map[string]quotaUpstreamWindow `json:"usage"`
	}
	if json.Unmarshal(body, &decoded) != nil {
		return pluginapi.QuotaGroup{}, fmt.Errorf("quota response invalid")
	}
	buckets := []pluginapi.QuotaBucket{}
	for _, name := range []string{"rolling", "weekly", "monthly"} {
		window, exists := decoded.Usage[name]
		if !exists || window.Percent == nil {
			continue
		}
		percent := *window.Percent
		if math.IsNaN(percent) || math.IsInf(percent, 0) || percent < 0 || percent > 100 {
			return pluginapi.QuotaGroup{}, fmt.Errorf("quota percentage invalid")
		}
		reset := ""
		if window.ResetsAt != "" {
			parsed, err := time.Parse(time.RFC3339Nano, window.ResetsAt)
			if err != nil {
				return pluginapi.QuotaGroup{}, fmt.Errorf("quota reset time invalid")
			}
			reset = parsed.UTC().Format(time.RFC3339Nano)
		}
		buckets = append(buckets, pluginapi.QuotaBucket{Window: name, RemainingFraction: 1 - percent/100, ResetTime: reset})
	}
	if len(buckets) == 0 {
		return pluginapi.QuotaGroup{}, fmt.Errorf("quota response has no readings")
	}
	return pluginapi.QuotaGroup{DisplayName: "OpenCode Go", Buckets: buckets}, nil
}

// normalizeZenBalance converts the billing status document into a single
// "balance" bucket. QuotaBucket carries no money field, so the remaining
// amount rides in Description while RemainingFraction stays at 1: a prepaid
// balance has no fixed ceiling to take a percentage of, and inventing one
// would make the host render a misleading bar.
func normalizeZenBalance(body []byte) (*pluginapi.QuotaGroup, error) {
	var parsed zenBillingResponse
	if json.Unmarshal(body, &parsed) != nil {
		return nil, fmt.Errorf("zen billing response invalid")
	}
	available := parsed.AvailableMicroCents
	if available == nil || strings.TrimSpace(*available) == "" {
		available = parsed.BalanceMicroCents
	}
	if available == nil || strings.TrimSpace(*available) == "" {
		return nil, fmt.Errorf("zen billing response has no balance")
	}
	balance, errFormat := formatUSDMicroCents(*available)
	if errFormat != nil {
		return nil, errFormat
	}
	parts := []string{"余额 " + balance}
	if label := billingLabel(parsed.BillingMode, parsed.Mode); label != "" {
		parts = append(parts, label)
	}
	if parsed.BalanceMicroCents != nil && *parsed.BalanceMicroCents != *available {
		if total, errBalance := formatUSDMicroCents(*parsed.BalanceMicroCents); errBalance == nil {
			parts = append(parts, "账户余额 "+total)
		}
	}
	if parsed.CreditLimitMicroCents != nil && strings.TrimSpace(*parsed.CreditLimitMicroCents) != "" {
		if credit, errCredit := formatUSDMicroCents(*parsed.CreditLimitMicroCents); errCredit == nil {
			parts = append(parts, "信用额度 "+credit)
		}
	}
	return &pluginapi.QuotaGroup{
		DisplayName: "OpenCode Zen",
		Buckets: []pluginapi.QuotaBucket{{
			Window:            "balance",
			RemainingFraction: 1,
			Description:       strings.Join(parts, " · "),
		}},
	}, nil
}

// billingLabel renders the billing mode for display; unknown values pass
// through unchanged so a new upstream mode is visible rather than hidden.
func billingLabel(billingMode, mode string) string {
	labels := make([]string, 0, 2)
	switch strings.ToLower(strings.TrimSpace(billingMode)) {
	case "":
	case "prepaid":
		labels = append(labels, "预付")
	case "postpaid":
		labels = append(labels, "后付")
	default:
		labels = append(labels, strings.TrimSpace(billingMode))
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "":
	case "pay-as-you-go":
		labels = append(labels, "按量付费")
	default:
		labels = append(labels, strings.TrimSpace(mode))
	}
	return strings.Join(labels, " · ")
}

// formatUSDMicroCents renders micro-cents as dollars. 999330794 → "$9.99330794
// "; trailing zeros are trimmed so a round balance reads "$10".
func formatUSDMicroCents(value string) (string, error) {
	amount, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
	if err != nil {
		return "", fmt.Errorf("zen balance value invalid")
	}
	sign := ""
	if amount < 0 {
		sign = "-"
		amount = -amount
	}
	whole := amount / 100000000
	fraction := amount % 100000000
	if fraction == 0 {
		return fmt.Sprintf("%s$%d", sign, whole), nil
	}
	return fmt.Sprintf("%s$%d.%s", sign, whole,
		strings.TrimRight(fmt.Sprintf("%08d", fraction), "0")), nil
}

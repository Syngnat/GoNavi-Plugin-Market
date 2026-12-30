package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

const (
	messageCaptchaRequired = "今日打卡需要滑块验证，请前往 A6API 页面完成打卡。"
	defaultAffiliateOrigin = "https://a6api.ai"
	maxBenefitModels       = 32
)

type panelPublicMeta struct {
	FreeAPIBaseURL      string
	AffiliateLinkOrigin string
}

type panelFreeTokenLimits struct {
	DailyRequestLimit int64  `json:"daily_request_limit"`
	DailyTokenLimit   int64  `json:"daily_token_limit"`
	DailyAttemptLimit int64  `json:"daily_attempt_limit"`
	MinAccountAgeDays int64  `json:"min_account_age_days"`
	ResetInSeconds    int64  `json:"reset_in_seconds"`
	Timezone          string `json:"timezone"`
}

type panelFreeTokenUsage struct {
	Requests int64 `json:"requests"`
	Tokens   int64 `json:"tokens"`
	Attempts int64 `json:"attempts"`
}

type panelFreeTokenKey struct {
	MaskedKey string `json:"masked_key"`
	Status    int64  `json:"status"`
}

type panelFreeTokenModel struct {
	ID                     int64  `json:"id"`
	ModelName              string `json:"model_name"`
	Title                  string `json:"title"`
	Status                 string `json:"status"`
	HasBudget              bool   `json:"has_budget"`
	BudgetRemainingPercent int    `json:"budget_remaining_percent"`
	DailyRequestLimit      int64  `json:"daily_request_limit"`
	DailyTokenLimit        int64  `json:"daily_token_limit"`
	UsedRequests           int64  `json:"used_requests"`
	UsedTokens             int64  `json:"used_tokens"`
}

type panelFreeTokenSelf struct {
	Enabled          bool                  `json:"enabled"`
	UsageAvailable   *bool                 `json:"usage_available"`
	IneligibleReason string                `json:"ineligible_reason"`
	EligibleAt       int64                 `json:"eligible_at"`
	Limits           panelFreeTokenLimits  `json:"limits"`
	Usage            panelFreeTokenUsage   `json:"usage"`
	Token            *panelFreeTokenKey    `json:"token"`
	Models           []panelFreeTokenModel `json:"models"`
}

type panelFreeTokenInvite struct {
	Enabled              bool   `json:"enabled"`
	InviteOpen           *bool  `json:"invite_open"`
	AffCode              string `json:"aff_code"`
	BonusTokensPerInvite int64  `json:"bonus_tokens_per_invite"`
	InviteCount          int64  `json:"invite_count"`
	HeldCount            int64  `json:"held_count"`
	GrantedTotal         int64  `json:"granted_total"`
	Remaining            int64  `json:"remaining"`
}

type panelCheckinView struct {
	WindowDays      int64 `json:"window_days"`
	NextMilestoneIn int64 `json:"next_milestone_in"`
}

type panelFreeTokenCheckin struct {
	Enabled         bool              `json:"enabled"`
	CheckedInToday  bool              `json:"checked_in_today"`
	RequiredForFree bool              `json:"required_for_free"`
	CaptchaRequired bool              `json:"captcha_required"`
	GiftsEnabled    bool              `json:"gifts_enabled"`
	Program         string            `json:"program"`
	PendingRewards  []json.RawMessage `json:"pending_rewards"`
	View            *panelCheckinView `json:"view"`
}

func (c *panelClient) publicMeta(ctx context.Context, cred sessionCred) panelPublicMeta {
	base := c.resolveBaseURL(cred)
	fallback := panelPublicMeta{
		FreeAPIBaseURL:      base + "/v1",
		AffiliateLinkOrigin: defaultAffiliateOrigin,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/status", nil)
	if err != nil {
		return fallback
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "")
	resp, err := c.client.Do(req)
	if err != nil {
		return fallback
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fallback
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, panelMaxBytes))
	if err != nil {
		return fallback
	}
	var payload struct {
		Data struct {
			QuotaPerUnit        float64 `json:"quota_per_unit"`
			AffiliateLinkOrigin string  `json:"affiliate_link_origin"`
			APIInfoEnabled      bool    `json:"api_info_enabled"`
			APIInfo             []struct {
				URL string `json:"url"`
			} `json:"api_info"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return fallback
	}
	if payload.Data.QuotaPerUnit > 0 {
		c.quotaMu.Lock()
		c.quotaPerUnit = payload.Data.QuotaPerUnit
		c.quotaMu.Unlock()
	}
	meta := fallback
	if origin := safeHTTPSOrigin(payload.Data.AffiliateLinkOrigin); origin != "" {
		meta.AffiliateLinkOrigin = origin
	}
	if payload.Data.APIInfoEnabled && len(payload.Data.APIInfo) > 0 {
		if root := safeHTTPSRoot(payload.Data.APIInfo[0].URL); root != "" {
			meta.FreeAPIBaseURL = strings.TrimRight(root, "/") + "/v1"
		}
	}
	return meta
}

func safeHTTPSOrigin(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	return "https://" + parsed.Host
}

func safeHTTPSRoot(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return ""
	}
	path := strings.TrimRight(parsed.Path, "/")
	path = strings.TrimSuffix(path, "/v1")
	return "https://" + parsed.Host + path
}

func (c *panelClient) freeTokenSelf(ctx context.Context, cred sessionCred) (panelFreeTokenSelf, error) {
	data, err := c.doJSON(ctx, cred, http.MethodGet, "/api/free-token/self", nil)
	if err != nil {
		return panelFreeTokenSelf{}, err
	}
	var result panelFreeTokenSelf
	if json.Unmarshal(data, &result) != nil {
		return panelFreeTokenSelf{}, coded("invalid_response", messageInvalidResponse)
	}
	return result, nil
}

func (c *panelClient) freeTokenCredential(ctx context.Context, cred sessionCred) (string, error) {
	data, err := c.doJSON(ctx, cred, http.MethodPost, "/api/free-token/self/credential", map[string]any{})
	if err != nil {
		return "", err
	}
	var payload struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(data, &payload) != nil {
		return "", coded("invalid_response", messageInvalidResponse)
	}
	key := formatSecretKey(payload.Key)
	if key == "" {
		return "", coded("invalid_response", messageInvalidResponse)
	}
	return key, nil
}

func (c *panelClient) freeTokenInvite(ctx context.Context, cred sessionCred) (panelFreeTokenInvite, error) {
	data, err := c.doJSON(ctx, cred, http.MethodGet, "/api/free-token/invite", nil)
	if err != nil {
		return panelFreeTokenInvite{}, err
	}
	var result panelFreeTokenInvite
	if json.Unmarshal(data, &result) != nil {
		return panelFreeTokenInvite{}, coded("invalid_response", messageInvalidResponse)
	}
	return result, nil
}

func (c *panelClient) freeTokenCheckinStatus(ctx context.Context, cred sessionCred) (panelFreeTokenCheckin, error) {
	data, err := c.doJSON(ctx, cred, http.MethodGet, "/api/free-token/checkin", nil)
	if err != nil {
		return panelFreeTokenCheckin{}, err
	}
	var result panelFreeTokenCheckin
	if json.Unmarshal(data, &result) != nil {
		return panelFreeTokenCheckin{}, coded("invalid_response", messageInvalidResponse)
	}
	return result, nil
}

func (c *panelClient) freeTokenCheckin(ctx context.Context, cred sessionCred) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.resolveBaseURL(cred)+"/api/free-token/checkin", bytes.NewReader([]byte("{}")))
	if err != nil {
		return coded("internal", messageInternal)
	}
	request.GetBody = nil
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", "")
	if cred.Cookie != "" {
		request.Header.Set("Cookie", "session="+cred.Cookie)
	}
	if cred.UserID > 0 {
		request.Header.Set("New-Api-User", strconv.FormatInt(cred.UserID, 10))
	}
	response, err := c.client.Do(request)
	if err != nil {
		return coded("panel_unavailable", messagePanelUnavailable)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, panelMaxBytes+1))
	if err != nil || len(raw) > panelMaxBytes {
		return coded("invalid_response", messageInvalidResponse)
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return coded("panel_unauthorized", messagePanelUnauthorized)
	}
	var env newAPIEnvelope
	if json.Unmarshal(raw, &env) != nil {
		return coded("invalid_response", messageInvalidResponse)
	}
	if strings.Contains(strings.ToLower(env.Code), "captcha") {
		return coded("captcha_required", messageCaptchaRequired)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 || !env.Success {
		if env.Code == "dashboard_auth_required" || strings.Contains(strings.ToLower(env.Message), "unauthorized") {
			return coded("panel_unauthorized", messagePanelUnauthorized)
		}
		return coded("panel_rejected", messagePanelRejected)
	}
	return nil
}

func formatSecretKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 512 {
		return ""
	}
	if strings.HasPrefix(trimmed, "sk-") {
		return trimmed
	}
	return "sk-" + trimmed
}

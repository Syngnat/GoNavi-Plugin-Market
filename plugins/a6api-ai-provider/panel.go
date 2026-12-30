package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultPanelBaseURL = "https://a6api.cc"
	defaultQuotaPerUnit = 500000.0
	panelTimeout        = 8 * time.Second
	panelMaxBytes       = 2 << 20
	panelKeyPageSize    = 100
	maxKeyPages         = 20
	maxListedModels     = 512
	maxModelIDBytes     = 128
	maxModelNameBytes   = 120
	maxModelContextWin  = 20_000_000
)

type sessionCred struct {
	Origin string
	Cookie string
	UserID int64
}

func (c sessionCred) baseURL(override string) string {
	if override != "" {
		return strings.TrimRight(override, "/")
	}
	if origin := allowedPanelOrigin(c.Origin); origin != "" {
		return origin
	}
	return defaultPanelBaseURL
}

type panelModel struct {
	ID            string
	Name          string
	ContextWindow int
}

type panelAccount struct {
	ID           int64   `json:"id"`
	Username     string  `json:"username"`
	DisplayName  string  `json:"display_name"`
	Email        string  `json:"email"`
	Role         int64   `json:"role"`
	Status       int64   `json:"status"`
	Quota        float64 `json:"quota"`
	UsedQuota    float64 `json:"used_quota"`
	AffQuota     float64 `json:"aff_quota"`
	RequestCount int64   `json:"request_count"`
	Group        string  `json:"group"`
}

func (a panelAccount) identityEmail() string {
	for _, value := range []string{a.Email, a.DisplayName, a.Username} {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func (a panelAccount) roleName() string {
	switch {
	case a.Role >= 100:
		return "root"
	case a.Role >= 10:
		return "admin"
	default:
		return "user"
	}
}

func (a panelAccount) statusName() string {
	if a.Status == 1 {
		return "active"
	}
	return "disabled"
}

type panelToken struct {
	ID                 int64   `json:"id"`
	UserID             int64   `json:"user_id"`
	Key                string  `json:"key"`
	Status             int64   `json:"status"`
	Name               string  `json:"name"`
	CreatedTime        int64   `json:"created_time"`
	AccessedTime       int64   `json:"accessed_time"`
	ExpiredTime        int64   `json:"expired_time"`
	RemainQuota        float64 `json:"remain_quota"`
	UnlimitedQuota     bool    `json:"unlimited_quota"`
	ModelLimitsEnabled bool    `json:"model_limits_enabled"`
	ModelLimits        string  `json:"model_limits"`
	AllowIPs           string  `json:"allow_ips"`
	UsedQuota          float64 `json:"used_quota"`
	Group              string  `json:"group"`
}

func (t panelToken) statusName() string {
	switch t.Status {
	case 1:
		return "active"
	case 2:
		return "inactive"
	case 3:
		return "expired"
	case 4:
		return "exhausted"
	default:
		return "inactive"
	}
}

type panelGroup struct {
	ID             int64
	Name           string
	Description    string
	RateMultiplier float64
}

type panelClient struct {
	baseURL      string
	client       *http.Client
	quotaMu      sync.Mutex
	quotaPerUnit float64
}

func newPanelClient() *panelClient {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout: 6 * time.Second, KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:    6 * time.Second,
		ResponseHeaderTimeout:  panelTimeout,
		MaxResponseHeaderBytes: 32 << 10,
		MaxConnsPerHost:        8,
		DisableKeepAlives:      true,
	}
	return &panelClient{
		client: &http.Client{
			Timeout:   panelTimeout,
			Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

type newAPIEnvelope struct {
	Success bool            `json:"success"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (c *panelClient) resolveBaseURL(cred sessionCred) string {
	return cred.baseURL(c.baseURL)
}

func (c *panelClient) quotaUnit(ctx context.Context, cred sessionCred) float64 {
	c.quotaMu.Lock()
	cached := c.quotaPerUnit
	c.quotaMu.Unlock()
	if cached > 0 {
		return cached
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.resolveBaseURL(cred)+"/api/status", nil)
	if err != nil {
		return defaultQuotaPerUnit
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "")
	resp, err := c.client.Do(req)
	if err != nil {
		return defaultQuotaPerUnit
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return defaultQuotaPerUnit
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, panelMaxBytes))
	if err != nil {
		return defaultQuotaPerUnit
	}
	var payload struct {
		Data struct {
			QuotaPerUnit float64 `json:"quota_per_unit"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &payload) == nil && payload.Data.QuotaPerUnit > 0 {
		c.quotaMu.Lock()
		c.quotaPerUnit = payload.Data.QuotaPerUnit
		c.quotaMu.Unlock()
		return payload.Data.QuotaPerUnit
	}
	return defaultQuotaPerUnit
}

func (c *panelClient) doJSON(ctx context.Context, cred sessionCred, method, path string, body any) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, coded("internal", messageInternal)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.resolveBaseURL(cred)+path, reader)
	if err != nil {
		return nil, coded("internal", messageInternal)
	}
	request.GetBody = nil
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if cred.Cookie != "" {
		request.Header.Set("Cookie", "session="+cred.Cookie)
	}
	if cred.UserID > 0 {
		request.Header.Set("New-Api-User", strconv.FormatInt(cred.UserID, 10))
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, coded("panel_unavailable", messagePanelUnavailable)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, panelMaxBytes+1))
	if err != nil || len(raw) > panelMaxBytes {
		return nil, coded("invalid_response", messageInvalidResponse)
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return nil, coded("panel_unauthorized", messagePanelUnauthorized)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, coded("panel_rejected", messagePanelRejected)
	}
	var env newAPIEnvelope
	if json.Unmarshal(raw, &env) != nil {
		return nil, coded("invalid_response", messageInvalidResponse)
	}
	if !env.Success {
		if env.Code == "dashboard_auth_required" || strings.Contains(strings.ToLower(env.Message), "unauthorized") {
			return nil, coded("panel_unauthorized", messagePanelUnauthorized)
		}
		return nil, coded("panel_rejected", messagePanelRejected)
	}
	return env.Data, nil
}

func (c *panelClient) me(ctx context.Context, cred sessionCred) (panelAccount, error) {
	data, err := c.doJSON(ctx, cred, http.MethodGet, "/api/user/self", nil)
	if err != nil {
		return panelAccount{}, err
	}
	var account panelAccount
	if json.Unmarshal(data, &account) != nil || account.ID <= 0 {
		return panelAccount{}, coded("invalid_response", messageInvalidResponse)
	}
	return account, nil
}

func parseTokenPage(data json.RawMessage) ([]panelToken, int, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []panelToken{}, 0, nil
	}
	if trimmed[0] == '[' {
		var items []panelToken
		if json.Unmarshal(trimmed, &items) != nil {
			return nil, 0, coded("invalid_response", messageInvalidResponse)
		}
		return items, len(items), nil
	}
	var page struct {
		Items []panelToken `json:"items"`
		Total int          `json:"total"`
	}
	if json.Unmarshal(trimmed, &page) != nil {
		return nil, 0, coded("invalid_response", messageInvalidResponse)
	}
	return page.Items, page.Total, nil
}

func normalizeSecretKey(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.Contains(trimmed, "*") {
		return ""
	}
	if strings.HasPrefix(trimmed, "sk-") {
		return trimmed
	}
	return "sk-" + trimmed
}

func (c *panelClient) batchRevealKeys(ctx context.Context, cred sessionCred, ids []int64) map[int64]string {
	revealed := make(map[int64]string, len(ids))
	if len(ids) == 0 {
		return revealed
	}
	data, err := c.doJSON(ctx, cred, http.MethodPost, "/api/token/batch/keys", map[string]any{"ids": ids})
	if err == nil {
		var batch struct {
			Keys map[string]string `json:"keys"`
		}
		if json.Unmarshal(data, &batch) == nil && len(batch.Keys) > 0 {
			for rawID, val := range batch.Keys {
				if id, parseErr := strconv.ParseInt(rawID, 10, 64); parseErr == nil && id > 0 {
					if key := normalizeSecretKey(val); key != "" {
						revealed[id] = key
					}
				}
			}
			return revealed
		}
		var flat map[string]string
		if json.Unmarshal(data, &flat) == nil && len(flat) > 0 {
			for rawID, val := range flat {
				if id, parseErr := strconv.ParseInt(rawID, 10, 64); parseErr == nil && id > 0 {
					if key := normalizeSecretKey(val); key != "" {
						revealed[id] = key
					}
				}
			}
			return revealed
		}
	}
	// Fallback to per-key reveal when batch endpoint is unavailable.
	for _, id := range ids {
		if key := c.revealSingleKey(ctx, cred, id); key != "" {
			revealed[id] = key
		}
	}
	return revealed
}

func (c *panelClient) revealSingleKey(ctx context.Context, cred sessionCred, id int64) string {
	data, err := c.doJSON(ctx, cred, http.MethodPost, "/api/token/"+strconv.FormatInt(id, 10)+"/key", map[string]any{})
	if err != nil {
		return ""
	}
	var payload struct {
		Key string `json:"key"`
	}
	if json.Unmarshal(data, &payload) == nil {
		return normalizeSecretKey(payload.Key)
	}
	return ""
}

func (c *panelClient) keys(ctx context.Context, cred sessionCred) ([]panelToken, error) {
	all := make([]panelToken, 0, panelKeyPageSize)
	for page := 1; page <= maxKeyPages; page++ {
		path := "/api/token/?p=" + strconv.Itoa(page) + "&size=" + strconv.Itoa(panelKeyPageSize)
		data, err := c.doJSON(ctx, cred, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		items, total, err := parseTokenPage(data)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) == 0 || (total > 0 && len(all) >= total) || len(items) < panelKeyPageSize {
			break
		}
	}
	needReveal := make([]int64, 0, len(all))
	for i := range all {
		if normalized := normalizeSecretKey(all[i].Key); normalized != "" {
			all[i].Key = normalized
		} else if all[i].ID > 0 {
			needReveal = append(needReveal, all[i].ID)
		}
	}
	if len(needReveal) > 0 {
		revealed := c.batchRevealKeys(ctx, cred, needReveal)
		for i := range all {
			if key, ok := revealed[all[i].ID]; ok {
				all[i].Key = key
			}
		}
	}
	return all, nil
}

func (c *panelClient) tokenDetail(ctx context.Context, cred sessionCred, id int64) (panelToken, error) {
	data, err := c.doJSON(ctx, cred, http.MethodGet, "/api/token/"+strconv.FormatInt(id, 10), nil)
	if err != nil {
		return panelToken{}, err
	}
	var token panelToken
	if json.Unmarshal(data, &token) != nil || token.ID <= 0 {
		return panelToken{}, coded("invalid_response", messageInvalidResponse)
	}
	return token, nil
}

func (c *panelClient) groups(ctx context.Context, cred sessionCred) ([]panelGroup, error) {
	data, err := c.doJSON(ctx, cred, http.MethodGet, "/api/user/self/groups", nil)
	if err != nil {
		// Some New API configurations disable group listing; degrade to empty cleanly.
		if codeOf(err) == "panel_rejected" {
			return []panelGroup{}, nil
		}
		return nil, err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return []panelGroup{}, nil
	}
	var rawMap map[string]struct {
		Desc  string  `json:"desc"`
		Ratio float64 `json:"ratio"`
	}
	if json.Unmarshal(trimmed, &rawMap) != nil {
		return []panelGroup{}, nil
	}
	names := make([]string, 0, len(rawMap))
	for name := range rawMap {
		if strings.TrimSpace(name) != "" {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		pi, pj := groupSortRank(names[i]), groupSortRank(names[j])
		if pi != pj {
			return pi < pj
		}
		return names[i] < names[j]
	})
	groups := make([]panelGroup, 0, len(names))
	for index, name := range names {
		entry := rawMap[name]
		groups = append(groups, panelGroup{
			ID:             int64(index + 1),
			Name:           name,
			Description:    strings.TrimSpace(entry.Desc),
			RateMultiplier: entry.Ratio,
		})
	}
	return groups, nil
}

func groupSortRank(name string) int {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "auto":
		return 0
	case "default":
		return 1
	default:
		return 2
	}
}

func (c *panelClient) createKey(ctx context.Context, cred sessionCred, name, groupName string) (panelToken, error) {
	before, _ := c.keys(ctx, cred)
	existing := make(map[int64]bool, len(before))
	for _, item := range before {
		existing[item.ID] = true
	}
	payload := map[string]any{
		"name":                 name,
		"remain_quota":         0,
		"unlimited_quota":      true,
		"expired_time":         -1,
		"model_limits_enabled": false,
		"model_limits":         "",
		"allow_ips":            "",
		"group":                groupName,
	}
	data, err := c.doJSON(ctx, cred, http.MethodPost, "/api/token/", payload)
	if err != nil {
		return panelToken{}, err
	}
	var created panelToken
	if len(bytes.TrimSpace(data)) > 0 && json.Unmarshal(data, &created) == nil && created.ID > 0 {
		if normalized := normalizeSecretKey(created.Key); normalized != "" {
			created.Key = normalized
		} else if full := c.revealSingleKey(ctx, cred, created.ID); full != "" {
			created.Key = full
		}
		return created, nil
	}
	// New API POST /api/token/ commonly returns empty data; re-read to locate the new token.
	after, err := c.keys(ctx, cred)
	if err != nil {
		return panelToken{}, err
	}
	for _, item := range after {
		if !existing[item.ID] && item.Name == name {
			return item, nil
		}
	}
	for _, item := range after {
		if !existing[item.ID] {
			return item, nil
		}
	}
	return panelToken{Name: name, Group: groupName, Status: 1, UnlimitedQuota: true}, nil
}

func (c *panelClient) updateKey(ctx context.Context, cred sessionCred, id int64, name string, groupName *string) (panelToken, error) {
	current, err := c.tokenDetail(ctx, cred, id)
	if err != nil {
		return panelToken{}, err
	}
	targetGroup := current.Group
	if groupName != nil {
		targetGroup = *groupName
	}
	payload := map[string]any{
		"id":                   current.ID,
		"name":                 name,
		"status":               current.Status,
		"remain_quota":         current.RemainQuota,
		"unlimited_quota":      current.UnlimitedQuota,
		"expired_time":         current.ExpiredTime,
		"model_limits_enabled": current.ModelLimitsEnabled,
		"model_limits":         current.ModelLimits,
		"allow_ips":            current.AllowIPs,
		"group":                targetGroup,
	}
	if _, err := c.doJSON(ctx, cred, http.MethodPut, "/api/token/", payload); err != nil {
		return panelToken{}, err
	}
	current.Name = name
	current.Group = targetGroup
	if normalized := normalizeSecretKey(current.Key); normalized != "" {
		current.Key = normalized
	} else if full := c.revealSingleKey(ctx, cred, id); full != "" {
		current.Key = full
	}
	return current, nil
}

func (c *panelClient) deleteKey(ctx context.Context, cred sessionCred, id int64) error {
	_, err := c.doJSON(ctx, cred, http.MethodDelete, "/api/token/"+strconv.FormatInt(id, 10)+"/", nil)
	return err
}

func (c *panelClient) models(ctx context.Context, cred sessionCred, apiKey string) ([]panelModel, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.resolveBaseURL(cred)+"/v1/models", nil)
	if err != nil {
		return nil, coded("internal", messageInternal)
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "")
	request.Header.Set("Authorization", "Bearer "+apiKey)
	response, err := c.client.Do(request)
	if err != nil {
		return nil, coded("panel_unavailable", messagePanelUnavailable)
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, panelMaxBytes+1))
	if err != nil || len(raw) > panelMaxBytes {
		return nil, coded("invalid_response", messageInvalidResponse)
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return nil, coded("panel_unauthorized", messagePanelUnauthorized)
	}
	if response.StatusCode != http.StatusOK {
		return nil, coded("panel_rejected", messagePanelRejected)
	}
	var payload struct {
		Data []struct {
			ID               string `json:"id"`
			Name             string `json:"name"`
			DisplayName      string `json:"display_name"`
			ContextLength    int    `json:"context_length"`
			ContextWindow    int    `json:"context_window"`
			MaxContextLength int    `json:"max_context_length"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil, coded("invalid_response", messageInvalidResponse)
	}
	models := make([]panelModel, 0, len(payload.Data))
	seen := make(map[string]bool, len(payload.Data))
	for _, entry := range payload.Data {
		id := strings.TrimSpace(entry.ID)
		if id == "" || len(id) > maxModelIDBytes || !utf8.ValidString(id) || seen[id] {
			continue
		}
		seen[id] = true
		name := strings.TrimSpace(entry.DisplayName)
		if name == "" {
			name = strings.TrimSpace(entry.Name)
		}
		if len(name) > maxModelNameBytes || !utf8.ValidString(name) {
			name = ""
		}
		contextWin := firstBoundedPositive(entry.ContextWindow, entry.ContextLength, entry.MaxContextLength)
		models = append(models, panelModel{ID: id, Name: name, ContextWindow: contextWin})
		if len(models) >= maxListedModels {
			break
		}
	}
	return models, nil
}

func firstBoundedPositive(values ...int) int {
	for _, value := range values {
		if value > 0 && value <= maxModelContextWin {
			return value
		}
	}
	return 0
}

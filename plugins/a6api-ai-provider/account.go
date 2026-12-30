package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	dataEnvVariable = "GONAVI_PLUGIN_DATA"
	accountFileName = "account.json"
	maxAccountBytes = 64 << 10

	stateReady     = "ready"
	statePending   = "pending"
	stateClosed    = "closed"
	stateSignedOut = "signed_out"
)

// Fixed user-facing messages. Nothing derived from a response body is ever
// interpolated here, so no message can carry a session cookie or API key.
const (
	messageInternal          = "插件内部错误，请重试。"
	messageInvalidResponse   = "A6API 接口返回了无法解析的数据。"
	messagePanelUnavailable  = "连接 A6API 接口失败，请检查网络后重试。"
	messagePanelUnauthorized = "登录状态已失效，请重新登录。"
	messagePanelRejected     = "A6API 接口拒绝了这次请求。"
	messageNotSignedIn       = "尚未登录，请先打开登录浏览器。"
	messageCDPUnavailable    = "浏览器调试端口不可用，请重新打开登录浏览器。"
	messageChromeMissing     = "未找到 Chrome，请安装 Chrome 或设置 GONAVI_A6API_CHROME。"
	messageChromeFailed      = "Chrome 启动失败，请关闭本插件打开的浏览器后重试。"
	messageStoreFailed       = "本地账号存储读写失败。"
	messageInvalidName       = "密钥名称无效。"
	messageInvalidID         = "密钥标识无效。"
)

type codedError struct {
	code    string
	message string
}

func (e *codedError) Error() string { return e.message }

func coded(code, message string) error { return &codedError{code: code, message: message} }

func codeOf(err error) string {
	var failure *codedError
	if errors.As(err, &failure) {
		return failure.code
	}
	return "internal"
}

type accountFailure struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type outcome struct {
	OK    bool            `json:"ok"`
	Data  any             `json:"data,omitempty"`
	Error *accountFailure `json:"error,omitempty"`
}

func success(data any) outcome { return outcome{OK: true, Data: data} }

func rejected(err error) outcome {
	var failure *codedError
	if errors.As(err, &failure) {
		return outcome{Error: &accountFailure{Code: failure.code, Message: failure.message}}
	}
	return outcome{Error: &accountFailure{Code: "internal", Message: messageInternal}}
}

// accountRecord is the on-disk session (0600). Session cookies stay in this file
// only; they are never logged, echoed in errors, or returned to the UI.
type accountRecord struct {
	SessionCookie string `json:"sessionCookie"`
	Origin        string `json:"origin"`
	UserID        int64  `json:"userId"`
	SavedAt       int64  `json:"savedAt"`
}

func (r accountRecord) cred() sessionCred {
	return sessionCred{Origin: r.Origin, Cookie: r.SessionCookie, UserID: r.UserID}
}

type sessionSource interface {
	snapshot(ctx context.Context) (sessionSnapshot, bool, error)
}

type accountService struct {
	dataDir string
	panel   *panelClient
	source  sessionSource
	chrome  *chromeLauncher
	now     func() time.Time
	mu      sync.Mutex
}

func newAccountService() *accountService {
	dataDir := os.Getenv(dataEnvVariable)
	if dataDir == "" {
		base, err := os.UserConfigDir()
		if err != nil {
			base = os.TempDir()
		}
		dataDir = filepath.Join(base, "GoNavi", "a6api-ai-provider")
	}
	return &accountService{
		dataDir: dataDir,
		panel:   newPanelClient(),
		source:  newCDPSource(dataDir),
		chrome:  newChromeLauncher(dataDir),
		now:     time.Now,
	}
}

type loginResult struct {
	Started bool `json:"started"`
}

type pollResult struct {
	State string    `json:"state"`
	User  *userHint `json:"user,omitempty"`
}

type statusResult struct {
	State          string  `json:"state"`
	Reason         string  `json:"reason,omitempty"`
	UserID         int64   `json:"userId,omitempty"`
	Email          string  `json:"email,omitempty"`
	Role           string  `json:"role,omitempty"`
	Balance        float64 `json:"balance"`
	FrozenBalance  float64 `json:"frozenBalance"`
	TotalRecharged float64 `json:"totalRecharged"`
	Concurrency    int64   `json:"concurrency"`
	Status         string  `json:"status,omitempty"`
	LastActiveAt   string  `json:"lastActiveAt,omitempty"`
}

type keyItem struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	Key            string  `json:"key"`
	Status         string  `json:"status"`
	GroupID        int64   `json:"groupId,omitempty"`
	GroupName      string  `json:"groupName,omitempty"`
	RateMultiplier float64 `json:"rateMultiplier"`
	Platform       string  `json:"platform,omitempty"`
	Quota          float64 `json:"quota"`
	QuotaUsed      float64 `json:"quotaUsed"`
	LastUsedAt     string  `json:"lastUsedAt,omitempty"`
}

type keyListResult struct {
	State string    `json:"state"`
	Items []keyItem `json:"items"`
}

type logoutResult struct {
	State string `json:"state"`
}

func roundCurrency(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return math.Round(value*10000) / 10000
}

func (s *accountService) login(ctx context.Context, _ json.RawMessage) (any, error) {
	if err := s.chrome.ensure(ctx); err != nil {
		if errors.Is(err, errChromeMissing) {
			return rejected(coded("chrome_missing", messageChromeMissing)), nil
		}
		return rejected(coded("chrome_failed", messageChromeFailed)), nil
	}
	return success(loginResult{Started: true}), nil
}

func (s *accountService) poll(ctx context.Context, _ json.RawMessage) (any, error) {
	snap, ok, err := s.source.snapshot(ctx)
	if err != nil {
		if errors.Is(err, errBrowserClosed) {
			s.chrome.stop()
			return success(pollResult{State: stateClosed}), nil
		}
		return rejected(coded("cdp_unavailable", messageCDPUnavailable)), nil
	}
	if !ok {
		return success(pollResult{State: statePending}), nil
	}
	cred := sessionCred{Origin: snap.Origin, Cookie: snap.SessionCookie, UserID: snap.UserID}
	account, err := s.panel.me(ctx, cred)
	if err != nil {
		if codeOf(err) == "panel_unauthorized" {
			return success(pollResult{State: statePending}), nil
		}
		return rejected(err), nil
	}
	if err = s.saveRecord(accountRecord{
		SessionCookie: snap.SessionCookie,
		Origin:        snap.Origin,
		UserID:        account.ID,
	}); err != nil {
		return rejected(coded("store_failed", messageStoreFailed)), nil
	}
	s.chrome.stop()
	email := account.identityEmail()
	if email == "" {
		email = snap.Email
	}
	return success(pollResult{
		State: stateReady,
		User:  &userHint{UserID: account.ID, Email: email},
	}), nil
}

func (s *accountService) status(ctx context.Context, _ json.RawMessage) (any, error) {
	record, ok := s.loadRecord()
	if !ok {
		return success(statusResult{State: stateSignedOut}), nil
	}
	cred := record.cred()
	account, err := s.panel.me(ctx, cred)
	if err != nil {
		if codeOf(err) == "panel_unauthorized" {
			s.clearRecordIf(record.SessionCookie)
			return success(statusResult{State: stateSignedOut, Reason: "expired"}), nil
		}
		return rejected(err), nil
	}
	unit := s.panel.quotaUnit(ctx, cred)
	balance := roundCurrency(account.Quota / unit)
	total := roundCurrency((account.Quota + account.UsedQuota) / unit)
	return success(statusResult{
		State:          stateReady,
		UserID:         account.ID,
		Email:          account.identityEmail(),
		Role:           account.roleName(),
		Balance:        balance,
		FrozenBalance:  roundCurrency(account.AffQuota / unit),
		TotalRecharged: total,
		Concurrency:    account.RequestCount,
		Status:         account.statusName(),
	}), nil
}

func (s *accountService) keys(ctx context.Context, _ json.RawMessage) (any, error) {
	record, err := s.session()
	if err != nil {
		return rejected(err), nil
	}
	cred := record.cred()
	tokens, err := s.panel.keys(ctx, cred)
	if err != nil {
		if codeOf(err) == "panel_unauthorized" {
			s.clearRecordIf(record.SessionCookie)
		}
		return rejected(err), nil
	}
	groups, _ := s.panel.groups(ctx, cred)
	unit := s.panel.quotaUnit(ctx, cred)
	items := make([]keyItem, 0, len(tokens))
	for _, token := range tokens {
		items = append(items, mapToken(token, groups, unit))
	}
	return success(keyListResult{State: stateReady, Items: items}), nil
}

func (s *accountService) logout(_ context.Context, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	_ = os.Remove(filepath.Join(s.dataDir, accountFileName))
	s.mu.Unlock()
	s.chrome.stop()
	return success(logoutResult{State: stateSignedOut}), nil
}

func (s *accountService) session() (accountRecord, error) {
	record, ok := s.loadRecord()
	if !ok {
		return accountRecord{}, coded("not_signed_in", messageNotSignedIn)
	}
	return record, nil
}

func (s *accountService) loadRecord() (accountRecord, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(filepath.Join(s.dataDir, accountFileName))
	if err != nil || len(raw) == 0 || len(raw) > maxAccountBytes {
		return accountRecord{}, false
	}
	var record accountRecord
	if json.Unmarshal(raw, &record) != nil || record.SessionCookie == "" {
		return accountRecord{}, false
	}
	return record, true
}

func (s *accountService) saveRecord(record accountRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dataDir, 0o700); err != nil {
		return err
	}
	record.SavedAt = s.now().Unix()
	return writeJSONFile(filepath.Join(s.dataDir, accountFileName), record)
}

func (s *accountService) clearRecordIf(sessionCookie string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.dataDir, accountFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var current accountRecord
	if json.Unmarshal(raw, &current) != nil || current.SessionCookie == sessionCookie {
		_ = os.Remove(path)
	}
}

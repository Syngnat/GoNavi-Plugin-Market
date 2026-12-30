package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	primaryPanelOrigin  = "https://a6api.cc"
	fallbackPanelOrigin = "https://a6api.shop"
	cdpTimeout          = 4 * time.Second
	cdpMaxListed        = 32

	// sessionExpression reads the New API / A6API client-side session metadata in
	// one round trip. The expression is a fixed literal: no user input is interpolated.
	sessionExpression = `JSON.stringify({href:location.href,origin:location.origin,` +
		`session_user_id:localStorage.getItem('a6api_session_user_id')||sessionStorage.getItem('a6api_session_user_id')||'',` +
		`user:localStorage.getItem('user')||''})`
)

var (
	errCDPUnavailable = errors.New("devtools endpoint unavailable")
	errBrowserClosed  = errors.New("login browser closed")
)

// sessionSnapshot holds the panel session cookie and user identity read from
// the private browser. Session cookies never leave the backend process.
type sessionSnapshot struct {
	SessionCookie string
	Origin        string
	UserID        int64
	Email         string
}

type cdpTarget struct {
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

type cdpEvalFrame struct {
	ID     int `json:"id"`
	Result struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type cdpCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
}

type cdpCookiesFrame struct {
	ID     int `json:"id"`
	Result struct {
		Cookies []cdpCookie `json:"cookies"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type cdpSource struct {
	dataDir string
	client  *http.Client
	dial    func(string) (*wsConn, error)
}

func newCDPSource(dataDir string) *cdpSource {
	return &cdpSource{dataDir: dataDir, dial: dialWebSocket, client: devtoolsHTTPClient()}
}

func devtoolsHTTPClient() *http.Client {
	return &http.Client{
		Timeout: chromeProbeTime,
		Transport: &http.Transport{
			Proxy:               nil,
			DisableKeepAlives:   true,
			DisableCompression:  true,
			MaxConnsPerHost:     2,
			TLSHandshakeTimeout: chromeProbeTime,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func allowedPanelOrigin(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return ""
	}
	origin := "https://" + strings.ToLower(parsed.Host)
	if origin == primaryPanelOrigin || origin == fallbackPanelOrigin {
		return origin
	}
	return ""
}

func browserSocket(port int) (string, error) {
	request, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/json/version", nil)
	if err != nil {
		return "", errCDPUnavailable
	}
	client := devtoolsHTTPClient()
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		return "", errCDPUnavailable
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", errCDPUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	if err != nil {
		return "", errCDPUnavailable
	}
	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if json.Unmarshal(raw, &version) != nil || !strings.HasPrefix(version.WebSocketDebuggerURL, "ws://") || len(version.WebSocketDebuggerURL) > 2048 {
		return "", errCDPUnavailable
	}
	return version.WebSocketDebuggerURL, nil
}

// snapshot reads the A6API session cookie and user metadata when the browser
// holds an active sign-in. Returns errBrowserClosed when the login browser or
// all of its page windows have been closed.
func (s *cdpSource) snapshot(ctx context.Context) (sessionSnapshot, bool, error) {
	state, ok := readSession(s.dataDir)
	if !ok {
		return sessionSnapshot{}, false, errBrowserClosed
	}
	targets, err := s.targets(ctx, state.Port)
	if err != nil {
		return sessionSnapshot{}, false, errBrowserClosed
	}
	target, ok := pickTarget(targets)
	if !ok {
		return sessionSnapshot{}, false, errBrowserClosed
	}
	conn, err := s.dial(target.WebSocketDebuggerURL)
	if err != nil {
		return sessionSnapshot{}, false, nil
	}
	defer func() { _ = conn.Close() }()

	metaRaw, err := evaluate(ctx, conn, 1, sessionExpression)
	if err != nil {
		return sessionSnapshot{}, false, nil
	}
	snap := parseSessionMetadata(metaRaw)
	if snap.Origin == "" {
		snap.Origin = allowedPanelOrigin(target.URL)
	}
	if snap.Origin == "" {
		return sessionSnapshot{}, false, nil
	}
	cookies, err := readCookies(ctx, conn, 2, []string{snap.Origin})
	if err != nil {
		return sessionSnapshot{}, false, nil
	}
	snap.SessionCookie = extractSessionCookie(cookies)
	if snap.SessionCookie == "" {
		return sessionSnapshot{}, false, nil
	}
	return snap, true, nil
}

func (s *cdpSource) targets(ctx context.Context, port int) ([]cdpTarget, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+"/json/list", nil)
	if err != nil {
		return nil, errCDPUnavailable
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, errCDPUnavailable
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, errCDPUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil || len(raw) == 0 {
		return nil, errCDPUnavailable
	}
	var targets []cdpTarget
	if json.Unmarshal(raw, &targets) != nil || len(targets) > cdpMaxListed {
		return nil, errCDPUnavailable
	}
	return targets, nil
}

// pickTarget prefers an A6API panel page (a6api.cc / a6api.shop), avoiding
// OAuth IdP popups (github.com / accounts.google.com) while sign-in is in progress.
func pickTarget(targets []cdpTarget) (cdpTarget, bool) {
	var fallback cdpTarget
	found := false
	for _, target := range targets {
		if target.Type != "page" || target.WebSocketDebuggerURL == "" || !strings.HasPrefix(target.WebSocketDebuggerURL, "ws://") {
			continue
		}
		if allowedPanelOrigin(target.URL) != "" {
			return target, true
		}
		if !found {
			fallback, found = target, true
		}
	}
	return fallback, found
}

func setConnDeadline(ctx context.Context, conn *wsConn) (time.Time, error) {
	deadline := time.Now().Add(cdpTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	return deadline, conn.conn.SetDeadline(deadline)
}

func evaluate(ctx context.Context, conn *wsConn, id int, expression string) (string, error) {
	payload, err := json.Marshal(map[string]any{
		"id":     id,
		"method": "Runtime.evaluate",
		"params": map[string]any{"expression": expression, "returnByValue": true, "awaitPromise": true},
	})
	if err != nil {
		return "", errCDPUnavailable
	}
	if err := conn.writeFrame(wsOpcodeText, payload); err != nil {
		return "", errCDPUnavailable
	}
	deadline, err := setConnDeadline(ctx, conn)
	if err != nil {
		return "", errCDPUnavailable
	}
	for time.Now().Before(deadline) {
		raw, err := conn.readText()
		if err != nil {
			return "", errCDPUnavailable
		}
		var frame cdpEvalFrame
		if json.Unmarshal(raw, &frame) != nil || frame.ID != id {
			continue
		}
		if frame.Error != nil {
			return "", errCDPUnavailable
		}
		var value string
		if json.Unmarshal(frame.Result.Result.Value, &value) != nil {
			return "", errCDPUnavailable
		}
		return value, nil
	}
	return "", errCDPUnavailable
}

func readCookies(ctx context.Context, conn *wsConn, id int, urls []string) ([]cdpCookie, error) {
	payload, err := json.Marshal(map[string]any{
		"id":     id,
		"method": "Network.getCookies",
		"params": map[string]any{"urls": urls},
	})
	if err != nil {
		return nil, errCDPUnavailable
	}
	if err := conn.writeFrame(wsOpcodeText, payload); err != nil {
		return nil, errCDPUnavailable
	}
	deadline, err := setConnDeadline(ctx, conn)
	if err != nil {
		return nil, errCDPUnavailable
	}
	for time.Now().Before(deadline) {
		raw, err := conn.readText()
		if err != nil {
			return nil, errCDPUnavailable
		}
		var frame cdpCookiesFrame
		if json.Unmarshal(raw, &frame) != nil || frame.ID != id {
			continue
		}
		if frame.Error != nil {
			return nil, errCDPUnavailable
		}
		return frame.Result.Cookies, nil
	}
	return nil, errCDPUnavailable
}

func extractSessionCookie(cookies []cdpCookie) string {
	for _, cookie := range cookies {
		if strings.EqualFold(strings.TrimSpace(cookie.Name), "session") {
			value := strings.TrimSpace(cookie.Value)
			if value != "" && len(value) <= 8192 {
				return value
			}
		}
	}
	return ""
}

func parseSessionMetadata(raw string) sessionSnapshot {
	if len(raw) == 0 || len(raw) > 64<<10 {
		return sessionSnapshot{}
	}
	var stored struct {
		Href          string `json:"href"`
		Origin        string `json:"origin"`
		SessionUserID string `json:"session_user_id"`
		User          string `json:"user"`
	}
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return sessionSnapshot{}
	}
	snap := sessionSnapshot{
		Origin: allowedPanelOrigin(stored.Origin),
	}
	if snap.Origin == "" {
		snap.Origin = allowedPanelOrigin(stored.Href)
	}
	if id, err := strconv.ParseInt(strings.TrimSpace(stored.SessionUserID), 10, 64); err == nil && id > 0 {
		snap.UserID = id
	}
	if user := strings.TrimSpace(stored.User); user != "" && len(user) <= 8192 {
		var profile struct {
			ID          json.Number `json:"id"`
			Email       string      `json:"email"`
			Username    string      `json:"username"`
			DisplayName string      `json:"display_name"`
		}
		if json.Unmarshal([]byte(user), &profile) == nil {
			if snap.UserID <= 0 {
				if id, err := profile.ID.Int64(); err == nil && id > 0 {
					snap.UserID = id
				}
			}
			for _, candidate := range []string{profile.Email, profile.DisplayName, profile.Username} {
				candidate = strings.TrimSpace(candidate)
				if candidate != "" && len(candidate) <= 320 {
					snap.Email = candidate
					break
				}
			}
		}
	}
	return snap
}

type userHint struct {
	UserID int64  `json:"userId,omitempty"`
	Email  string `json:"email,omitempty"`
}

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type stubSessionSource struct {
	snap sessionSnapshot
	ok   bool
	err  error
}

func (s *stubSessionSource) snapshot(_ context.Context) (sessionSnapshot, bool, error) {
	return s.snap, s.ok, s.err
}

func TestParseSessionMetadataAndOriginAllowlist(t *testing.T) {
	raw := `{"href":"https://a6api.cc/console/token","origin":"https://a6api.cc","session_user_id":"42","user":"{\"id\":42,\"email\":\"dev@example.com\",\"username\":\"dev\"}"}`
	snap := parseSessionMetadata(raw)
	if snap.Origin != "https://a6api.cc" || snap.UserID != 42 || snap.Email != "dev@example.com" {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
	if got := allowedPanelOrigin("https://a6api.shop/login"); got != "https://a6api.shop" {
		t.Fatalf("expected fallback origin, got %q", got)
	}
	if got := allowedPanelOrigin("https://evil.example.com"); got != "" {
		t.Fatalf("unexpected non-allowlisted origin %q", got)
	}
	cookie := extractSessionCookie([]cdpCookie{
		{Name: "other", Value: "x"},
		{Name: "session", Value: "abc123cookie"},
	})
	if cookie != "abc123cookie" {
		t.Fatalf("expected session cookie, got %q", cookie)
	}
}

func TestAccountFlowWithMockNewAPIServer(t *testing.T) {
	var createdName string
	var updatedPayload map[string]any
	var deletedID string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/status" {
			_, _ = w.Write([]byte(`{"success":true,"data":{"quota_per_unit":500000}}`))
			return
		}
		if r.URL.Path == "/v1/models" {
			if r.Header.Get("Authorization") != "Bearer sk-key-1" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4","name":"GPT-5.4","context_window":200000},{"id":"deepseek-chat"}]}`))
			return
		}
		if r.Header.Get("Cookie") != "session=sess-token-xyz" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"success":false,"code":"dashboard_auth_required"}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/self":
			_, _ = w.Write([]byte(`{"success":true,"data":{"id":77,"username":"alice","email":"alice@example.com","role":1,"status":1,"quota":5000000,"used_quota":1000000,"aff_quota":250000,"request_count":19,"group":"default"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/user/self/groups":
			_, _ = w.Write([]byte(`{"success":true,"data":{"default":{"desc":"Default","ratio":1},"auto":{"desc":"Auto","ratio":0.5}}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/token/":
			if createdName != "" {
				_, _ = w.Write([]byte(`{"success":true,"data":{"items":[{"id":1,"name":"Primary","key":"sk-***","status":1,"remain_quota":2000000,"used_quota":500000,"unlimited_quota":false,"accessed_time":1798600000,"group":"auto"},{"id":2,"name":"` + createdName + `","key":"","status":1,"unlimited_quota":true,"group":"default"}],"total":2}}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[{"id":1,"name":"Primary","key":"sk-***","status":1,"remain_quota":2000000,"used_quota":500000,"unlimited_quota":false,"accessed_time":1798600000,"group":"auto"}],"total":1}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/token/batch/keys":
			_, _ = w.Write([]byte(`{"success":true,"data":{"keys":{"1":"sk-key-1","2":"sk-key-2"}}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/token/1/key":
			_, _ = w.Write([]byte(`{"success":true,"data":{"key":"sk-key-1"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/token/2/key":
			_, _ = w.Write([]byte(`{"success":true,"data":{"key":"sk-key-2"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/token/":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			createdName, _ = body["name"].(string)
			_, _ = w.Write([]byte(`{"success":true,"data":null}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/token/1":
			_, _ = w.Write([]byte(`{"success":true,"data":{"id":1,"name":"Primary","key":"sk-***","status":1,"remain_quota":2000000,"used_quota":500000,"unlimited_quota":false,"expired_time":-1,"model_limits_enabled":true,"model_limits":"gpt-5.4","allow_ips":"1.2.3.4","group":"auto"}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/token/":
			_ = json.NewDecoder(r.Body).Decode(&updatedPayload)
			_, _ = w.Write([]byte(`{"success":true,"data":null}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/token/2":
			deletedID = "2"
			_, _ = w.Write([]byte(`{"success":true,"data":null}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/token/") && strings.HasSuffix(r.URL.Path, "/"):
			w.Header().Set("Location", strings.TrimSuffix(r.URL.Path, "/"))
			w.WriteHeader(http.StatusTemporaryRedirect)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	dataDir := t.TempDir()
	svc := &accountService{
		dataDir: dataDir,
		panel:   &panelClient{baseURL: server.URL, client: server.Client()},
		source: &stubSessionSource{
			snap: sessionSnapshot{SessionCookie: "sess-token-xyz", Origin: "https://a6api.cc", UserID: 77, Email: "alice@example.com"},
			ok:   true,
		},
		chrome: newChromeLauncher(dataDir),
		now:    func() time.Time { return time.Unix(1798620000, 0) },
	}

	// Poll persists verified session.
	rawPoll, err := svc.poll(context.Background(), nil)
	if err != nil {
		t.Fatalf("poll err: %v", err)
	}
	pollOut := rawPoll.(outcome)
	if !pollOut.OK || pollOut.Data.(pollResult).State != stateReady {
		t.Fatalf("unexpected poll outcome: %+v", pollOut)
	}

	// Status maps USD balance using quota_per_unit=500000.
	rawStatus, _ := svc.status(context.Background(), nil)
	st := rawStatus.(outcome).Data.(statusResult)
	if st.State != stateReady || st.Email != "alice@example.com" || st.Balance != 10 || st.TotalRecharged != 12 || st.FrozenBalance != 0.5 {
		t.Fatalf("unexpected status: %+v", st)
	}

	// Groups assigns deterministic 1-based IDs ("auto"=1, "default"=2).
	rawGroups, _ := svc.groups(context.Background(), nil)
	groups := rawGroups.(outcome).Data.(groupListResult).Items
	if len(groups) != 2 || groups[0].Name != "auto" || groups[0].ID != 1 || groups[1].Name != "default" || groups[1].ID != 2 {
		t.Fatalf("unexpected groups: %+v", groups)
	}

	// Keys hydrates masked key via /api/token/batch/keys.
	rawKeys, _ := svc.keys(context.Background(), nil)
	keys := rawKeys.(outcome).Data.(keyListResult).Items
	if len(keys) != 1 || keys[0].Key != "sk-key-1" || keys[0].GroupName != "auto" || keys[0].GroupID != 1 || keys[0].Quota != 5 || keys[0].QuotaUsed != 1 {
		t.Fatalf("unexpected keys: %+v", keys)
	}

	// Model scan aggregates models from /v1/models.
	rawModels, _ := svc.listModels(context.Background(), nil)
	models := rawModels.(outcome).Data.(modelListResult).Items
	if len(models) != 2 || models[0].ID != "deepseek-chat" || models[1].ID != "gpt-5.4" || models[1].ContextWindow != 200000 {
		t.Fatalf("unexpected models: %+v", models)
	}

	// Create key resolves groupId=2 -> "default" and returns newly created key.
	rawCreated, _ := svc.createKey(context.Background(), json.RawMessage(`{"name":"GoNavi Key","groupId":2}`))
	created := rawCreated.(outcome).Data.(keyItem)
	if created.ID != 2 || created.Name != "GoNavi Key" || created.Key != "sk-key-2" {
		t.Fatalf("unexpected created key: %+v", created)
	}

	// Update key preserves remain_quota, model_limits, and allow_ips from tokenDetail.
	rawUpdated, _ := svc.updateKey(context.Background(), json.RawMessage(`{"id":1,"name":"Renamed","groupId":2}`))
	if !rawUpdated.(outcome).OK {
		t.Fatalf("updateKey failed: %+v", rawUpdated)
	}
	if updatedPayload["name"] != "Renamed" || updatedPayload["group"] != "default" || updatedPayload["model_limits"] != "gpt-5.4" || updatedPayload["allow_ips"] != "1.2.3.4" {
		t.Fatalf("updateKey did not preserve existing token settings: %+v", updatedPayload)
	}

	// Delete key calls DELETE /api/token/2 (no trailing slash, avoiding 307 redirect).
	rawDeleted, _ := svc.deleteKey(context.Background(), json.RawMessage(`{"id":2}`))
	if !rawDeleted.(outcome).OK || deletedID != "2" {
		t.Fatalf("deleteKey failed: out=%+v deletedID=%q", rawDeleted, deletedID)
	}
}

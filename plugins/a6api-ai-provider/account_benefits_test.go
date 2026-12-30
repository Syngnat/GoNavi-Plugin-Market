package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAccountBenefitsReturnsSignedOutWithoutRecord(t *testing.T) {
	svc := &accountService{dataDir: t.TempDir(), panel: newPanelClient()}
	raw, err := svc.benefits(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(outcome)
	if !res.OK {
		t.Fatalf("expected ok, got %+v", res)
	}
	data := res.Data.(benefitsResult)
	if data.State != stateSignedOut {
		t.Fatalf("expected signed_out, got %q", data.State)
	}
}

func TestAccountBenefitsLoadsFreeTokenInviteAndCheckin(t *testing.T) {
	captchaRequired := false
	checkedIn := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/status":
			_, _ = w.Write([]byte(`{"success":true,"data":{"quota_per_unit":500000,"affiliate_link_origin":"https://a6api.ai","api_info_enabled":true,"api_info":[{"url":"https://api-a6api.asia"}]}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/free-token/self":
			_, _ = w.Write([]byte(`{"success":true,"data":{"enabled":true,"usage_available":true,"limits":{"daily_request_limit":100,"daily_token_limit":10000000,"daily_attempt_limit":300,"reset_in_seconds":3600},"usage":{"requests":2,"tokens":362,"attempts":2},"token":{"masked_key":"ZTTb****Va1Z","status":1},"models":[{"id":3,"model_name":"gpt-6.2-sol","title":"GPT 6.2 SOL Free","status":"active","has_budget":true,"budget_remaining_percent":88}]}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/free-token/invite":
			_, _ = w.Write([]byte(`{"success":true,"data":{"enabled":true,"invite_open":true,"aff_code":"oGEr","bonus_tokens_per_invite":10000000,"invite_count":5,"held_count":1,"granted_total":50000000,"remaining":50000000}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/free-token/checkin":
			if checkedIn {
				_, _ = w.Write([]byte(`{"success":true,"data":{"enabled":true,"checked_in_today":true,"required_for_free":true,"captcha_required":false,"gifts_enabled":true,"pending_rewards":[{}],"view":{"next_milestone_in":2}}}`))
			} else if captchaRequired {
				_, _ = w.Write([]byte(`{"success":true,"data":{"enabled":true,"checked_in_today":false,"required_for_free":true,"captcha_required":true}}`))
			} else {
				_, _ = w.Write([]byte(`{"success":true,"data":{"enabled":true,"checked_in_today":false,"required_for_free":true,"captcha_required":false}}`))
			}
		case r.Method == http.MethodPost && r.URL.Path == "/api/free-token/self/credential":
			_, _ = w.Write([]byte(`{"success":true,"data":{"key":"ZTTbFULLKEY1234Va1Z"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/free-token/checkin":
			checkedIn = true
			_, _ = w.Write([]byte(`{"success":true,"data":{"checked_in_today":true}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	panel := newPanelClient()
	panel.baseURL = server.URL
	dir := t.TempDir()
	svc := &accountService{dataDir: dir, panel: panel, chrome: newChromeLauncher(dir), now: time.Now}
	if err := svc.saveRecord(accountRecord{SessionCookie: "sess-1", Origin: "https://a6api.cc", UserID: 42}); err != nil {
		t.Fatal(err)
	}

	raw, err := svc.benefits(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	res := raw.(outcome)
	if !res.OK {
		t.Fatalf("expected ok, got %+v", res)
	}
	encoded, _ := json.Marshal(res.Data)
	var data benefitsResult
	if err := json.Unmarshal(encoded, &data); err != nil {
		t.Fatal(err)
	}
	if data.State != stateReady {
		t.Fatalf("unexpected state: %q", data.State)
	}
	if data.FreeKey == nil || data.FreeKey.MaskedKey != "sk-ZTTb****Va1Z" || data.FreeKey.APIBaseURL != "https://api-a6api.asia/v1" || !data.FreeKey.Active {
		t.Fatalf("unexpected freeKey: %+v", data.FreeKey)
	}
	if data.Usage == nil || data.Usage.TodayRequests != 2 || data.Usage.DailyTokenLimit != 10000000 || data.Usage.BonusRemaining != 50000000 {
		t.Fatalf("unexpected usage: %+v", data.Usage)
	}
	if data.Invite == nil || data.Invite.InviteURL != "https://a6api.ai/?auth=register&aff=oGEr" || data.Invite.InviteCount != 5 || data.Invite.GrantedTotal != 50000000 {
		t.Fatalf("unexpected invite: %+v", data.Invite)
	}
	if len(data.Models) != 1 || data.Models[0].ID != "gpt-6.2-sol" || data.Models[0].BudgetRemainingPercent != 88 {
		t.Fatalf("unexpected models: %+v", data.Models)
	}

	// Credential fetch
	credRaw, _ := svc.benefitsCredential(context.Background(), nil)
	credRes := credRaw.(outcome)
	if !credRes.OK || credRes.Data.(benefitCredentialResult).Key != "sk-ZTTbFULLKEY1234Va1Z" {
		t.Fatalf("unexpected credential result: %+v", credRes)
	}

	// Captcha-required check-in refuses cleanly without attempting captcha bypass
	captchaRequired = true
	capRaw, _ := svc.benefitsCheckin(context.Background(), nil)
	capRes := capRaw.(outcome)
	if capRes.OK || capRes.Error == nil || capRes.Error.Code != "captcha_required" {
		t.Fatalf("expected captcha_required, got %+v", capRes)
	}

	// Non-captcha check-in succeeds
	captchaRequired = false
	okRaw, _ := svc.benefitsCheckin(context.Background(), nil)
	okRes := okRaw.(outcome)
	if !okRes.OK || !okRes.Data.(benefitCheckinResult).CheckedIn {
		t.Fatalf("expected checkin success, got %+v", okRes)
	}
}

package main

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
)

const stateDisabled = "disabled"

type benefitFreeKey struct {
	MaskedKey        string `json:"maskedKey"`
	Active           bool   `json:"active"`
	APIBaseURL       string `json:"apiBaseUrl"`
	IneligibleReason string `json:"ineligibleReason,omitempty"`
	EligibleAt       int64  `json:"eligibleAt,omitempty"`
}

type benefitUsage struct {
	Available         bool  `json:"available"`
	TodayRequests     int64 `json:"todayRequests"`
	DailyRequestLimit int64 `json:"dailyRequestLimit"`
	TodayTokens       int64 `json:"todayTokens"`
	DailyTokenLimit   int64 `json:"dailyTokenLimit"`
	TodayAttempts     int64 `json:"todayAttempts"`
	DailyAttemptLimit int64 `json:"dailyAttemptLimit"`
	BonusGranted      int64 `json:"bonusGranted"`
	BonusRemaining    int64 `json:"bonusRemaining"`
	ResetInSeconds    int64 `json:"resetInSeconds"`
}

type benefitCheckin struct {
	Enabled         bool   `json:"enabled"`
	CheckedInToday  bool   `json:"checkedInToday"`
	RequiredForFree bool   `json:"requiredForFree"`
	CaptchaRequired bool   `json:"captchaRequired"`
	NextMilestoneIn int64  `json:"nextMilestoneIn,omitempty"`
	PendingRewards  int    `json:"pendingRewards,omitempty"`
	PortalURL       string `json:"portalUrl,omitempty"`
}

type benefitModel struct {
	ID                     string `json:"id"`
	Title                  string `json:"title,omitempty"`
	Status                 string `json:"status"`
	HasBudget              bool   `json:"hasBudget"`
	BudgetRemainingPercent int    `json:"budgetRemainingPercent"`
	DailyRequestLimit      int64  `json:"dailyRequestLimit,omitempty"`
	UsedRequests           int64  `json:"usedRequests,omitempty"`
	DailyTokenLimit        int64  `json:"dailyTokenLimit,omitempty"`
	UsedTokens             int64  `json:"usedTokens,omitempty"`
}

type benefitInvite struct {
	Enabled              bool   `json:"enabled"`
	AffCode              string `json:"affCode,omitempty"`
	InviteURL            string `json:"inviteUrl,omitempty"`
	BonusTokensPerInvite int64  `json:"bonusTokensPerInvite"`
	InviteCount          int64  `json:"inviteCount"`
	HeldCount            int64  `json:"heldCount,omitempty"`
	GrantedTotal         int64  `json:"grantedTotal"`
	Remaining            int64  `json:"remaining"`
}

type benefitsResult struct {
	State     string          `json:"state"`
	PortalURL string          `json:"portalUrl,omitempty"`
	FreeKey   *benefitFreeKey `json:"freeKey,omitempty"`
	Usage     *benefitUsage   `json:"usage,omitempty"`
	Checkin   *benefitCheckin `json:"checkin,omitempty"`
	Models    []benefitModel  `json:"models,omitempty"`
	Invite    *benefitInvite  `json:"invite,omitempty"`
}

type benefitCredentialResult struct {
	Key string `json:"key"`
}

type benefitCheckinResult struct {
	CheckedIn        bool `json:"checkedIn"`
	AlreadyCheckedIn bool `json:"alreadyCheckedIn,omitempty"`
}

func (s *accountService) benefits(ctx context.Context, _ json.RawMessage) (any, error) {
	record, ok := s.loadRecord()
	if !ok {
		return success(benefitsResult{State: stateSignedOut}), nil
	}
	cred := record.cred()
	self, err := s.panel.freeTokenSelf(ctx, cred)
	if err != nil {
		if codeOf(err) == "panel_unauthorized" {
			s.clearRecordIf(record.SessionCookie)
			return success(benefitsResult{State: stateSignedOut}), nil
		}
		return rejected(err), nil
	}
	portalURL := s.panel.resolveBaseURL(cred) + "/#/free-token"
	if !self.Enabled {
		return success(benefitsResult{State: stateDisabled, PortalURL: portalURL}), nil
	}

	meta := s.panel.publicMeta(ctx, cred)
	inv, invErr := s.panel.freeTokenInvite(ctx, cred)
	chk, chkErr := s.panel.freeTokenCheckinStatus(ctx, cred)

	var bonusGranted, bonusRemaining int64
	var inviteView *benefitInvite
	if invErr == nil && inv.Enabled {
		inviteOpen := inv.InviteOpen == nil || *inv.InviteOpen
		bonusGranted = maxInt64(0, inv.GrantedTotal)
		bonusRemaining = maxInt64(0, inv.Remaining)
		if inviteOpen && strings.TrimSpace(inv.AffCode) != "" {
			code := strings.TrimSpace(inv.AffCode)
			inviteView = &benefitInvite{
				Enabled:              true,
				AffCode:              code,
				InviteURL:            strings.TrimRight(meta.AffiliateLinkOrigin, "/") + "/?auth=register&aff=" + url.QueryEscape(code),
				BonusTokensPerInvite: maxInt64(0, inv.BonusTokensPerInvite),
				InviteCount:          maxInt64(0, inv.InviteCount),
				HeldCount:            maxInt64(0, inv.HeldCount),
				GrantedTotal:         bonusGranted,
				Remaining:            bonusRemaining,
			}
		}
	}

	var freeKey *benefitFreeKey
	if self.Token != nil && strings.TrimSpace(self.Token.MaskedKey) != "" {
		freeKey = &benefitFreeKey{
			MaskedKey:        formatSecretKey(self.Token.MaskedKey),
			Active:           self.Token.Status == 1,
			APIBaseURL:       meta.FreeAPIBaseURL,
			IneligibleReason: strings.TrimSpace(self.IneligibleReason),
			EligibleAt:       self.EligibleAt,
		}
	}

	usageAvailable := self.UsageAvailable == nil || *self.UsageAvailable
	usage := &benefitUsage{
		Available:         usageAvailable,
		TodayRequests:     maxInt64(0, self.Usage.Requests),
		DailyRequestLimit: maxInt64(0, self.Limits.DailyRequestLimit),
		TodayTokens:       maxInt64(0, self.Usage.Tokens),
		DailyTokenLimit:   maxInt64(0, self.Limits.DailyTokenLimit),
		TodayAttempts:     maxInt64(0, self.Usage.Attempts),
		DailyAttemptLimit: maxInt64(0, self.Limits.DailyAttemptLimit),
		BonusGranted:      bonusGranted,
		BonusRemaining:    bonusRemaining,
		ResetInSeconds:    maxInt64(0, self.Limits.ResetInSeconds),
	}

	var checkinView *benefitCheckin
	if chkErr == nil && chk.Enabled {
		nextMilestone := int64(0)
		if chk.View != nil && chk.View.NextMilestoneIn > 0 {
			nextMilestone = chk.View.NextMilestoneIn
		}
		pendingRewards := 0
		if chk.GiftsEnabled {
			pendingRewards = len(chk.PendingRewards)
		}
		checkinView = &benefitCheckin{
			Enabled:         true,
			CheckedInToday:  chk.CheckedInToday,
			RequiredForFree: chk.RequiredForFree,
			CaptchaRequired: chk.CaptchaRequired,
			NextMilestoneIn: nextMilestone,
			PendingRewards:  pendingRewards,
			PortalURL:       portalURL,
		}
	}

	models := make([]benefitModel, 0, len(self.Models))
	for _, item := range self.Models {
		id := strings.TrimSpace(item.ModelName)
		if id == "" || len(id) > maxModelIDBytes {
			continue
		}
		status := strings.TrimSpace(item.Status)
		if status != "active" && status != "upcoming" && status != "exhausted" {
			continue
		}
		pct := item.BudgetRemainingPercent
		if pct < 0 {
			pct = 0
		} else if pct > 100 {
			pct = 100
		}
		models = append(models, benefitModel{
			ID:                     id,
			Title:                  strings.TrimSpace(item.Title),
			Status:                 status,
			HasBudget:              item.HasBudget,
			BudgetRemainingPercent: pct,
			DailyRequestLimit:      maxInt64(0, item.DailyRequestLimit),
			UsedRequests:           maxInt64(0, item.UsedRequests),
			DailyTokenLimit:        maxInt64(0, item.DailyTokenLimit),
			UsedTokens:             maxInt64(0, item.UsedTokens),
		})
		if len(models) >= maxBenefitModels {
			break
		}
	}

	return success(benefitsResult{
		State:     stateReady,
		PortalURL: portalURL,
		FreeKey:   freeKey,
		Usage:     usage,
		Checkin:   checkinView,
		Models:    models,
		Invite:    inviteView,
	}), nil
}

func (s *accountService) benefitsCredential(ctx context.Context, _ json.RawMessage) (any, error) {
	record, err := s.session()
	if err != nil {
		return rejected(err), nil
	}
	key, err := s.panel.freeTokenCredential(ctx, record.cred())
	if err != nil {
		if codeOf(err) == "panel_unauthorized" {
			s.clearRecordIf(record.SessionCookie)
		}
		return rejected(err), nil
	}
	return success(benefitCredentialResult{Key: key}), nil
}

func (s *accountService) benefitsCheckin(ctx context.Context, _ json.RawMessage) (any, error) {
	record, err := s.session()
	if err != nil {
		return rejected(err), nil
	}
	cred := record.cred()
	status, err := s.panel.freeTokenCheckinStatus(ctx, cred)
	if err != nil {
		if codeOf(err) == "panel_unauthorized" {
			s.clearRecordIf(record.SessionCookie)
		}
		return rejected(err), nil
	}
	if status.CheckedInToday {
		return success(benefitCheckinResult{CheckedIn: true, AlreadyCheckedIn: true}), nil
	}
	if status.CaptchaRequired {
		return rejected(coded("captcha_required", messageCaptchaRequired)), nil
	}
	if err := s.panel.freeTokenCheckin(ctx, cred); err != nil {
		if codeOf(err) == "panel_unauthorized" {
			s.clearRecordIf(record.SessionCookie)
		}
		return rejected(err), nil
	}
	return success(benefitCheckinResult{CheckedIn: true}), nil
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

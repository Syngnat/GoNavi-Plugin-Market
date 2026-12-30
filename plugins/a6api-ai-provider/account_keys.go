package main

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

const maxKeyNameRunes = 64

type groupItem struct {
	ID             int64   `json:"id"`
	Name           string  `json:"name"`
	RateMultiplier float64 `json:"rateMultiplier"`
	Platform       string  `json:"platform,omitempty"`
}

type groupListResult struct {
	State string      `json:"state"`
	Items []groupItem `json:"items"`
}

type createKeyInput struct {
	Name    string `json:"name"`
	GroupID int64  `json:"groupId"`
}

func mapToken(token panelToken, groups []panelGroup, quotaUnit float64) keyItem {
	if quotaUnit <= 0 {
		quotaUnit = defaultQuotaPerUnit
	}
	used := roundCurrency(token.UsedQuota / quotaUnit)
	quota := 0.0
	if !token.UnlimitedQuota {
		quota = roundCurrency((token.RemainQuota + token.UsedQuota) / quotaUnit)
	}
	item := keyItem{
		ID:        token.ID,
		Name:      token.Name,
		Key:       token.Key,
		Status:    token.statusName(),
		GroupName: strings.TrimSpace(token.Group),
		Quota:     quota,
		QuotaUsed: used,
	}
	if token.AccessedTime > 0 {
		item.LastUsedAt = time.Unix(token.AccessedTime, 0).UTC().Format(time.RFC3339)
	}
	if item.GroupName != "" {
		for _, group := range groups {
			if group.Name == item.GroupName {
				item.GroupID = group.ID
				item.RateMultiplier = group.RateMultiplier
				break
			}
		}
	}
	return item
}

func resolveGroupName(groups []panelGroup, groupID int64) string {
	if groupID <= 0 {
		return ""
	}
	for _, group := range groups {
		if group.ID == groupID {
			return group.Name
		}
	}
	return ""
}

func (s *accountService) groups(ctx context.Context, _ json.RawMessage) (any, error) {
	record, err := s.session()
	if err != nil {
		return rejected(err), nil
	}
	groups, err := s.panel.groups(ctx, record.cred())
	if err != nil {
		if codeOf(err) == "panel_unauthorized" {
			s.clearRecordIf(record.SessionCookie)
		}
		return rejected(err), nil
	}
	items := make([]groupItem, 0, len(groups))
	for _, group := range groups {
		items = append(items, groupItem{
			ID:             group.ID,
			Name:           group.Name,
			RateMultiplier: group.RateMultiplier,
		})
	}
	return success(groupListResult{State: stateReady, Items: items}), nil
}

func (s *accountService) createKey(ctx context.Context, raw json.RawMessage) (any, error) {
	name, groupID, err := parseCreateKeyInput(raw)
	if err != nil {
		return rejected(err), nil
	}
	record, err := s.session()
	if err != nil {
		return rejected(err), nil
	}
	cred := record.cred()
	groups, _ := s.panel.groups(ctx, cred)
	groupName := resolveGroupName(groups, groupID)
	token, err := s.panel.createKey(ctx, cred, name, groupName)
	if err != nil {
		if codeOf(err) == "panel_unauthorized" {
			s.clearRecordIf(record.SessionCookie)
		}
		return rejected(err), nil
	}
	unit := s.panel.quotaUnit(ctx, cred)
	return success(mapToken(token, groups, unit)), nil
}

func parseCreateKeyInput(raw json.RawMessage) (string, int64, error) {
	var input createKeyInput
	if len(strings.TrimSpace(string(raw))) > 0 && json.Unmarshal(raw, &input) != nil {
		return "", 0, coded("invalid_name", messageInvalidName)
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || utf8.RuneCountInString(name) > maxKeyNameRunes {
		return "", 0, coded("invalid_name", messageInvalidName)
	}
	if input.GroupID < 0 {
		return "", 0, coded("invalid_name", messageInvalidName)
	}
	return name, input.GroupID, nil
}

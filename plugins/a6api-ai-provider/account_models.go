package main

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
)

const modelScanConcurrency = 4

type modelItem struct {
	ID            string  `json:"id"`
	Name          string  `json:"name,omitempty"`
	ContextWindow int     `json:"contextWindow,omitempty"`
	KeyIDs        []int64 `json:"keyIds,omitempty"`
}

type modelListResult struct {
	State      string      `json:"state"`
	Items      []modelItem `json:"items"`
	FailedKeys int         `json:"failedKeys,omitempty"`
}

type keyModelScan struct {
	keyID  int64
	models []panelModel
	fail   bool
}

func (s *accountService) listModels(ctx context.Context, _ json.RawMessage) (any, error) {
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
	if len(tokens) == 0 {
		return success(modelListResult{State: stateReady, Items: []modelItem{}}), nil
	}
	scans := s.scanKeyModels(ctx, cred, tokens)
	merged := make(map[string]*modelItem, len(tokens)*4)
	order := make([]string, 0, len(tokens)*4)
	failed := 0
	for _, scan := range scans {
		if scan.fail {
			failed++
			continue
		}
		for _, model := range scan.models {
			item, ok := merged[model.ID]
			if !ok {
				item = &modelItem{ID: model.ID}
				merged[model.ID] = item
				order = append(order, model.ID)
			}
			if item.Name == "" {
				item.Name = model.Name
			}
			if model.ContextWindow > item.ContextWindow {
				item.ContextWindow = model.ContextWindow
			}
			item.KeyIDs = append(item.KeyIDs, scan.keyID)
		}
	}
	if failed == len(scans) {
		return rejected(coded("panel_unavailable", messagePanelUnavailable)), nil
	}
	sort.Strings(order)
	items := make([]modelItem, 0, len(order))
	for _, id := range order {
		items = append(items, *merged[id])
	}
	return success(modelListResult{State: stateReady, Items: items, FailedKeys: failed}), nil
}

func (s *accountService) scanKeyModels(ctx context.Context, cred sessionCred, tokens []panelToken) []keyModelScan {
	scans := make([]keyModelScan, len(tokens))
	slots := make(chan struct{}, modelScanConcurrency)
	var wg sync.WaitGroup
	for index, token := range tokens {
		scans[index].keyID = token.ID
		if token.ID <= 0 || token.Key == "" {
			scans[index].fail = true
			continue
		}
		wg.Add(1)
		go func(slot int, keyID int64, keyValue string) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			models, err := s.panel.models(ctx, cred, keyValue)
			if err != nil {
				scans[slot].fail = true
				return
			}
			scans[slot].models = models
		}(index, token.ID, token.Key)
	}
	wg.Wait()
	return scans
}

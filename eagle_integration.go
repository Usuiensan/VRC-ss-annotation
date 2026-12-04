package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

func normalizeEagleUserName(value string) string {
	value = strings.TrimSpace(value)
	lower := strings.ToLower(value)
	if idx := strings.LastIndex(lower, "player="); idx >= 0 {
		value = value[idx+len("player="):]
	}
	value = strings.TrimSpace(value)
	value = strings.Trim(value, `"'`)
	if idx := strings.Index(value, " ("); idx >= 0 {
		value = value[:idx]
	}
	value = strings.Trim(value, `"'`)
	return strings.TrimSpace(strings.Trim(value, "/"))
}

type eagleAddRequest struct {
	Path       string   `json:"path"`
	Name       string   `json:"name"`
	Website    string   `json:"website,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Folders    []string `json:"folders,omitempty"`
	Annotation string   `json:"annotation,omitempty"`
}

func exportToEagle(record PhotoRecord) (string, error) {
	body, err := json.Marshal(buildEagleRequest(record))
	if err != nil {
		return "", err
	}
	url := strings.TrimRight(appConfig.Eagle.BaseURL, "/") + "/api/v2/item/add"
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("HTTPステータス %s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	var result struct {
		Status  string `json:"status"`
		Message string `json:"message"`
		Data    struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("Eagle API応答の解析に失敗しました: %v", err)
	}
	if !strings.EqualFold(result.Status, "success") {
		if result.Message == "" {
			result.Message = "詳細なし"
		}
		return "", fmt.Errorf("Eagle APIエラー: %s", result.Message)
	}
	return result.Data.ID, nil
}

func buildEagleRequest(record PhotoRecord) eagleAddRequest {
	tags := []string{"VRChat", "type:" + string(record.SourceType)}
	if record.WorldName != "" && (record.SourceType == SourceTypePhoto || record.SourceType == SourceTypePrint) {
		tags = append(tags, "wrld:"+record.WorldName)
	}
	if ym := shootMonth(record.ShootDate); ym != "" && (record.SourceType == SourceTypePhoto || record.SourceType == SourceTypePrint) {
		tags = append(tags, ym)
	}
	if record.SourceType == SourceTypePhoto {
		seenUsers := make(map[string]struct{})
		for _, user := range record.PresentUsers {
			name := normalizeEagleUserName(user)
			if name != "" {
				if _, seen := seenUsers[name]; seen {
					continue
				}
				seenUsers[name] = struct{}{}
				tags = append(tags, "user:"+name)
			}
		}
	}
	folders := append([]string{}, appConfig.Eagle.Folders...)
	if appConfig.Eagle.FolderID != "" {
		folders = append(folders, appConfig.Eagle.FolderID)
	}
	req := eagleAddRequest{Path: record.SourcePath, Name: strings.TrimSuffix(filepath.Base(record.SourcePath), filepath.Ext(record.SourcePath)), Tags: tags, Folders: folders}
	if (record.SourceType == SourceTypePhoto || record.SourceType == SourceTypePrint) && record.WorldID != "" {
		req.Website = worldURLForID(record.WorldID)
		var lines []string
		if record.WorldName != "" {
			lines = append(lines, "World: "+record.WorldName)
		}
		if record.InstanceID != "" {
			lines = append(lines, "Instance: "+formatEagleInstanceLabel(record.InstanceID, record.InstanceType))
		}
		req.Annotation = strings.Join(lines, "\n")
	}
	barcodeCfg := defaultBarcodeScanConfig()
	if appConfig != nil {
		barcodeCfg = appConfig.BarcodeScan
	}
	applyBarcodesToEagleRequest(&req, record.Barcodes, barcodeCfg)
	return req
}

func formatEagleInstanceLabel(instanceID, instanceType string) string {
	label := instanceID
	if idx := strings.Index(instanceID, "~"); idx > 0 {
		label = instanceID[:idx]
	}
	typeLabel := strings.TrimSpace(instanceType)
	if typeLabel != "" {
		typeLabel = strings.ToUpper(typeLabel[:1]) + typeLabel[1:]
		if label != "" {
			return label + " (" + typeLabel + ")"
		}
		return typeLabel
	}
	return label
}

func testEagleConnection() error {
	url := strings.TrimRight(appConfig.Eagle.BaseURL, "/") + "/api/v2/app/info"
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTPステータス %s", resp.Status)
	}
	fmt.Printf("Eagle API 接続成功: %s\n", resp.Status)
	return nil
}

type eagleItemInfo struct {
	ID         string `json:"id"`
	Annotation string `json:"annotation"`
	URL        string `json:"url"`
	Website    string `json:"website"`
}

func (info eagleItemInfo) existingURL() string {
	if s := strings.TrimSpace(info.URL); s != "" {
		return s
	}
	return strings.TrimSpace(info.Website)
}

type eagleUpdateRequest struct {
	ID         string  `json:"id"`
	Annotation *string `json:"annotation,omitempty"`
	URL        *string `json:"url,omitempty"`
}

func fetchEagleItemInfo(itemID string) (eagleItemInfo, error) {
	base := strings.TrimRight(appConfig.Eagle.BaseURL, "/")
	endpoint := base + "/api/item/info?id=" + url.QueryEscape(itemID)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(endpoint)
	if err != nil {
		return eagleItemInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return eagleItemInfo{}, fmt.Errorf("Eagleアイテム情報取得エラー (%s): %s", resp.Status, strings.TrimSpace(string(data)))
	}
	var result struct {
		Status  string        `json:"status"`
		Message string        `json:"message"`
		Data    eagleItemInfo `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return eagleItemInfo{}, fmt.Errorf("Eagleアイテム情報応答の解析失敗: %w", err)
	}
	if !strings.EqualFold(result.Status, "success") {
		msg := result.Message
		if msg == "" {
			msg = "詳細なし"
		}
		return eagleItemInfo{}, fmt.Errorf("Eagleアイテム情報取得APIエラー: %s", msg)
	}
	return result.Data, nil
}

func updateEagleItemMetadata(req eagleUpdateRequest) error {
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	base := strings.TrimRight(appConfig.Eagle.BaseURL, "/")
	client := &http.Client{Timeout: 10 * time.Second}

	endpoints := []string{
		base + "/api/item/update",
		base + "/api/v2/item/update",
	}
	var lastErr error
	for idx, endpoint := range endpoints {
		resp, err := client.Post(endpoint, "application/json", bytes.NewReader(body))
		if err != nil {
			lastErr = err
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound && idx < len(endpoints)-1 {
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("Eagleアイテム更新エラー (%s): %s", resp.Status, strings.TrimSpace(string(data)))
		}
		var result struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(data, &result); err == nil && result.Status != "" && !strings.EqualFold(result.Status, "success") {
			msg := result.Message
			if msg == "" {
				msg = "詳細なし"
			}
			return fmt.Errorf("Eagleアイテム更新APIエラー: %s", msg)
		}
		return nil
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("Eagleアイテム更新エンドポイントに接続できませんでした")
}

// appendBarcodesToExistingEagleItem fetches an existing Eagle item's metadata and appends
// barcode results to its annotation (and sets url only if empty) without overwriting
// existing comments or duplicating lines already present.
func appendBarcodesToExistingEagleItem(itemID string, detections []BarcodeDetection, cfg BarcodeScanConfig) (bool, error) {
	if strings.TrimSpace(itemID) == "" || len(detections) == 0 {
		return false, nil
	}
	info, err := fetchEagleItemInfo(itemID)
	if err != nil {
		return false, err
	}
	existingURL := info.existingURL()
	newAnnotation, newURL, changed := computeEagleBarcodeUpdate(info.Annotation, existingURL, detections, cfg)
	if !changed {
		return false, nil
	}
	req := eagleUpdateRequest{ID: itemID}
	if newAnnotation != info.Annotation {
		req.Annotation = &newAnnotation
	}
	if existingURL == "" && newURL != "" {
		req.URL = &newURL
	}
	if req.Annotation == nil && req.URL == nil {
		return false, nil
	}
	if err := updateEagleItemMetadata(req); err != nil {
		return false, err
	}
	return true, nil
}

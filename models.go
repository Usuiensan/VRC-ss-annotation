package main

import (
	"encoding/json"
	"fmt"
	"image"
	"strings"
)

type Config struct {
	PlaceholderAuthorName string             `json:"placeholderAuthorName"`
	OutputDir             string             `json:"outputDir"`
	DateFormat            string             `json:"dateFormat"`
	Fonts                 FontConfig         `json:"fonts"`
	IconPath              string             `json:"iconPath"`
	Layout                LayoutConfig       `json:"layout"`
	Colors                ColorConfig        `json:"colors"`
	Image                 ImageConfig        `json:"image"`
	Watcher               WatcherConfig      `json:"watcher"`
	Eagle                 EagleConfig        `json:"eagle"`
	State                 StateConfig        `json:"state"`
	Notifications         NotificationConfig `json:"notifications"`
	BarcodeScan           BarcodeScanConfig  `json:"barcode_scan"`
}

type FontConfig struct {
	MonoFont      string   `json:"monoFont"`
	MainFont      string   `json:"mainFont"`
	FallbackFonts []string `json:"fallbackFonts"`
}

type LayoutConfig struct {
	MarginTop    int     `json:"marginTop"`
	MarginLeft   int     `json:"marginLeft"`
	MarginRight  int     `json:"marginRight"`
	IconSize     int     `json:"iconSize"`
	IconSpacing  int     `json:"iconSpacing"`
	GapSize      int     `json:"gapSize"`
	MainFontSize float64 `json:"mainFontSize"`
}

type ColorConfig struct {
	TextColorLight       string `json:"textColorLight"`
	TextColorDark        string `json:"textColorDark"`
	BackgroundColorLight string `json:"backgroundColorLight"`
	BackgroundColorDark  string `json:"backgroundColorDark"`
}

type ImageConfig struct {
	DarkThreshold            float64  `json:"darkThreshold"`
	QRScaleFactor            int      `json:"qrScaleFactor"`
	QRRightPadding           int      `json:"qrRightPadding"`
	WebPCompressionQuality   int      `json:"webpCompressionQuality"`
	WebPLossless             bool     `json:"webpLossless"`
	OutputFormat             string   `json:"outputFormat"`
	SupportedInputExtensions []string `json:"supportedInputExtensions"`
}

type WatcherConfig struct {
	VRChatPhotoRoot            string `json:"vrchatPhotoRoot"`
	AmazonPhotosOutputDir      string `json:"amazonPhotosOutputDir"`
	VRChatLogDir               string `json:"vrchatLogDir"`
	VisitLogDir                string `json:"visitLogDir"`
	FileStabilityWaitSeconds   int    `json:"fileStabilityWaitSeconds"`
	StableCheckIntervalSeconds int    `json:"stableCheckIntervalSeconds"`
	StableCheckCount           int    `json:"stableCheckCount"`
	ScanIntervalSeconds        int    `json:"scanIntervalSeconds"`
	LogPollIntervalSeconds     int    `json:"logPollIntervalSeconds"`
}

type EagleConfig struct {
	Enabled       *bool    `json:"enabled,omitempty"`
	BaseURL       string   `json:"baseUrl"`
	FolderID      string   `json:"folderId"`
	Folders       []string `json:"folders"`
	HashIndexPath string   `json:"hashIndexPath,omitempty"`
}

type StateConfig struct {
	Path string `json:"path"`
}

type NotificationConfig struct {
	ToastEnabled *bool `json:"toastEnabled,omitempty"`
}

// BarcodeFormatsConfig accepts either a preset string (e.g. "all", "2d_only", "qr_rmqr_only")
// or an explicit array of format names (e.g. ["QR Code", "rMQR", "EAN-13"]) in JSON.
type BarcodeFormatsConfig struct {
	Preset string
	List   []string
}

func (f BarcodeFormatsConfig) IsSet() bool {
	return strings.TrimSpace(f.Preset) != "" || len(f.List) > 0
}

func (f *BarcodeFormatsConfig) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = BarcodeFormatsConfig{}
		return nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*f = BarcodeFormatsConfig{Preset: strings.TrimSpace(s)}
		return nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var list []string
		if err := json.Unmarshal(data, &list); err != nil {
			return err
		}
		cleaned := make([]string, 0, len(list))
		for _, item := range list {
			if s := strings.TrimSpace(item); s != "" {
				cleaned = append(cleaned, s)
			}
		}
		*f = BarcodeFormatsConfig{List: cleaned}
		return nil
	}
	return fmt.Errorf("barcode_scan.formats must be a string or string array")
}

func (f BarcodeFormatsConfig) MarshalJSON() ([]byte, error) {
	if len(f.List) > 0 {
		return json.Marshal(f.List)
	}
	if strings.TrimSpace(f.Preset) != "" {
		return json.Marshal(f.Preset)
	}
	return json.Marshal("all")
}

type BarcodeScanConfig struct {
	Enabled                    *bool                `json:"enabled,omitempty"`
	Formats                    BarcodeFormatsConfig `json:"formats,omitempty"`
	OpenURLInBrowser           *bool                `json:"open_url_in_browser,omitempty"`
	OpenURLInBatch             *bool                `json:"open_url_in_batch,omitempty"`
	MaxURLsPerImage            *int                 `json:"max_urls_per_image,omitempty"`
	AppendNonURLToEagleComment *bool                `json:"append_non_url_to_eagle_comment,omitempty"`
	RecordURLInEagle           *bool                `json:"record_url_in_eagle,omitempty"`
	TryRotate                  *bool                `json:"try_rotate,omitempty"`
	TryInvert                  *bool                `json:"try_invert,omitempty"`
	TryHarder                  *bool                `json:"try_harder,omitempty"`
	TryDownscale               *bool                `json:"try_downscale,omitempty"`
	DownscaleThreshold         *int                 `json:"downscale_threshold,omitempty"`
	DownscaleFactor            *int                 `json:"downscale_factor,omitempty"`
	MinLineCount               *int                 `json:"min_line_count,omitempty"`
	MaxSymbols                 *int                 `json:"max_symbols,omitempty"`
}

type BarcodeDetection struct {
	Format string `json:"format"`
	Text   string `json:"text"`
	IsURL  bool   `json:"is_url,omitempty"`
}

type PhotoRecord struct {
	SourcePath         string             `json:"source_path"`
	SourceType         SourceType         `json:"source_type"`
	WorldID            string             `json:"world_id,omitempty"`
	WorldName          string             `json:"world_name,omitempty"`
	InstanceID         string             `json:"instance_id,omitempty"`
	InstanceType       string             `json:"instance_type,omitempty"`
	ShootDate          string             `json:"shoot_date,omitempty"`
	AuthorName         string             `json:"author_name,omitempty"`
	PresentUsers       []string           `json:"present_users,omitempty"`
	OutputPath         string             `json:"output_path,omitempty"`
	WorldFilledFromLog bool               `json:"world_filled_from_log,omitempty"`
	Barcodes           []BarcodeDetection `json:"barcodes,omitempty"`

	// Shared in-memory image data to avoid decoding the same image multiple times
	// across barcode scanning and annotation rendering.
	decodedImage  image.Image
	decodedFormat string
	rawImageBytes []byte
}

type ProcessStateEntry struct {
	Timestamp          string             `json:"timestamp"`
	SourcePath         string             `json:"source_path"`
	SourceType         SourceType         `json:"source_type"`
	OutputPath         string             `json:"output_path,omitempty"`
	EagleStatus        string             `json:"eagle_status"`
	EagleItemID        string             `json:"eagle_item_id,omitempty"`
	ContentSHA256      string             `json:"content_sha256,omitempty"`
	AmazonStatus       string             `json:"amazon_status"`
	WorldID            string             `json:"world_id,omitempty"`
	WorldName          string             `json:"world_name,omitempty"`
	InstanceID         string             `json:"instance_id,omitempty"`
	InstanceType       string             `json:"instance_type,omitempty"`
	PresentUsers       []string           `json:"present_users,omitempty"`
	WorldFilledFromLog bool               `json:"world_filled_from_log,omitempty"`
	Barcodes           []BarcodeDetection `json:"barcodes,omitempty"`
	Error              string             `json:"error,omitempty"`
	Size               int64              `json:"size"`
	ModTimeUnix        int64              `json:"mod_time_unix"`
}

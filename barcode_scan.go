package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"vrc-exif-tool/internal/zxingwasm"
)

var barcodeScanTimeout = 30 * time.Second

var (
	barcodeScanSemOnce sync.Once
	barcodeScanSem     chan struct{}
)

func defaultBarcodeScanConcurrency() int {
	n := runtime.NumCPU() / 2
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
}

func getBarcodeScanSem() chan struct{} {
	barcodeScanSemOnce.Do(func() {
		barcodeScanSem = make(chan struct{}, defaultBarcodeScanConcurrency())
	})
	return barcodeScanSem
}

// BarcodeScanner decodes barcodes from an already-decoded image.
type BarcodeScanner interface {
	Scan(ctx context.Context, img image.Image, cfg BarcodeScanConfig) ([]BarcodeDetection, error)
}

// URLOpener opens a validated HTTP/HTTPS URL in a browser.
// Abstracted as an interface so unit tests can mock browser launches.
type URLOpener interface {
	OpenURL(rawURL string) error
}

type systemURLOpener struct{}

func (systemURLOpener) OpenURL(rawURL string) error {
	return openURLInSystemBrowser(rawURL)
}

type zxingWASMScanner struct {
	reader *zxingwasm.Reader
}

func newDefaultBarcodeScanner() BarcodeScanner {
	return &zxingWASMScanner{reader: zxingwasm.NewReader()}
}

func (s *zxingWASMScanner) Scan(ctx context.Context, img image.Image, cfg BarcodeScanConfig) ([]BarcodeDetection, error) {
	if img == nil {
		return nil, nil
	}
	formatsStr, err := resolveBarcodeScanFormats(cfg.Formats)
	if err != nil {
		return nil, err
	}
	opts := zxingwasm.DecodeOptions{
		Formats:            formatsStr,
		TryHarder:          cfg.ShouldTryHarder(),
		TryRotate:          cfg.ShouldTryRotate(),
		TryInvert:          cfg.ShouldTryInvert(),
		TryDownscale:       cfg.ShouldTryDownscale(),
		DownscaleThreshold: cfg.GetDownscaleThreshold(),
		DownscaleFactor:    cfg.GetDownscaleFactor(),
		MinLineCount:       cfg.GetMinLineCount(),
		MaxSymbols:         cfg.GetMaxSymbols(),
	}
	rawResults, err := s.reader.DecodeImage(ctx, img, opts)
	if err != nil {
		return nil, err
	}
	detections := make([]BarcodeDetection, 0, len(rawResults))
	for _, r := range rawResults {
		detections = append(detections, BarcodeDetection{
			Format: normalizeBarcodeFormat(r.Format),
			Text:   r.Text,
		})
	}
	return deduplicateBarcodeDetections(detections), nil
}

var (
	barcodeDepsMu          sync.RWMutex
	defaultScannerInstance BarcodeScanner = newDefaultBarcodeScanner()
	defaultOpenerInstance  URLOpener      = systemURLOpener{}
)

func getBarcodeScanner() BarcodeScanner {
	barcodeDepsMu.RLock()
	defer barcodeDepsMu.RUnlock()
	return defaultScannerInstance
}

func getURLOpener() URLOpener {
	barcodeDepsMu.RLock()
	defer barcodeDepsMu.RUnlock()
	return defaultOpenerInstance
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func boolOrDefault(p *bool, def bool) bool {
	if p == nil {
		return def
	}
	return *p
}

func intOrDefault(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func defaultBarcodeScanConfig() BarcodeScanConfig {
	return BarcodeScanConfig{
		Enabled:                    boolPtr(true),
		Formats:                    BarcodeFormatsConfig{Preset: "all"},
		OpenURLInBrowser:           boolPtr(true),
		OpenURLInBatch:             boolPtr(false),
		MaxURLsPerImage:            intPtr(3),
		AppendNonURLToEagleComment: boolPtr(true),
		RecordURLInEagle:           boolPtr(true),
		TryRotate:                  boolPtr(true),
		TryInvert:                  boolPtr(true),
		TryHarder:                  boolPtr(true),
		TryDownscale:               boolPtr(true),
		DownscaleThreshold:         intPtr(500),
		DownscaleFactor:            intPtr(3),
		MinLineCount:               intPtr(3),
		MaxSymbols:                 intPtr(16),
	}
}

func mergeBarcodeScanConfig(def, override BarcodeScanConfig) BarcodeScanConfig {
	if override.Enabled != nil {
		def.Enabled = override.Enabled
	}
	if override.Formats.IsSet() {
		def.Formats = override.Formats
	}
	if override.OpenURLInBrowser != nil {
		def.OpenURLInBrowser = override.OpenURLInBrowser
	}
	if override.OpenURLInBatch != nil {
		def.OpenURLInBatch = override.OpenURLInBatch
	}
	if override.MaxURLsPerImage != nil {
		def.MaxURLsPerImage = override.MaxURLsPerImage
	}
	if override.AppendNonURLToEagleComment != nil {
		def.AppendNonURLToEagleComment = override.AppendNonURLToEagleComment
	}
	if override.RecordURLInEagle != nil {
		def.RecordURLInEagle = override.RecordURLInEagle
	}
	if override.TryRotate != nil {
		def.TryRotate = override.TryRotate
	}
	if override.TryInvert != nil {
		def.TryInvert = override.TryInvert
	}
	if override.TryHarder != nil {
		def.TryHarder = override.TryHarder
	}
	if override.TryDownscale != nil {
		def.TryDownscale = override.TryDownscale
	}
	if override.DownscaleThreshold != nil {
		def.DownscaleThreshold = override.DownscaleThreshold
	}
	if override.DownscaleFactor != nil {
		def.DownscaleFactor = override.DownscaleFactor
	}
	if override.MinLineCount != nil {
		def.MinLineCount = override.MinLineCount
	}
	if override.MaxSymbols != nil {
		def.MaxSymbols = override.MaxSymbols
	}
	return def
}

func (c BarcodeScanConfig) IsEnabled() bool {
	return boolOrDefault(c.Enabled, true)
}

func (c BarcodeScanConfig) ShouldOpenURLInBrowser() bool {
	return boolOrDefault(c.OpenURLInBrowser, true)
}

func (c BarcodeScanConfig) ShouldOpenURLInBatch() bool {
	return boolOrDefault(c.OpenURLInBatch, false)
}

func (c BarcodeScanConfig) MaxURLs() int {
	v := intOrDefault(c.MaxURLsPerImage, 3)
	if v < 0 {
		return 0
	}
	return v
}

func (c BarcodeScanConfig) ShouldAppendNonURLToEagleComment() bool {
	return boolOrDefault(c.AppendNonURLToEagleComment, true)
}

func (c BarcodeScanConfig) ShouldRecordURLInEagle() bool {
	return boolOrDefault(c.RecordURLInEagle, true)
}

func (c BarcodeScanConfig) ShouldTryRotate() bool {
	return boolOrDefault(c.TryRotate, true)
}

func (c BarcodeScanConfig) ShouldTryInvert() bool {
	return boolOrDefault(c.TryInvert, true)
}

func (c BarcodeScanConfig) ShouldTryHarder() bool {
	return boolOrDefault(c.TryHarder, true)
}

func (c BarcodeScanConfig) ShouldTryDownscale() bool {
	return boolOrDefault(c.TryDownscale, true)
}

func (c BarcodeScanConfig) GetDownscaleThreshold() int {
	v := intOrDefault(c.DownscaleThreshold, 500)
	if v < 0 {
		return 0
	}
	return v
}

func (c BarcodeScanConfig) GetDownscaleFactor() int {
	v := intOrDefault(c.DownscaleFactor, 3)
	if v < 0 {
		return 0
	}
	return v
}

func (c BarcodeScanConfig) GetMinLineCount() int {
	v := intOrDefault(c.MinLineCount, 3)
	if v < 1 {
		return 1
	}
	return v
}

func (c BarcodeScanConfig) GetMaxSymbols() int {
	v := intOrDefault(c.MaxSymbols, 16)
	if v < 0 {
		return 0
	}
	return v
}

func normalizeFormatLookupKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case ' ', '-', '_', '/':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// resolveBarcodeScanFormats translates a user-facing preset or list of format names
// into a zxing-cpp BarcodeFormatsFromString expression.
func resolveBarcodeScanFormats(cfg BarcodeFormatsConfig) (string, error) {
	if len(cfg.List) > 0 {
		var mapped []string
		for _, item := range cfg.List {
			tok, err := mapSingleFormatToken(item)
			if err != nil {
				return "", err
			}
			if tok == "" {
				// "all" overrides narrowing
				return "", nil
			}
			mapped = append(mapped, tok)
		}
		return strings.Join(mapped, ","), nil
	}

	preset := normalizeFormatLookupKey(cfg.Preset)
	switch preset {
	case "", "all", "any", "allreadable":
		return "", nil
	case "2donly", "2d", "matrix", "matrixcodes", "allmatrix":
		return "AllMatrix", nil
	case "qrrmqronly", "qrrmqr":
		return "QRCodeModel1,QRCodeModel2,RMQRCode", nil
	case "qronly", "qr":
		return "QRCodeModel1,QRCodeModel2", nil
	case "rmqronly", "rmqr":
		return "RMQRCode", nil
	case "1donly", "1d", "linear", "linearcodes", "alllinear":
		return "AllLinear", nil
	default:
		// Also accept a comma-separated string of format names.
		if strings.ContainsAny(cfg.Preset, ",|") {
			parts := strings.FieldsFunc(cfg.Preset, func(r rune) bool {
				return r == ',' || r == '|'
			})
			var mapped []string
			for _, part := range parts {
				if strings.TrimSpace(part) == "" {
					continue
				}
				tok, err := mapSingleFormatToken(part)
				if err != nil {
					return "", err
				}
				if tok == "" {
					return "", nil
				}
				mapped = append(mapped, tok)
			}
			return strings.Join(mapped, ","), nil
		}
		return mapSingleFormatToken(cfg.Preset)
	}
}

func mapSingleFormatToken(raw string) (string, error) {
	key := normalizeFormatLookupKey(raw)
	switch key {
	case "", "all", "any", "allreadable":
		return "", nil
	case "2donly", "2d", "matrix", "allmatrix":
		return "AllMatrix", nil
	case "1donly", "1d", "linear", "alllinear":
		return "AllLinear", nil
	case "qrrmqronly", "qrrmqr":
		return "QRCodeModel1,QRCodeModel2,RMQRCode", nil
	case "qr", "qrcode":
		return "QRCodeModel1,QRCodeModel2", nil
	case "qrcodemodel1":
		return "QRCodeModel1", nil
	case "qrcodemodel2":
		return "QRCodeModel2", nil
	case "rmqr", "rmqrcode":
		return "RMQRCode", nil
	case "microqr", "microqrcode":
		return "MicroQRCode", nil
	case "datamatrix":
		return "DataMatrix", nil
	case "aztec", "azteccode":
		return "Aztec", nil
	case "pdf417":
		return "PDF417", nil
	case "micropdf417":
		return "MicroPDF417", nil
	case "maxicode":
		return "MaxiCode", nil
	case "ean13", "jan13":
		return "EAN13", nil
	case "ean8", "jan8":
		return "EAN8", nil
	case "jan":
		return "EAN13,EAN8", nil
	case "eanupc":
		return "EANUPC", nil
	case "upca":
		return "UPCA", nil
	case "upce":
		return "UPCE", nil
	case "code128":
		return "Code128", nil
	case "code39":
		return "Code39", nil
	case "code93":
		return "Code93", nil
	case "codabar":
		return "Codabar", nil
	case "itf":
		return "ITF", nil
	case "itf14":
		return "ITF14", nil
	case "databar", "gs1databar":
		return "DataBar", nil
	case "databarexp", "databarexpanded", "gs1databarexpanded":
		return "DataBarExp", nil
	case "databarltd", "databarlimited", "gs1databarlimited":
		return "DataBarLtd", nil
	case "databaromni":
		return "DataBarOmni", nil
	case "databarstacked", "databarstk":
		return "DataBarStk", nil
	default:
		return "", fmt.Errorf("未対応のバーコード規格またはプリセットです: %q", raw)
	}
}

// normalizeBarcodeFormat normalizes zxing-cpp format HRI names into concise display labels.
func normalizeBarcodeFormat(raw string) string {
	key := normalizeFormatLookupKey(raw)
	switch key {
	case "rmqr", "rmqrcode":
		return "rMQR"
	case "qrcode", "qrcodemodel1", "qrcodemodel2":
		return "QR Code"
	case "microqr", "microqrcode":
		return "Micro QR"
	case "datamatrix":
		return "Data Matrix"
	case "aztec", "azteccode":
		return "Aztec"
	case "aztecrune":
		return "Aztec Rune"
	case "pdf417", "compactpdf417":
		return "PDF417"
	case "micropdf417":
		return "MicroPDF417"
	case "maxicode":
		return "MaxiCode"
	case "ean13":
		return "EAN-13"
	case "ean8":
		return "EAN-8"
	case "upca":
		return "UPC-A"
	case "upce":
		return "UPC-E"
	case "code128":
		return "Code 128"
	case "code39", "code39standard", "code39std", "code39extended", "code39ext":
		return "Code 39"
	case "code93":
		return "Code 93"
	case "codabar":
		return "Codabar"
	case "itf":
		return "ITF"
	case "itf14":
		return "ITF-14"
	case "databar", "databaromni":
		return "GS1 DataBar"
	case "databarlimited", "databarltd":
		return "GS1 DataBar Limited"
	case "databarexpanded", "databarexp":
		return "GS1 DataBar Expanded"
	case "databarstacked", "databarstk":
		return "GS1 DataBar Stacked"
	case "databarstackedomni", "databarstkomni":
		return "GS1 DataBar Stacked Omni"
	case "databarexpandedstacked", "databarexpstk":
		return "GS1 DataBar Expanded Stacked"
	default:
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return "Unknown"
		}
		return trimmed
	}
}

// isAllowedBrowserURL permits only absolute http/https URLs with a non-empty host
// and no whitespace or control characters.
func isAllowedBrowserURL(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	for _, r := range trimmed {
		if r <= 0x20 || r == 0x7f {
			return "", false
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return "", false
	}
	if parsed.Opaque != "" || parsed.Host == "" || parsed.Hostname() == "" {
		return "", false
	}
	return trimmed, true
}

// deduplicateBarcodeDetections normalizes format/URL classification and drops duplicate
// (format, text) entries while preserving detection order.
func deduplicateBarcodeDetections(detections []BarcodeDetection) []BarcodeDetection {
	if len(detections) == 0 {
		return nil
	}
	type key struct {
		format string
		text   string
	}
	seen := make(map[key]struct{}, len(detections))
	out := make([]BarcodeDetection, 0, len(detections))
	for _, det := range detections {
		if det.Text == "" {
			continue
		}
		format := normalizeBarcodeFormat(det.Format)
		text := det.Text
		normalizedURL, isURL := isAllowedBrowserURL(text)
		if isURL {
			text = normalizedURL
		}
		k := key{format: format, text: text}
		if _, exists := seen[k]; exists {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, BarcodeDetection{
			Format: format,
			Text:   text,
			IsURL:  isURL,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// escapeBarcodeCommentText keeps each barcode result safely on a single line and escapes
// double quotes and backslashes so Eagle comments never break structure.
func escapeBarcodeCommentText(text string) string {
	s := strings.ReplaceAll(text, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteByte(' ')
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

// formatBarcodeEagleCommentLine renders a barcode detection in the required Eagle comment format:
// [<形式>]読み取り結果："<内容>"
func formatBarcodeEagleCommentLine(det BarcodeDetection) string {
	format := normalizeBarcodeFormat(det.Format)
	return fmt.Sprintf(`[%s]読み取り結果："%s"`, format, escapeBarcodeCommentText(det.Text))
}

// appendEagleAnnotationLines appends lines to an existing Eagle annotation without
// overwriting existing content and without duplicating lines already present.
func appendEagleAnnotationLines(existing string, newLines []string) string {
	normalizedExisting := strings.ReplaceAll(existing, "\r\n", "\n")
	normalizedExisting = strings.ReplaceAll(normalizedExisting, "\r", "\n")

	var lines []string
	seen := make(map[string]struct{})
	if normalizedExisting != "" {
		for _, line := range strings.Split(normalizedExisting, "\n") {
			lines = append(lines, line)
			seen[line] = struct{}{}
		}
	}

	for _, line := range newLines {
		if line == "" {
			continue
		}
		if _, exists := seen[line]; exists {
			continue
		}
		seen[line] = struct{}{}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// applyBarcodesToEagleRequest merges detected barcodes into an Eagle add request
// while preserving any existing Website (such as a VRChat world URL) and Annotation lines.
func applyBarcodesToEagleRequest(req *eagleAddRequest, detections []BarcodeDetection, cfg BarcodeScanConfig) {
	if req == nil || len(detections) == 0 {
		return
	}
	newAnnotation, newURL, changed := computeEagleBarcodeUpdate(req.Annotation, req.Website, detections, cfg)
	if !changed {
		return
	}
	req.Annotation = newAnnotation
	if strings.TrimSpace(req.Website) == "" && newURL != "" {
		req.Website = newURL
	}
}

// computeEagleBarcodeUpdate calculates the updated Eagle annotation and optional website/url
// without overwriting any existing comment lines or existing URL, and without duplicating lines.
func computeEagleBarcodeUpdate(existingAnnotation, existingURL string, detections []BarcodeDetection, cfg BarcodeScanConfig) (newAnnotation string, newURL string, changed bool) {
	newAnnotation = existingAnnotation
	newURL = strings.TrimSpace(existingURL)
	if len(detections) == 0 {
		return newAnnotation, newURL, false
	}
	deduped := deduplicateBarcodeDetections(detections)
	var commentLines []string
	for _, det := range deduped {
		if det.IsURL {
			if !cfg.ShouldRecordURLInEagle() {
				continue
			}
			if newURL == "" {
				newURL = det.Text
			}
			commentLines = append(commentLines, formatBarcodeEagleCommentLine(det))
		} else {
			if !cfg.ShouldAppendNonURLToEagleComment() {
				continue
			}
			commentLines = append(commentLines, formatBarcodeEagleCommentLine(det))
		}
	}
	if len(commentLines) > 0 {
		newAnnotation = appendEagleAnnotationLines(existingAnnotation, commentLines)
	}
	changed = newAnnotation != existingAnnotation || newURL != strings.TrimSpace(existingURL)
	return newAnnotation, newURL, changed
}

// logDetectedBarcodes always writes formatted barcode result lines to stdout and annotate.log
// regardless of whether Eagle import succeeds, is skipped, or is disabled.
func logDetectedBarcodes(sourcePath string, detections []BarcodeDetection) {
	writeDetectedBarcodes(os.Stdout, appendLog, sourcePath, detections)
}

func writeDetectedBarcodes(stdout io.Writer, logFn func(string), sourcePath string, detections []BarcodeDetection) {
	deduped := deduplicateBarcodeDetections(detections)
	if len(deduped) == 0 {
		return
	}
	base := filepath.Base(sourcePath)
	if stdout != nil {
		fmt.Fprintf(stdout, "[%s] バーコード検出: %d 件\n", base, len(deduped))
	}
	if logFn != nil {
		logFn(fmt.Sprintf("バーコード検出 (%s): %d 件", sourcePath, len(deduped)))
	}
	for _, det := range deduped {
		line := formatBarcodeEagleCommentLine(det)
		if stdout != nil {
			fmt.Fprintln(stdout, line)
		}
		if logFn != nil {
			logFn(line)
		}
	}
}

// BarcodeURLActionResult reports which URLs were opened or skipped during action handling.
type BarcodeURLActionResult struct {
	OpenedURLs  []string
	SkippedURLs []string
	Errors      []error
}

// openDetectedBarcodeURLs opens detected HTTP/HTTPS URLs according to config,
// batch-mode suppression, and per-image limit guards.
func openDetectedBarcodeURLs(detections []BarcodeDetection, cfg BarcodeScanConfig, isBatch bool, opener URLOpener) BarcodeURLActionResult {
	var res BarcodeURLActionResult
	deduped := deduplicateBarcodeDetections(detections)
	if len(deduped) == 0 {
		return res
	}
	if opener == nil {
		opener = getURLOpener()
	}

	allowOpen := cfg.ShouldOpenURLInBrowser() && (!isBatch || cfg.ShouldOpenURLInBatch())
	limit := cfg.MaxURLs()
	seenURL := make(map[string]struct{})

	for _, det := range deduped {
		if !det.IsURL {
			continue
		}
		if _, exists := seenURL[det.Text]; exists {
			continue
		}
		seenURL[det.Text] = struct{}{}

		if !allowOpen || len(res.OpenedURLs) >= limit {
			res.SkippedURLs = append(res.SkippedURLs, det.Text)
			continue
		}
		if err := opener.OpenURL(det.Text); err != nil {
			res.Errors = append(res.Errors, fmt.Errorf("URL起動エラー (%s): %w", det.Text, err))
			continue
		}
		res.OpenedURLs = append(res.OpenedURLs, det.Text)
	}
	return res
}

// loadSharedImage reads a file once and decodes its pixel data once so that metadata
// parsing, barcode scanning, and annotation rendering can all share the same data.
func loadSharedImage(path string) (rawBytes []byte, img image.Image, format string, err error) {
	rawBytes, err = os.ReadFile(path)
	if err != nil {
		return nil, nil, "", err
	}
	img, format, decodeErr := image.Decode(bytes.NewReader(rawBytes))
	if decodeErr != nil {
		// Return rawBytes even if pixel decoding failed so metadata fallback continues to work.
		return rawBytes, nil, "", decodeErr
	}
	return rawBytes, img, format, nil
}

// populateRecordBarcodes scans record.decodedImage (decoding once if needed) when barcode scanning is enabled.
func populateRecordBarcodes(record *PhotoRecord, cfg BarcodeScanConfig, scanner BarcodeScanner) error {
	if record == nil || !cfg.IsEnabled() {
		return nil
	}
	if record.decodedImage == nil && record.SourcePath != "" {
		rawBytes, img, format, err := loadSharedImage(record.SourcePath)
		if len(rawBytes) > 0 && len(record.rawImageBytes) == 0 {
			record.rawImageBytes = rawBytes
		}
		if err == nil && img != nil {
			record.decodedImage = img
			record.decodedFormat = format
		} else {
			return nil
		}
	}
	if record.decodedImage == nil {
		return nil
	}
	if scanner == nil {
		scanner = getBarcodeScanner()
	}
	// Acquire a worker slot before starting the per-image execution timeout so
	// burst photo captures queued behind other scans never exhaust their timeout while waiting.
	sem := getBarcodeScanSem()
	sem <- struct{}{}
	defer func() { <-sem }()

	ctx, cancel := context.WithTimeout(context.Background(), barcodeScanTimeout)
	defer cancel()

	detections, err := scanner.Scan(ctx, record.decodedImage, cfg)
	if err != nil {
		return err
	}
	record.Barcodes = deduplicateBarcodeDetections(detections)
	return nil
}

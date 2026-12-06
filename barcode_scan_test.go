package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shogo82148/qrcode"
	"github.com/shogo82148/qrcode/rmqr"
	xdraw "golang.org/x/image/draw"
)

type mockURLOpener struct {
	mu     sync.Mutex
	opened []string
	err    error
}

func (m *mockURLOpener) OpenURL(rawURL string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.opened = append(m.opened, rawURL)
	return nil
}

func (m *mockURLOpener) Opened() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.opened...)
}

func withMockURLOpener(t *testing.T, opener URLOpener) {
	t.Helper()
	barcodeDepsMu.Lock()
	prev := defaultOpenerInstance
	defaultOpenerInstance = opener
	barcodeDepsMu.Unlock()
	t.Cleanup(func() {
		barcodeDepsMu.Lock()
		defaultOpenerInstance = prev
		barcodeDepsMu.Unlock()
	})
}

func TestIsAllowedBrowserURL(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
		norm string
	}{
		{raw: "https://vrchat.com/home/world/wrld_1234", want: true, norm: "https://vrchat.com/home/world/wrld_1234"},
		{raw: "http://example.com/path?a=1&b=2#sec", want: true, norm: "http://example.com/path?a=1&b=2#sec"},
		{raw: "HTTPS://EXAMPLE.COM/UPPER", want: true, norm: "HTTPS://EXAMPLE.COM/UPPER"},
		{raw: "  https://example.com/trimmed  ", want: true, norm: "https://example.com/trimmed"},
		{raw: "file:///C:/Windows/win.ini", want: false},
		{raw: "file://localhost/etc/passwd", want: false},
		{raw: "javascript:alert(1)", want: false},
		{raw: "JAVASCRIPT:void(0)", want: false},
		{raw: "data:text/html,<h1>x</h1>", want: false},
		{raw: "mailto:user@example.com", want: false},
		{raw: "ftp://example.com/file", want: false},
		{raw: "example.com/no-scheme", want: false},
		{raw: "http://", want: false},
		{raw: "https:///missing-host", want: false},
		{raw: "http:opaque.example.com", want: false},
		{raw: "https://example.com/with space", want: false},
		{raw: "https://example.com/line\nbreak", want: false},
		{raw: "just plain text", want: false},
		{raw: "4901234567894", want: false},
		{raw: "", want: false},
	}

	for _, tc := range cases {
		got, ok := isAllowedBrowserURL(tc.raw)
		if ok != tc.want {
			t.Errorf("isAllowedBrowserURL(%q) ok = %v; want %v (norm=%q)", tc.raw, ok, tc.want, got)
		}
		if ok && got != tc.norm {
			t.Errorf("isAllowedBrowserURL(%q) norm = %q; want %q", tc.raw, got, tc.norm)
		}
	}
}

func TestFormatBarcodeEagleCommentLineAndEscaping(t *testing.T) {
	cases := []struct {
		det  BarcodeDetection
		want string
	}{
		{
			det:  BarcodeDetection{Format: "rMQR Code", Text: "abc"},
			want: `[rMQR]読み取り結果："abc"`,
		},
		{
			det:  BarcodeDetection{Format: "EAN-13", Text: "4901234567894"},
			want: `[EAN-13]読み取り結果："4901234567894"`,
		},
		{
			det:  BarcodeDetection{Format: "QR Code", Text: "line1\r\n\"quoted\"\\tail\tok"},
			want: `[QR Code]読み取り結果："line1\n\"quoted\"\\tail\tok"`,
		},
	}

	for _, tc := range cases {
		if got := formatBarcodeEagleCommentLine(tc.det); got != tc.want {
			t.Errorf("formatBarcodeEagleCommentLine(%+v) = %q; want %q", tc.det, got, tc.want)
		}
	}
}

func TestAppendEagleAnnotationLinesPreservesExistingAndDeduplicates(t *testing.T) {
	existing := "World: Midnight Bar\nInstance: 12345 (Friends)"
	lines := []string{
		`[rMQR]読み取り結果："abc"`,
		`[EAN-13]読み取り結果："4901234567894"`,
		`[rMQR]読み取り結果："abc"`,
		"World: Midnight Bar",
	}

	got := appendEagleAnnotationLines(existing, lines)
	want := strings.Join([]string{
		"World: Midnight Bar",
		"Instance: 12345 (Friends)",
		`[rMQR]読み取り結果："abc"`,
		`[EAN-13]読み取り結果："4901234567894"`,
	}, "\n")
	if got != want {
		t.Fatalf("appendEagleAnnotationLines:\ngot:\n%s\nwant:\n%s", got, want)
	}

	// Appending the same lines again must be a no-op.
	got2 := appendEagleAnnotationLines(got, lines)
	if got2 != want {
		t.Fatalf("second append duplicated lines:\ngot:\n%s\nwant:\n%s", got2, want)
	}
}

func TestApplyBarcodesToEagleRequest(t *testing.T) {
	cfg := defaultBarcodeScanConfig()

	t.Run("PreservesExistingWorldWebsiteAndAppendsURLAndNonURL", func(t *testing.T) {
		req := eagleAddRequest{
			Website:    "https://vrchat.com/home/world/wrld_existing",
			Annotation: "World: Existing World\nInstance: 999 (Public)",
		}
		detections := []BarcodeDetection{
			{Format: "QR Code", Text: "https://example.com/poster"},
			{Format: "QR Code", Text: "https://example.com/poster"}, // duplicate
			{Format: "rMQR Code", Text: "abc"},
			{Format: "EAN-13", Text: "4901234567894"},
		}
		applyBarcodesToEagleRequest(&req, detections, cfg)

		if req.Website != "https://vrchat.com/home/world/wrld_existing" {
			t.Fatalf("existing world website must not be overwritten, got %q", req.Website)
		}
		wantAnnotation := strings.Join([]string{
			"World: Existing World",
			"Instance: 999 (Public)",
			`[QR Code]読み取り結果："https://example.com/poster"`,
			`[rMQR]読み取り結果："abc"`,
			`[EAN-13]読み取り結果："4901234567894"`,
		}, "\n")
		if req.Annotation != wantAnnotation {
			t.Fatalf("annotation mismatch:\ngot:\n%s\nwant:\n%s", req.Annotation, wantAnnotation)
		}
	})

	t.Run("SetsWebsiteWhenEmptyAndRecordsAllURLsInAnnotation", func(t *testing.T) {
		req := eagleAddRequest{}
		detections := []BarcodeDetection{
			{Format: "QR Code", Text: "https://example.com/first"},
			{Format: "rMQR", Text: "https://example.com/second"},
		}
		applyBarcodesToEagleRequest(&req, detections, cfg)

		if req.Website != "https://example.com/first" {
			t.Fatalf("website = %q; want first detected URL", req.Website)
		}
		wantAnnotation := strings.Join([]string{
			`[QR Code]読み取り結果："https://example.com/first"`,
			`[rMQR]読み取り結果："https://example.com/second"`,
		}, "\n")
		if req.Annotation != wantAnnotation {
			t.Fatalf("annotation = %q; want %q", req.Annotation, wantAnnotation)
		}
	})

	t.Run("RespectsAppendNonURLFlag", func(t *testing.T) {
		disabledNonURL := defaultBarcodeScanConfig()
		disabledNonURL.AppendNonURLToEagleComment = boolPtr(false)
		req := eagleAddRequest{Annotation: "World: KeepMe"}
		applyBarcodesToEagleRequest(&req, []BarcodeDetection{
			{Format: "rMQR", Text: "non-url"},
		}, disabledNonURL)
		if req.Annotation != "World: KeepMe" {
			t.Fatalf("non-URL comment should not be appended when disabled, got %q", req.Annotation)
		}
	})
}

func TestOpenDetectedBarcodeURLsBatchSuppressionAndLimit(t *testing.T) {
	detections := []BarcodeDetection{
		{Format: "QR Code", Text: "https://example.com/1"},
		{Format: "rMQR", Text: "https://example.com/1"}, // same URL via different format -> open once
		{Format: "QR Code", Text: "https://example.com/2"},
		{Format: "QR Code", Text: "https://example.com/3"},
		{Format: "rMQR", Text: "not-a-url"},
		{Format: "QR Code", Text: "javascript:alert(1)"},
		{Format: "QR Code", Text: "file:///C:/secret.txt"},
	}

	t.Run("SingleModeRespectsMaxURLsPerImage", func(t *testing.T) {
		cfg := defaultBarcodeScanConfig()
		cfg.MaxURLsPerImage = intPtr(2)
		opener := &mockURLOpener{}

		res := openDetectedBarcodeURLs(detections, cfg, false, opener)
		wantOpened := []string{"https://example.com/1", "https://example.com/2"}
		if !reflect.DeepEqual(opener.Opened(), wantOpened) {
			t.Fatalf("opened = %#v; want %#v", opener.Opened(), wantOpened)
		}
		if !reflect.DeepEqual(res.SkippedURLs, []string{"https://example.com/3"}) {
			t.Fatalf("skipped = %#v; want [https://example.com/3]", res.SkippedURLs)
		}
	})

	t.Run("BatchModeSuppressesBrowserLaunchByDefault", func(t *testing.T) {
		cfg := defaultBarcodeScanConfig()
		opener := &mockURLOpener{}

		res := openDetectedBarcodeURLs(detections, cfg, true, opener)
		if len(opener.Opened()) != 0 {
			t.Fatalf("batch mode should suppress URL opening, opened = %#v", opener.Opened())
		}
		if len(res.SkippedURLs) != 3 {
			t.Fatalf("expected 3 skipped URLs, got %#v", res.SkippedURLs)
		}
	})

	t.Run("BatchModeAllowsLaunchWhenExplicitlyEnabled", func(t *testing.T) {
		cfg := defaultBarcodeScanConfig()
		cfg.OpenURLInBatch = boolPtr(true)
		cfg.MaxURLsPerImage = intPtr(2)
		opener := &mockURLOpener{}

		openDetectedBarcodeURLs(detections, cfg, true, opener)
		wantOpened := []string{"https://example.com/1", "https://example.com/2"}
		if !reflect.DeepEqual(opener.Opened(), wantOpened) {
			t.Fatalf("opened in batch = %#v; want %#v", opener.Opened(), wantOpened)
		}
	})

	t.Run("ZeroLimitOpensNothing", func(t *testing.T) {
		cfg := defaultBarcodeScanConfig()
		cfg.MaxURLsPerImage = intPtr(0)
		opener := &mockURLOpener{}

		openDetectedBarcodeURLs(detections, cfg, false, opener)
		if len(opener.Opened()) != 0 {
			t.Fatalf("max_urls_per_image=0 should open nothing, got %#v", opener.Opened())
		}
	})
}

func TestBarcodeScanConfigBackwardCompatibilityAndFormats(t *testing.T) {
	t.Run("MissingBlockUsesSafeDefaults", func(t *testing.T) {
		var parsed Config
		if err := json.Unmarshal([]byte(`{"dateFormat":"2006-01-02"}`), &parsed); err != nil {
			t.Fatal(err)
		}
		merged := mergeConfig(getDefaultConfig(), &parsed)
		if !merged.BarcodeScan.IsEnabled() {
			t.Fatal("default barcode_scan.enabled should be true")
		}
		if merged.BarcodeScan.ShouldOpenURLInBatch() {
			t.Fatal("default barcode_scan.open_url_in_batch should be false")
		}
		if merged.BarcodeScan.MaxURLs() != 3 {
			t.Fatalf("default max_urls_per_image = %d; want 3", merged.BarcodeScan.MaxURLs())
		}
	})

	t.Run("PresetAndArrayFormatsUnmarshalAndResolve", func(t *testing.T) {
		var cfgPreset Config
		if err := json.Unmarshal([]byte(`{"barcode_scan":{"enabled":false,"formats":"qr_rmqr_only","max_urls_per_image":0}}`), &cfgPreset); err != nil {
			t.Fatal(err)
		}
		merged := mergeConfig(getDefaultConfig(), &cfgPreset)
		if merged.BarcodeScan.IsEnabled() {
			t.Fatal("explicit enabled=false should override default")
		}
		if merged.BarcodeScan.MaxURLs() != 0 {
			t.Fatalf("explicit max_urls_per_image=0 should override default, got %d", merged.BarcodeScan.MaxURLs())
		}
		resolved, err := resolveBarcodeScanFormats(merged.BarcodeScan.Formats)
		if err != nil {
			t.Fatal(err)
		}
		if resolved != "QRCodeModel1,QRCodeModel2,RMQRCode" {
			t.Fatalf("resolved qr_rmqr_only = %q", resolved)
		}

		var cfgArray Config
		if err := json.Unmarshal([]byte(`{"barcode_scan":{"formats":["QR Code","rMQR","EAN-13","GS1 DataBar"]}}`), &cfgArray); err != nil {
			t.Fatal(err)
		}
		resolvedArr, err := resolveBarcodeScanFormats(cfgArray.BarcodeScan.Formats)
		if err != nil {
			t.Fatal(err)
		}
		wantArr := "QRCodeModel1,QRCodeModel2,RMQRCode,EAN13,DataBar"
		if resolvedArr != wantArr {
			t.Fatalf("resolved array = %q; want %q", resolvedArr, wantArr)
		}
	})
}

func renderTestEAN13(t *testing.T, digits string, moduleWidth, barHeight, quietZone int) *image.RGBA {
	t.Helper()
	lCodes := [10]string{
		"0001101", "0011001", "0010011", "0111101", "0100011",
		"0110001", "0101111", "0111011", "0110111", "0001011",
	}
	gCodes := [10]string{
		"0100111", "0110011", "0011011", "0100001", "0011101",
		"0111001", "0000101", "0010001", "0001001", "0010111",
	}
	rCodes := [10]string{
		"1110010", "1100110", "1101100", "1000010", "1011100",
		"1001110", "1010000", "1000100", "1001000", "1110100",
	}
	parity := [10]string{
		"LLLLLL", "LLGLGG", "LLGGLG", "LLGGGL", "LGLLGG",
		"LGGLLG", "LGGGLL", "LGLGLG", "LGLGGL", "LGGLGL",
	}
	var bits strings.Builder
	bits.WriteString("101")
	pat := parity[int(digits[0]-'0')]
	for i := 0; i < 6; i++ {
		d := int(digits[i+1] - '0')
		if pat[i] == 'L' {
			bits.WriteString(lCodes[d])
		} else {
			bits.WriteString(gCodes[d])
		}
	}
	bits.WriteString("01010")
	for i := 7; i < 13; i++ {
		bits.WriteString(rCodes[int(digits[i]-'0')])
	}
	bits.WriteString("101")
	bitStr := bits.String()
	totalWidth := (len(bitStr) + quietZone*2) * moduleWidth
	totalHeight := barHeight + quietZone*2*moduleWidth
	img := image.NewRGBA(image.Rect(0, 0, totalWidth, totalHeight))
	draw.Draw(img, img.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	topY := quietZone * moduleWidth
	for i := 0; i < len(bitStr); i++ {
		if bitStr[i] == '1' {
			x0 := (quietZone + i) * moduleWidth
			draw.Draw(img, image.Rect(x0, topY, x0+moduleWidth, topY+barHeight), &image.Uniform{color.Black}, image.Point{}, draw.Src)
		}
	}
	return img
}

func scaleAndPadTestCode(src image.Image, factor, pad int) *image.RGBA {
	b := src.Bounds()
	w := b.Dx() * factor
	h := b.Dy() * factor
	scaled := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.NearestNeighbor.Scale(scaled, scaled.Bounds(), src, b, draw.Src, nil)
	out := image.NewRGBA(image.Rect(0, 0, w+pad*2, h+pad*2))
	draw.Draw(out, out.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(out, image.Rect(pad, pad, pad+w, pad+h), scaled, image.Point{}, draw.Src)
	return out
}

func writePNGFile(t *testing.T, path string, img image.Image) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBarcodeScanIntegrationQR_RMQR_EAN13_EndToEnd(t *testing.T) {
	oldConfig := appConfig
	oldContext := vrchatContext
	t.Cleanup(func() {
		eagleIndexSingleton.Lock()
		if eagleIndexSingleton.index != nil {
			_ = eagleIndexSingleton.index.db.Close()
			eagleIndexSingleton.index = nil
			eagleIndexSingleton.path = ""
			eagleIndexSingleton.url = ""
		}
		eagleIndexSingleton.Unlock()
		appConfig = oldConfig
		vrchatContext = oldContext
	})

	// Build composite sample image containing QR (URL), rMQR ("abc"), and EAN-13 ("4901234567894").
	qrImg, err := qrcode.Encode([]byte("https://example.com/vrc-poster"), qrcode.WithModuleSize(4), qrcode.WithQuietZone(4))
	if err != nil {
		t.Fatal(err)
	}
	rmqrRaw, err := rmqr.Encode([]byte("abc"), rmqr.WithLevel(rmqr.LevelM), rmqr.WithPriority(rmqr.PriorityHeight))
	if err != nil {
		t.Fatal(err)
	}
	rmqrImg := scaleAndPadTestCode(rmqrRaw, 4, 16)
	eanImg := renderTestEAN13(t, "4901234567894", 3, 100, 12)

	canvas := image.NewRGBA(image.Rect(0, 0, 1280, 720))
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(canvas, image.Rect(40, 40, 40+qrImg.Bounds().Dx(), 40+qrImg.Bounds().Dy()), qrImg, qrImg.Bounds().Min, draw.Src)
	draw.Draw(canvas, image.Rect(420, 60, 420+rmqrImg.Bounds().Dx(), 60+rmqrImg.Bounds().Dy()), rmqrImg, rmqrImg.Bounds().Min, draw.Src)
	draw.Draw(canvas, image.Rect(420, 320, 420+eanImg.Bounds().Dx(), 320+eanImg.Bounds().Dy()), eanImg, eanImg.Bounds().Min, draw.Src)

	workDir := t.TempDir()
	t.Cleanup(func() {
		eagleIndexSingleton.Lock()
		if eagleIndexSingleton.index != nil {
			_ = eagleIndexSingleton.index.db.Close()
			eagleIndexSingleton.index = nil
			eagleIndexSingleton.path = ""
			eagleIndexSingleton.url = ""
		}
		eagleIndexSingleton.Unlock()
	})
	imgPath := filepath.Join(workDir, "VRChat_2026-07-10_01-08-46.000_1280x720.png")
	writePNGFile(t, imgPath, canvas)

	// Verify preset filtering directly on the composite image.
	scanner := getBarcodeScanner()
	qrRMQRCfg := defaultBarcodeScanConfig()
	qrRMQRCfg.Formats = BarcodeFormatsConfig{Preset: "qr_rmqr_only"}
	filtered, err := scanner.Scan(context.Background(), canvas, qrRMQRCfg)
	if err != nil {
		t.Fatalf("Scan(qr_rmqr_only) failed: %v", err)
	}
	if len(filtered) != 2 {
		t.Fatalf("expected 2 results for qr_rmqr_only, got %+v", filtered)
	}
	for _, det := range filtered {
		if det.Format == "EAN-13" {
			t.Fatalf("EAN-13 should not be returned under qr_rmqr_only: %+v", filtered)
		}
	}

	// Capture Eagle API add requests via an in-process fake Eagle server.
	eagleLib := filepath.Join(workDir, "Test.library")
	if err := os.MkdirAll(filepath.Join(eagleLib, "images"), 0700); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var capturedReqs []eagleAddRequest
	var capturedUpdates []eagleUpdateRequest
	storedAnnotation := ""
	storedURL := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/library/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"path": eagleLib}})
		case "/api/v2/item/get":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"data": []any{}, "total": 0}})
		case "/api/v2/item/add":
			var req eagleAddRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			capturedReqs = append(capturedReqs, req)
			storedAnnotation = req.Annotation
			storedURL = req.Website
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"id": "ITEM001"}})
		case "/api/item/info":
			mu.Lock()
			ann := storedAnnotation
			u := storedURL
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"id": r.URL.Query().Get("id"), "annotation": ann, "url": u}})
		case "/api/item/update":
			var req eagleUpdateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			capturedUpdates = append(capturedUpdates, req)
			if req.Annotation != nil {
				storedAnnotation = *req.Annotation
			}
			if req.URL != nil {
				storedURL = *req.URL
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	appConfig = getDefaultConfig()
	appConfig.Eagle.BaseURL = server.URL
	appConfig.Eagle.HashIndexPath = filepath.Join(workDir, "eagle-hash.sqlite")
	appConfig.State.Path = filepath.Join(workDir, "watch-state.jsonl")
	appConfig.Watcher.AmazonPhotosOutputDir = filepath.Join(workDir, "amazon-out")
	appConfig.Watcher.VRChatLogDir = filepath.Join(workDir, "no-logs")
	appConfig.Watcher.VisitLogDir = filepath.Join(workDir, "no-visits")
	appConfig.Notifications.ToastEnabled = boolPtr(false)
	vrchatContext = nil

	opener := &mockURLOpener{}
	withMockURLOpener(t, opener)

	// Single-file (watch/process-file) mode: URL should open in browser and all codes recorded in Eagle.
	entry := processWatchedFileWithBatch(imgPath, true, false)
	if entry.Error != "" {
		t.Fatalf("processWatchedFileWithBatch failed: %+v", entry)
	}
	if entry.EagleStatus != processingStatusSuccess || entry.AmazonStatus != processingStatusSuccess {
		t.Fatalf("unexpected statuses: eagle=%q amazon=%q", entry.EagleStatus, entry.AmazonStatus)
	}
	if _, err := os.Stat(entry.OutputPath); err != nil {
		t.Fatalf("annotated output missing: %v", err)
	}
	if !reflect.DeepEqual(opener.Opened(), []string{"https://example.com/vrc-poster"}) {
		t.Fatalf("opened URLs = %#v; want [https://example.com/vrc-poster]", opener.Opened())
	}

	mu.Lock()
	defer mu.Unlock()
	if len(capturedReqs) != 1 {
		t.Fatalf("expected 1 Eagle add request, got %d", len(capturedReqs))
	}
	gotReq := capturedReqs[0]
	if gotReq.Website != "https://example.com/vrc-poster" {
		t.Fatalf("Eagle Website = %q; want https://example.com/vrc-poster", gotReq.Website)
	}
	for _, wantLine := range []string{
		`[QR Code]読み取り結果："https://example.com/vrc-poster"`,
		`[rMQR]読み取り結果："abc"`,
		`[EAN-13]読み取り結果："4901234567894"`,
	} {
		if !strings.Contains(gotReq.Annotation, wantLine) {
			t.Errorf("Eagle Annotation missing %q:\n%s", wantLine, gotReq.Annotation)
		}
	}

	// Batch mode with default open_url_in_batch=false must suppress browser opening.
	// Also, since all lines are already present on ITEM001, no redundant update call should happen.
	batchOpener := &mockURLOpener{}
	withMockURLOpener(t, batchOpener)
	mu.Unlock()
	_ = processWatchedFileWithBatch(imgPath, true, true)
	mu.Lock()
	if len(batchOpener.Opened()) != 0 {
		t.Fatalf("batch mode must not open browser URLs, got %#v", batchOpener.Opened())
	}
	if len(capturedUpdates) != 0 {
		t.Fatalf("duplicate lines should not trigger redundant Eagle update, got %+v", capturedUpdates)
	}
}

func TestWriteDetectedBarcodesOutputsFormattedLines(t *testing.T) {
	var stdout bytes.Buffer
	var logs []string
	writeDetectedBarcodes(&stdout, func(msg string) {
		logs = append(logs, msg)
	}, `C:\VRChat\shot.png`, []BarcodeDetection{
		{Format: "rMQR Code", Text: "abc"},
		{Format: "rMQR", Text: "abc"}, // duplicate
		{Format: "EAN-13", Text: "4901234567894"},
	})

	outStr := stdout.String()
	for _, want := range []string{
		`[rMQR]読み取り結果："abc"`,
		`[EAN-13]読み取り結果："4901234567894"`,
	} {
		if !strings.Contains(outStr, want) {
			t.Errorf("stdout missing %q:\n%s", want, outStr)
		}
		foundLog := false
		for _, l := range logs {
			if l == want {
				foundLog = true
				break
			}
		}
		if !foundLog {
			t.Errorf("annotate.log entries missing %q: %#v", want, logs)
		}
	}
}

func TestDuplicateEagleItemAppendsBarcodesWithoutOverwriting(t *testing.T) {
	oldConfig := appConfig
	oldContext := vrchatContext
	t.Cleanup(func() {
		appConfig = oldConfig
		vrchatContext = oldContext
	})

	workDir := t.TempDir()
	t.Cleanup(func() {
		eagleIndexSingleton.Lock()
		if eagleIndexSingleton.index != nil {
			_ = eagleIndexSingleton.index.db.Close()
			eagleIndexSingleton.index = nil
			eagleIndexSingleton.path = ""
			eagleIndexSingleton.url = ""
		}
		eagleIndexSingleton.Unlock()
	})

	rmqrRaw, err := rmqr.Encode([]byte("abc"), rmqr.WithLevel(rmqr.LevelM), rmqr.WithPriority(rmqr.PriorityHeight))
	if err != nil {
		t.Fatal(err)
	}
	imgPath := filepath.Join(workDir, "VRChat_2026-07-10_02-00-00.000_800x400.png")
	writePNGFile(t, imgPath, scaleAndPadTestCode(rmqrRaw, 4, 24))
	imgBytes, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatal(err)
	}

	// Pre-populate Eagle library with the exact same image bytes so hash index treats it as duplicate.
	eagleLib := filepath.Join(workDir, "Existing.library")
	itemDir := filepath.Join(eagleLib, "images", "EXIST001.info")
	if err := os.MkdirAll(itemDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(itemDir, "existing.png"), imgBytes, 0600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	addCalls := 0
	var updateReqs []eagleUpdateRequest
	currentAnnotation := "World: Old World\nInstance: 123 (Public)"
	currentURL := "https://vrchat.com/home/world/wrld_old"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/library/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"path": eagleLib}})
		case "/api/v2/item/get":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data": map[string]any{
					"data":  []eagleListItem{{ID: "EXIST001", Name: "existing", Ext: "png"}},
					"total": 1,
				},
			})
		case "/api/v2/item/add":
			mu.Lock()
			addCalls++
			mu.Unlock()
			http.Error(w, "should not add duplicate", http.StatusInternalServerError)
		case "/api/item/info":
			mu.Lock()
			ann := currentAnnotation
			u := currentURL
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"data":   map[string]any{"id": "EXIST001", "annotation": ann, "url": u},
			})
		case "/api/item/update":
			var req eagleUpdateRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			updateReqs = append(updateReqs, req)
			if req.Annotation != nil {
				currentAnnotation = *req.Annotation
			}
			if req.URL != nil {
				currentURL = *req.URL
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	appConfig = getDefaultConfig()
	appConfig.Eagle.BaseURL = server.URL
	appConfig.Eagle.HashIndexPath = filepath.Join(workDir, "eagle-hash.sqlite")
	appConfig.State.Path = filepath.Join(workDir, "watch-state.jsonl")
	appConfig.Watcher.AmazonPhotosOutputDir = filepath.Join(workDir, "amazon-out")
	appConfig.Watcher.VRChatLogDir = filepath.Join(workDir, "no-logs")
	appConfig.Watcher.VisitLogDir = filepath.Join(workDir, "no-visits")
	appConfig.Notifications.ToastEnabled = boolPtr(false)
	vrchatContext = nil

	entry := processWatchedFileWithBatch(imgPath, true, false)
	if entry.Error != "" {
		t.Fatalf("unexpected error: %+v", entry)
	}
	if entry.EagleStatus != processingStatusDuplicate {
		t.Fatalf("EagleStatus = %q; want duplicate", entry.EagleStatus)
	}

	mu.Lock()
	if addCalls != 0 {
		mu.Unlock()
		t.Fatalf("addCalls = %d; want 0", addCalls)
	}
	if len(updateReqs) != 1 {
		mu.Unlock()
		t.Fatalf("updateReqs = %d; want 1", len(updateReqs))
	}
	req := updateReqs[0]
	if req.ID != "EXIST001" || req.Annotation == nil || req.URL != nil {
		mu.Unlock()
		t.Fatalf("unexpected update request: %+v", req)
	}
	wantAnn := "World: Old World\nInstance: 123 (Public)\n[rMQR]読み取り結果：\"abc\""
	if *req.Annotation != wantAnn {
		mu.Unlock()
		t.Fatalf("updated annotation =\n%s\nwant:\n%s", *req.Annotation, wantAnn)
	}
	mu.Unlock()

	// Reprocessing the same duplicate image must NOT trigger another update.
	entry2 := processWatchedFileWithBatch(imgPath, true, false)
	if entry2.Error != "" {
		t.Fatalf("second run unexpected error: %+v", entry2)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(updateReqs) != 1 {
		t.Fatalf("second run should not duplicate lines or call update again; updateReqs=%d", len(updateReqs))
	}
}

func TestBarcodeScanIndividualSampleImages(t *testing.T) {
	scanner := getBarcodeScanner()
	cfg := defaultBarcodeScanConfig()
	ctx := context.Background()

	t.Run("SampleQR_URL", func(t *testing.T) {
		qrImg, err := qrcode.Encode([]byte("https://vrchat.com/home/world/wrld_sample"), qrcode.WithModuleSize(4), qrcode.WithQuietZone(4))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "sample_qr.png")
		writePNGFile(t, path, qrImg)
		_, decoded, _, err := loadSharedImage(path)
		if err != nil {
			t.Fatal(err)
		}
		res, err := scanner.Scan(ctx, decoded, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || !res[0].IsURL || res[0].Format != "QR Code" || res[0].Text != "https://vrchat.com/home/world/wrld_sample" {
			t.Fatalf("unexpected QR sample result: %+v", res)
		}
	})

	t.Run("SampleRMQR_NonURL", func(t *testing.T) {
		raw, err := rmqr.Encode([]byte("abc"), rmqr.WithLevel(rmqr.LevelM), rmqr.WithPriority(rmqr.PriorityHeight))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "sample_rmqr.png")
		writePNGFile(t, path, scaleAndPadTestCode(raw, 4, 16))
		_, decoded, _, err := loadSharedImage(path)
		if err != nil {
			t.Fatal(err)
		}
		res, err := scanner.Scan(ctx, decoded, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].IsURL || res[0].Format != "rMQR" || res[0].Text != "abc" {
			t.Fatalf("unexpected rMQR sample result: %+v", res)
		}
		if got := formatBarcodeEagleCommentLine(res[0]); got != `[rMQR]読み取り結果："abc"` {
			t.Fatalf("formatted comment = %q", got)
		}
	})

	t.Run("SampleEAN13_NonURL", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "sample_ean13.png")
		writePNGFile(t, path, renderTestEAN13(t, "4901234567894", 3, 120, 12))
		_, decoded, _, err := loadSharedImage(path)
		if err != nil {
			t.Fatal(err)
		}
		res, err := scanner.Scan(ctx, decoded, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(res) != 1 || res[0].IsURL || res[0].Format != "EAN-13" || res[0].Text != "4901234567894" {
			t.Fatalf("unexpected EAN-13 sample result: %+v", res)
		}
		if got := formatBarcodeEagleCommentLine(res[0]); got != `[EAN-13]読み取り結果："4901234567894"` {
			t.Fatalf("formatted comment = %q", got)
		}
	})
}

type slowMockScanner struct {
	delay time.Duration
	url   string
}

func (s *slowMockScanner) Scan(ctx context.Context, img image.Image, cfg BarcodeScanConfig) ([]BarcodeDetection, error) {
	select {
	case <-time.After(s.delay):
		return []BarcodeDetection{{Format: "QR Code", Text: s.url}}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestPopulateRecordBarcodesQueueWaitDoesNotConsumeExecTimeout(t *testing.T) {
	oldTimeout := barcodeScanTimeout
	barcodeScanTimeout = 120 * time.Millisecond
	t.Cleanup(func() { barcodeScanTimeout = oldTimeout })

	scanner := &slowMockScanner{
		delay: 60 * time.Millisecond,
		url:   "https://example.com/burst-ok",
	}
	cfg := defaultBarcodeScanConfig()
	img := image.NewGray(image.Rect(0, 0, 16, 16))

	// Launch far more concurrent jobs than worker slots so later jobs wait > barcodeScanTimeout
	// in the queue before executing. None of them may time out.
	const totalJobs = 12
	records := make([]PhotoRecord, totalJobs)
	errs := make([]error, totalJobs)
	var wg sync.WaitGroup
	for i := 0; i < totalJobs; i++ {
		records[i] = PhotoRecord{SourcePath: "burst.png", decodedImage: img}
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = populateRecordBarcodes(&records[idx], cfg, scanner)
		}(i)
	}
	wg.Wait()

	for i := 0; i < totalJobs; i++ {
		if errs[i] != nil {
			t.Fatalf("job %d failed (queue wait leaked into timeout): %v", i, errs[i])
		}
		if len(records[i].Barcodes) != 1 || records[i].Barcodes[0].Text != "https://example.com/burst-ok" {
			t.Fatalf("job %d unexpected barcodes: %+v", i, records[i].Barcodes)
		}
	}
}

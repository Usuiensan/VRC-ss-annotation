package zxingwasm

import (
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	xdraw "golang.org/x/image/draw"
)

//go:embed zxing_reader.wasm
var embeddedWASM []byte

// highResDownscaleMaxDim is the max dimension used for PDF417/MicroPDF417/DataMatrix
// in zxing_reader.wasm. At 4K and even 1920px on some dense screenshots, zxing-cpp's
// PDF417 decoder corrupts WASM heap memory (zeroing response JSON bytes) and DataMatrix
// takes 12s+. At <= 1280px both complete cleanly in ~0.2-1.8s.
const highResDownscaleMaxDim = 1280

// Per-pass timeout caps for secondary passes when combined with primary formats.
// zxing-cpp's rMQR / MicroQR decoders can stall (>30s) or trap on high-contrast
// dense text / comic panels that also contain standard QR codes; isolating them
// into a bounded secondary pass ensures standard QR/1D results are never lost.
const (
	secondaryRMQRPassTimeout      = 6 * time.Second
	secondaryDownscalePassTimeout = 8 * time.Second
)

const (
	primaryMatrixFormats  = "QRCodeModel1,QRCodeModel2,Aztec,MaxiCode"
	primaryAllFormats     = primaryMatrixFormats + ",AllLinear"
	secondaryRMQRFormats  = "RMQRCode,MicroQRCode"
	secondaryHeavyFormats = "DataMatrix,PDF417,MicroPDF417"
)

// DecodeOptions controls barcode decoding behavior in zxing-cpp.
type DecodeOptions struct {
	// Formats is a comma-separated list of ZXing format names (e.g. "QRCode,RMQRCode,EAN-13", "AllMatrix").
	// Empty string means all supported formats.
	Formats string

	TryHarder          bool
	TryRotate          bool
	TryInvert          bool
	TryDownscale       bool
	DownscaleThreshold int
	DownscaleFactor    int
	MinLineCount       int
	MaxSymbols         int
}

// BarcodeResult holds a single decoded barcode from zxing-cpp.
type BarcodeResult struct {
	Format string   `json:"format"`
	Text   string   `json:"text"`
	Points [][2]int `json:"points,omitempty"`
}

type wasmDecodeResponse struct {
	OK      bool            `json:"ok"`
	Error   string          `json:"error,omitempty"`
	Results []BarcodeResult `json:"results,omitempty"`
}

// Reader wraps a wazero-compiled zxing-cpp WebAssembly module.
// Compilation is cached once per Reader, while each decode instantiates an isolated
// module instance so memory growth, corruption, or context cancellation in one image
// can never affect other concurrent or subsequent scans.
type Reader struct {
	initMu   sync.Mutex
	runtime  wazero.Runtime
	compiled wazero.CompiledModule

	semOnce sync.Once
	sem     chan struct{}
}

// NewReader creates a lazily-initialized Reader backed by the embedded zxing-cpp WASM binary.
func NewReader() *Reader {
	return &Reader{}
}

func defaultReaderConcurrency() int {
	n := runtime.NumCPU() / 2
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
}

func (r *Reader) acquireSlot(ctx context.Context) error {
	r.semOnce.Do(func() {
		r.sem = make(chan struct{}, defaultReaderConcurrency())
	})
	select {
	case r.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Reader) releaseSlot() {
	<-r.sem
}

func (r *Reader) ensureCompiled() (wazero.Runtime, wazero.CompiledModule, error) {
	r.initMu.Lock()
	defer r.initMu.Unlock()

	if r.runtime != nil && r.compiled != nil {
		return r.runtime, r.compiled, nil
	}
	_ = r.closeLocked()

	if len(embeddedWASM) == 0 {
		return nil, nil, errors.New("embedded zxing_reader.wasm is empty")
	}

	// Always initialize the shared runtime and compiled module with a background context
	// so that an individual caller's timeout or cancellation never tears down shared state.
	bg := context.Background()
	cfg := wazero.NewRuntimeConfig().
		WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
		WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(bg, cfg)

	if _, err := wasi_snapshot_preview1.Instantiate(bg, rt); err != nil {
		_ = rt.Close(bg)
		return nil, nil, fmt.Errorf("wasi instantiate failed: %w", err)
	}

	if _, err := rt.NewHostModuleBuilder("env").
		NewFunctionBuilder().
		WithFunc(func(uint32) {}).
		Export("emscripten_notify_memory_growth").
		Instantiate(bg); err != nil {
		_ = rt.Close(bg)
		return nil, nil, fmt.Errorf("env host module instantiate failed: %w", err)
	}

	compiled, err := rt.CompileModule(bg, embeddedWASM)
	if err != nil {
		_ = rt.Close(bg)
		return nil, nil, fmt.Errorf("wasm compile failed: %w", err)
	}

	r.runtime = rt
	r.compiled = compiled
	return rt, compiled, nil
}

func (r *Reader) closeLocked() error {
	var firstErr error
	bg := context.Background()
	if r.compiled != nil {
		if err := r.compiled.Close(bg); err != nil && firstErr == nil {
			firstErr = err
		}
		r.compiled = nil
	}
	if r.runtime != nil {
		if err := r.runtime.Close(bg); err != nil && firstErr == nil {
			firstErr = err
		}
		r.runtime = nil
	}
	return firstErr
}

// Close releases all WASM runtime resources. It is idempotent.
func (r *Reader) Close() error {
	r.initMu.Lock()
	defer r.initMu.Unlock()
	return r.closeLocked()
}

// DecodeImage converts img to luminance pixels and decodes all barcodes found in it.
func (r *Reader) DecodeImage(ctx context.Context, img image.Image, opts DecodeOptions) ([]BarcodeResult, error) {
	if img == nil {
		return nil, errors.New("nil image")
	}
	lum, w, h := imageToLuminance(img)
	if w <= 0 || h <= 0 || len(lum) == 0 {
		return nil, fmt.Errorf("invalid image dimensions: %dx%d", w, h)
	}
	return r.DecodeLuminance(ctx, lum, w, h, opts)
}

// DecodeLuminance decodes all barcodes from tightly packed 8-bit grayscale pixel data.
func (r *Reader) DecodeLuminance(ctx context.Context, lum []byte, width, height int, opts DecodeOptions) ([]BarcodeResult, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid dimensions: %dx%d", width, height)
	}
	if width > (1<<30)/height {
		return nil, fmt.Errorf("image dimensions overflow: %dx%d", width, height)
	}
	expected := width * height
	if len(lum) < expected {
		return nil, fmt.Errorf("luminance buffer too short: got %d, want %d", len(lum), expected)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	if err := r.acquireSlot(ctx); err != nil {
		return nil, err
	}
	defer r.releaseSlot()

	rt, compiled, err := r.ensureCompiled()
	if err != nil {
		return nil, err
	}

	plan := partitionDecodeFormats(opts.Formats)
	activePasses := 0
	if plan.primary != "" {
		activePasses++
	}
	if plan.rmqr != "" {
		activePasses++
	}
	if plan.heavy != "" {
		activePasses++
	}

	if activePasses <= 1 {
		if plan.heavy != "" && (width > highResDownscaleMaxDim || height > highResDownscaleMaxDim) {
			return runDownscaledPass(ctx, rt, compiled, lum[:expected], width, height, highResDownscaleMaxDim, opts)
		}
		return decodeLuminanceOnce(ctx, rt, compiled, lum[:expected], width, height, opts)
	}

	var combined []BarcodeResult
	primarySucceeded := false

	// Pass 1: Primary fast & reliable formats (QR Code, Aztec, MaxiCode, 1D) at full resolution.
	if plan.primary != "" {
		pOpts := opts
		pOpts.Formats = plan.primary
		res, err := decodeLuminanceOnce(ctx, rt, compiled, lum[:expected], width, height, pOpts)
		if err != nil {
			return nil, err
		}
		primarySucceeded = true
		combined = append(combined, res...)
	}

	// Pass 2: rMQR / MicroQR in an isolated module with a bounded timeout so dense text
	// or standard QR images that stall zxing-cpp's rMQR finder never discard Pass 1 results.
	if plan.rmqr != "" && ctx.Err() == nil {
		rCtx, cancel := context.WithTimeout(ctx, secondaryRMQRPassTimeout)
		rOpts := opts
		rOpts.Formats = plan.rmqr
		res, err := decodeLuminanceOnce(rCtx, rt, compiled, lum[:expected], width, height, rOpts)
		cancel()
		if err != nil {
			if !primarySucceeded && plan.heavy == "" {
				return nil, err
			}
		} else {
			combined = append(combined, res...)
		}
	}

	// Pass 3: DataMatrix / PDF417 / MicroPDF417 at <= 1280px in an isolated module so
	// high-res WASM heap corruption and extreme DataMatrix latency cannot break scanning.
	if plan.heavy != "" && ctx.Err() == nil {
		hCtx, cancel := context.WithTimeout(ctx, secondaryDownscalePassTimeout)
		hOpts := opts
		hOpts.Formats = plan.heavy
		var (
			res []BarcodeResult
			err error
		)
		if width > highResDownscaleMaxDim || height > highResDownscaleMaxDim {
			res, err = runDownscaledPass(hCtx, rt, compiled, lum[:expected], width, height, highResDownscaleMaxDim, hOpts)
		} else {
			res, err = decodeLuminanceOnce(hCtx, rt, compiled, lum[:expected], width, height, hOpts)
		}
		cancel()
		if err != nil {
			if !primarySucceeded && len(combined) == 0 {
				return nil, err
			}
		} else {
			combined = append(combined, res...)
		}
	}

	return mergeBarcodeResults(combined, opts.MaxSymbols), nil
}

func runDownscaledPass(
	ctx context.Context,
	rt wazero.Runtime,
	compiled wazero.CompiledModule,
	lum []byte,
	width, height, maxDim int,
	opts DecodeOptions,
) ([]BarcodeResult, error) {
	dlum, dw, dh := downscaleLuminance(lum, width, height, maxDim)
	res, err := decodeLuminanceOnce(ctx, rt, compiled, dlum, dw, dh, opts)
	if err != nil {
		return nil, err
	}
	for i := range res {
		for j := range res[i].Points {
			res[i].Points[j][0] = res[i].Points[j][0] * width / dw
			res[i].Points[j][1] = res[i].Points[j][1] * height / dh
		}
	}
	return res, nil
}

func decodeLuminanceOnce(
	ctx context.Context,
	rt wazero.Runtime,
	compiled wazero.CompiledModule,
	lum []byte,
	width, height int,
	opts DecodeOptions,
) ([]BarcodeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Instantiate a fresh anonymous module per call (~1-3ms) so each scan has clean
	// linear memory and independent lifecycle/cancellation.
	mod, err := rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithStartFunctions().WithName(""))
	if err != nil {
		return nil, fmt.Errorf("wasm instantiate failed: %w", err)
	}
	defer func() {
		_ = mod.Close(context.Background())
	}()

	fnMalloc := mod.ExportedFunction("zxing_malloc")
	fnFree := mod.ExportedFunction("zxing_free")
	fnRead := mod.ExportedFunction("zxing_read_barcodes_lum")
	if fnMalloc == nil || fnFree == nil || fnRead == nil {
		return nil, errors.New("required exports missing from zxing_reader.wasm")
	}

	mem := mod.Memory()
	if mem == nil {
		return nil, errors.New("wasm module has no exported memory")
	}

	alloc := func(size uint64) (uint32, error) {
		res, err := fnMalloc.Call(ctx, size)
		if err != nil {
			return 0, fmt.Errorf("wasm malloc(%d) failed: %w", size, err)
		}
		ptr := uint32(res[0])
		if ptr == 0 {
			return 0, fmt.Errorf("wasm malloc(%d) returned null", size)
		}
		return ptr, nil
	}

	expected := width * height
	pixelPtr, err := alloc(uint64(expected))
	if err != nil {
		return nil, err
	}
	if !mem.Write(pixelPtr, lum[:expected]) {
		return nil, errors.New("failed to write pixels into wasm memory")
	}

	var formatsPtr uint32
	if opts.Formats != "" {
		fBytes := append([]byte(opts.Formats), 0)
		formatsPtr, err = alloc(uint64(len(fBytes)))
		if err != nil {
			return nil, err
		}
		if !mem.Write(formatsPtr, fBytes) {
			return nil, errors.New("failed to write formats string into wasm memory")
		}
	}

	outLenPtr, err := alloc(4)
	if err != nil {
		return nil, err
	}

	res, err := fnRead.Call(
		ctx,
		uint64(pixelPtr),
		uint64(width),
		uint64(height),
		uint64(formatsPtr),
		boolToU64(opts.TryHarder),
		boolToU64(opts.TryRotate),
		boolToU64(opts.TryInvert),
		boolToU64(opts.TryDownscale),
		uint64(maxInt(opts.DownscaleThreshold, 0)),
		uint64(maxInt(opts.DownscaleFactor, 0)),
		uint64(maxInt(opts.MinLineCount, 0)),
		uint64(maxInt(opts.MaxSymbols, 0)),
		uint64(outLenPtr),
	)
	if err != nil {
		return nil, fmt.Errorf("wasm zxing_read_barcodes_lum failed: %w", err)
	}

	resPtr := uint32(res[0])
	if resPtr == 0 {
		return nil, errors.New("wasm zxing_read_barcodes_lum returned null")
	}

	lenBytes, ok := mem.Read(outLenPtr, 4)
	if !ok {
		return nil, errors.New("failed to read result length from wasm memory")
	}
	outLen := binary.LittleEndian.Uint32(lenBytes)
	jsonBytes, ok := mem.Read(resPtr, outLen)
	if !ok {
		return nil, fmt.Errorf("failed to read %d result bytes from wasm memory", outLen)
	}

	var decoded wasmDecodeResponse
	if err := json.Unmarshal(jsonBytes, &decoded); err != nil {
		return nil, fmt.Errorf("failed to parse wasm response JSON: %w", err)
	}
	if !decoded.OK {
		return nil, fmt.Errorf("zxing decode error: %s", decoded.Error)
	}
	if decoded.Results == nil {
		return []BarcodeResult{}, nil
	}
	return decoded.Results, nil
}

func normalizeFormatKey(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch r {
		case ' ', '-', '_', '/':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

type decodeFormatPlan struct {
	primary string // Fast & reliable at full resolution: QR, Aztec, MaxiCode, 1D
	rmqr    string // Isolated bounded pass: rMQR, MicroQR
	heavy   string // Isolated <=1280px pass: DataMatrix, PDF417, MicroPDF417
}

func partitionDecodeFormats(raw string) decodeFormatPlan {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return decodeFormatPlan{
			primary: primaryAllFormats,
			rmqr:    secondaryRMQRFormats,
			heavy:   secondaryHeavyFormats,
		}
	}

	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == ',' || r == '|'
	})
	var primaryList, rmqrList, heavyList []string
	seenPrimary := make(map[string]struct{})
	seenRMQR := make(map[string]struct{})
	seenHeavy := make(map[string]struct{})

	addUnique := func(dst *[]string, seen map[string]struct{}, tok string) {
		k := normalizeFormatKey(tok)
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			*dst = append(*dst, tok)
		}
	}

	for _, part := range parts {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		switch normalizeFormatKey(tok) {
		case "all", "any", "allreadable":
			return decodeFormatPlan{
				primary: primaryAllFormats,
				rmqr:    secondaryRMQRFormats,
				heavy:   secondaryHeavyFormats,
			}
		case "allmatrix", "matrix", "matrixcodes", "2d":
			for _, f := range strings.Split(primaryMatrixFormats, ",") {
				addUnique(&primaryList, seenPrimary, f)
			}
			for _, f := range strings.Split(secondaryRMQRFormats, ",") {
				addUnique(&rmqrList, seenRMQR, f)
			}
			for _, f := range strings.Split(secondaryHeavyFormats, ",") {
				addUnique(&heavyList, seenHeavy, f)
			}
		case "rmqr", "rmqrcode", "microqr", "microqrcode":
			addUnique(&rmqrList, seenRMQR, tok)
		case "datamatrix", "pdf417", "micropdf417", "compactpdf417":
			addUnique(&heavyList, seenHeavy, tok)
		default:
			addUnique(&primaryList, seenPrimary, tok)
		}
	}

	return decodeFormatPlan{
		primary: strings.Join(primaryList, ","),
		rmqr:    strings.Join(rmqrList, ","),
		heavy:   strings.Join(heavyList, ","),
	}
}

func downscaleLuminance(lum []byte, w, h, maxDim int) ([]byte, int, int) {
	if w <= maxDim && h <= maxDim {
		return lum, w, h
	}
	var nw, nh int
	if w >= h {
		nw = maxDim
		nh = h * maxDim / w
	} else {
		nh = maxDim
		nw = w * maxDim / h
	}
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	src := &image.Gray{Pix: lum, Stride: w, Rect: image.Rect(0, 0, w, h)}
	dst := image.NewGray(image.Rect(0, 0, nw, nh))
	xdraw.BiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	return dst.Pix, nw, nh
}

func mergeBarcodeResults(results []BarcodeResult, maxSymbols int) []BarcodeResult {
	if len(results) == 0 {
		return []BarcodeResult{}
	}
	type key struct {
		format string
		text   string
	}
	seen := make(map[key]struct{}, len(results))
	out := make([]BarcodeResult, 0, len(results))
	for _, r := range results {
		k := key{format: normalizeFormatKey(r.Format), text: r.Text}
		if _, exists := seen[k]; exists {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, r)
		if maxSymbols > 0 && len(out) >= maxSymbols {
			break
		}
	}
	return out
}

func boolToU64(v bool) uint64 {
	if v {
		return 1
	}
	return 0
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func imageToLuminance(img image.Image) ([]byte, int, int) {
	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, 0, 0
	}
	lum := make([]byte, w*h)

	switch src := img.(type) {
	case *image.Gray:
		for y := 0; y < h; y++ {
			off := src.PixOffset(bounds.Min.X, bounds.Min.Y+y)
			copy(lum[y*w:(y+1)*w], src.Pix[off:off+w])
		}
	case *image.YCbCr:
		for y := 0; y < h; y++ {
			off := src.YOffset(bounds.Min.X, bounds.Min.Y+y)
			copy(lum[y*w:(y+1)*w], src.Y[off:off+w])
		}
	case *image.RGBA:
		for y := 0; y < h; y++ {
			rowOff := src.PixOffset(bounds.Min.X, bounds.Min.Y+y)
			dstOff := y * w
			for x := 0; x < w; x++ {
				p := rowOff + x*4
				r := uint32(src.Pix[p])
				g := uint32(src.Pix[p+1])
				b := uint32(src.Pix[p+2])
				lum[dstOff+x] = uint8((299*r + 587*g + 114*b + 500) / 1000)
			}
		}
	case *image.NRGBA:
		for y := 0; y < h; y++ {
			rowOff := src.PixOffset(bounds.Min.X, bounds.Min.Y+y)
			dstOff := y * w
			for x := 0; x < w; x++ {
				p := rowOff + x*4
				r := uint32(src.Pix[p])
				g := uint32(src.Pix[p+1])
				b := uint32(src.Pix[p+2])
				lum[dstOff+x] = uint8((299*r + 587*g + 114*b + 500) / 1000)
			}
		}
	default:
		for y := 0; y < h; y++ {
			dstOff := y * w
			sy := bounds.Min.Y + y
			for x := 0; x < w; x++ {
				r, g, b, _ := img.At(bounds.Min.X+x, sy).RGBA()
				lum[dstOff+x] = uint8((299*(r>>8) + 587*(g>>8) + 114*(b>>8) + 500) / 1000)
			}
		}
	}
	return lum, w, h
}

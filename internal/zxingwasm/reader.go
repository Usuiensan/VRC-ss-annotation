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

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	xdraw "golang.org/x/image/draw"
)

//go:embed zxing_reader.wasm
var embeddedWASM []byte

// highResSafeMaxDim is the maximum dimension (width or height) at which
// PDF417 and DataMatrix decoders in zxing_reader.wasm run reliably and quickly.
// At 4K (3840x2160), zxing-cpp's PDF417 decoder overflows/corrupts WASM heap memory
// and DataMatrix takes 12s+, whereas at <= 1920px both run cleanly without corruption.
// QR/rMQR/MicroQR/Aztec/MaxiCode/1D barcodes continue to be scanned at full resolution
// so small codes in 4K screenshots remain detectable.
const highResSafeMaxDim = 1920

const (
	highResFullMatrixFormats = "QRCodeModel1,QRCodeModel2,RMQRCode,MicroQRCode,Aztec,MaxiCode"
	highResFullAllFormats    = highResFullMatrixFormats + ",AllLinear"
	highResDownscaleFormats  = "DataMatrix,PDF417,MicroPDF417"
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

	if width <= highResSafeMaxDim && height <= highResSafeMaxDim {
		return decodeLuminanceOnce(ctx, rt, compiled, lum[:expected], width, height, opts)
	}

	fullFormats, downFormats, split := splitHighResFormats(opts.Formats)
	if !split {
		return decodeLuminanceOnce(ctx, rt, compiled, lum[:expected], width, height, opts)
	}

	var combined []BarcodeResult
	if fullFormats != "" {
		fullOpts := opts
		fullOpts.Formats = fullFormats
		res, err := decodeLuminanceOnce(ctx, rt, compiled, lum[:expected], width, height, fullOpts)
		if err != nil {
			return nil, err
		}
		combined = append(combined, res...)
	}

	if downFormats != "" {
		if ctx.Err() != nil {
			if len(combined) > 0 {
				return mergeBarcodeResults(combined, opts.MaxSymbols), nil
			}
			return nil, ctx.Err()
		}
		dlum, dw, dh := downscaleLuminance(lum[:expected], width, height, highResSafeMaxDim)
		downOpts := opts
		downOpts.Formats = downFormats
		res, err := decodeLuminanceOnce(ctx, rt, compiled, dlum, dw, dh, downOpts)
		if err != nil {
			// If full-resolution pass already succeeded (e.g. detected QR/rMQR),
			// don't discard those results if the secondary downscaled pass hits a deadline.
			if len(combined) > 0 {
				return mergeBarcodeResults(combined, opts.MaxSymbols), nil
			}
			return nil, err
		}
		for i := range res {
			for j := range res[i].Points {
				res[i].Points[j][0] = res[i].Points[j][0] * width / dw
				res[i].Points[j][1] = res[i].Points[j][1] * height / dh
			}
		}
		combined = append(combined, res...)
	}

	return mergeBarcodeResults(combined, opts.MaxSymbols), nil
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

// splitHighResFormats partitions a ZXing formats string into formats safe/fast at full
// 4K resolution and formats (PDF417, MicroPDF417, DataMatrix) that should run on a
// downscaled image to avoid WASM heap corruption and extreme slowdown.
func splitHighResFormats(raw string) (fullFormats, downFormats string, split bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return highResFullAllFormats, highResDownscaleFormats, true
	}

	parts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == ',' || r == '|'
	})
	var fullList []string
	var downList []string
	seenFull := make(map[string]struct{})
	seenDown := make(map[string]struct{})
	addFull := func(tok string) {
		k := normalizeFormatKey(tok)
		if _, ok := seenFull[k]; !ok {
			seenFull[k] = struct{}{}
			fullList = append(fullList, tok)
		}
	}
	addDown := func(tok string) {
		k := normalizeFormatKey(tok)
		if _, ok := seenDown[k]; !ok {
			seenDown[k] = struct{}{}
			downList = append(downList, tok)
		}
	}

	for _, part := range parts {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		switch normalizeFormatKey(tok) {
		case "all", "any", "allreadable":
			return highResFullAllFormats, highResDownscaleFormats, true
		case "allmatrix", "matrix", "matrixcodes", "2d":
			for _, f := range strings.Split(highResFullMatrixFormats, ",") {
				addFull(f)
			}
			for _, d := range strings.Split(highResDownscaleFormats, ",") {
				addDown(d)
			}
		case "datamatrix", "pdf417", "micropdf417", "compactpdf417":
			addDown(tok)
		default:
			addFull(tok)
		}
	}

	if len(downList) == 0 {
		return trimmed, "", false
	}
	return strings.Join(fullList, ","), strings.Join(downList, ","), true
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

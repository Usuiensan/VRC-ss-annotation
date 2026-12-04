package zxingwasm

import (
	"context"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:embed zxing_reader.wasm
var embeddedWASM []byte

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

// Reader wraps a wazero-hosted zxing-cpp WebAssembly module.
// It is safe for concurrent use; calls are serialized internally.
type Reader struct {
	mu       sync.Mutex
	runtime  wazero.Runtime
	compiled wazero.CompiledModule
	module   api.Module

	fnMalloc api.Function
	fnFree   api.Function
	fnRead   api.Function
}

// NewReader creates a lazily-initialized Reader backed by the embedded zxing-cpp WASM binary.
func NewReader() *Reader {
	return &Reader{}
}

func (r *Reader) ensureInitializedLocked(ctx context.Context) error {
	if r.module != nil && !r.module.IsClosed() {
		return nil
	}
	r.closeLocked()

	if len(embeddedWASM) == 0 {
		return errors.New("embedded zxing_reader.wasm is empty")
	}

	cfg := wazero.NewRuntimeConfig().
		WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExceptionHandling).
		WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)

	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		_ = rt.Close(context.Background())
		return fmt.Errorf("wasi instantiate failed: %w", err)
	}

	if _, err := rt.NewHostModuleBuilder("env").
		NewFunctionBuilder().
		WithFunc(func(uint32) {}).
		Export("emscripten_notify_memory_growth").
		Instantiate(ctx); err != nil {
		_ = rt.Close(context.Background())
		return fmt.Errorf("env host module instantiate failed: %w", err)
	}

	compiled, err := rt.CompileModule(ctx, embeddedWASM)
	if err != nil {
		_ = rt.Close(context.Background())
		return fmt.Errorf("wasm compile failed: %w", err)
	}

	mod, err := rt.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithStartFunctions())
	if err != nil {
		_ = compiled.Close(context.Background())
		_ = rt.Close(context.Background())
		return fmt.Errorf("wasm instantiate failed: %w", err)
	}

	fnMalloc := mod.ExportedFunction("zxing_malloc")
	fnFree := mod.ExportedFunction("zxing_free")
	fnRead := mod.ExportedFunction("zxing_read_barcodes_lum")
	if fnMalloc == nil || fnFree == nil || fnRead == nil {
		_ = mod.Close(context.Background())
		_ = compiled.Close(context.Background())
		_ = rt.Close(context.Background())
		return errors.New("required exports missing from zxing_reader.wasm")
	}

	r.runtime = rt
	r.compiled = compiled
	r.module = mod
	r.fnMalloc = fnMalloc
	r.fnFree = fnFree
	r.fnRead = fnRead
	return nil
}

func (r *Reader) closeLocked() error {
	var firstErr error
	if r.compiled != nil {
		if err := r.compiled.Close(context.Background()); err != nil && firstErr == nil {
			firstErr = err
		}
		r.compiled = nil
	}
	if r.runtime != nil {
		if err := r.runtime.Close(context.Background()); err != nil && firstErr == nil {
			firstErr = err
		}
		r.runtime = nil
	}
	r.module = nil
	r.fnMalloc = nil
	r.fnFree = nil
	r.fnRead = nil
	return firstErr
}

// Close releases all WASM runtime resources. It is idempotent.
func (r *Reader) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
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

	r.mu.Lock()
	defer r.mu.Unlock()

	if err := r.ensureInitializedLocked(ctx); err != nil {
		return nil, err
	}

	mem := r.module.Memory()
	if mem == nil {
		return nil, errors.New("wasm module has no exported memory")
	}

	alloc := func(size uint64) (uint32, error) {
		res, err := r.fnMalloc.Call(ctx, size)
		if err != nil {
			if ctx.Err() != nil {
				r.closeLocked()
			}
			return 0, fmt.Errorf("wasm malloc(%d) failed: %w", size, err)
		}
		ptr := uint32(res[0])
		if ptr == 0 {
			return 0, fmt.Errorf("wasm malloc(%d) returned null", size)
		}
		return ptr, nil
	}
	free := func(ptr uint32) {
		if ptr != 0 && r.module != nil && !r.module.IsClosed() {
			_, _ = r.fnFree.Call(context.Background(), uint64(ptr))
		}
	}

	pixelPtr, err := alloc(uint64(expected))
	if err != nil {
		return nil, err
	}
	defer free(pixelPtr)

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
		defer free(formatsPtr)
		if !mem.Write(formatsPtr, fBytes) {
			return nil, errors.New("failed to write formats string into wasm memory")
		}
	}

	outLenPtr, err := alloc(4)
	if err != nil {
		return nil, err
	}
	defer free(outLenPtr)

	res, err := r.fnRead.Call(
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
		if ctx.Err() != nil {
			r.closeLocked()
		}
		return nil, fmt.Errorf("wasm zxing_read_barcodes_lum failed: %w", err)
	}

	resPtr := uint32(res[0])
	if resPtr == 0 {
		return nil, errors.New("wasm zxing_read_barcodes_lum returned null")
	}
	defer free(resPtr)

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

package zxingwasm

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shogo82148/qrcode"
	"github.com/shogo82148/qrcode/rmqr"
	xdraw "golang.org/x/image/draw"
)

func scaleNearest(src image.Image, factor int) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx()*factor, b.Dy()*factor))
	xdraw.NearestNeighbor.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	return dst
}

func padWhite(src image.Image, pad int) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx()+pad*2, b.Dy()+pad*2))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, image.Rect(pad, pad, pad+b.Dx(), pad+b.Dy()), src, b.Min, draw.Src)
	return dst
}

func invertRGBA(src image.Image) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			r, g, bl, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			dst.SetRGBA(x, y, color.RGBA{
				R: 255 - uint8(r>>8),
				G: 255 - uint8(g>>8),
				B: 255 - uint8(bl>>8),
				A: 255,
			})
		}
	}
	return dst
}

// generateEAN13Image renders a valid 13-digit EAN-13 barcode image.
func generateEAN13Image(t *testing.T, digits string, moduleWidth, barHeight, quietZone int) *image.RGBA {
	t.Helper()
	if len(digits) != 13 {
		t.Fatalf("EAN-13 requires 13 digits, got %q", digits)
	}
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

	first := int(digits[0] - '0')
	pattern := parity[first]

	var bits strings.Builder
	bits.WriteString("101")
	for i := 0; i < 6; i++ {
		d := int(digits[i+1] - '0')
		if pattern[i] == 'L' {
			bits.WriteString(lCodes[d])
		} else {
			bits.WriteString(gCodes[d])
		}
	}
	bits.WriteString("01010")
	for i := 7; i < 13; i++ {
		d := int(digits[i] - '0')
		bits.WriteString(rCodes[d])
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

func TestReaderDecodeQR_RMQR_EAN13(t *testing.T) {
	reader := NewReader()
	defer reader.Close()
	ctx := context.Background()

	defaultOpts := DecodeOptions{
		TryHarder:    true,
		TryRotate:    true,
		TryInvert:    true,
		TryDownscale: true,
		MinLineCount: 3,
	}

	t.Run("QRCode", func(t *testing.T) {
		qrImg, err := qrcode.Encode([]byte("https://vrchat.com/home/world/wrld_test"), qrcode.WithModuleSize(4), qrcode.WithQuietZone(4))
		if err != nil {
			t.Fatal(err)
		}
		results, err := reader.DecodeImage(ctx, qrImg, defaultOpts)
		if err != nil {
			t.Fatalf("DecodeImage failed: %v", err)
		}
		if len(results) != 1 {
			t.Fatalf("expected 1 result, got %d: %+v", len(results), results)
		}
		if results[0].Text != "https://vrchat.com/home/world/wrld_test" {
			t.Fatalf("text = %q", results[0].Text)
		}
		if !strings.Contains(strings.ToLower(results[0].Format), "qr") {
			t.Fatalf("unexpected format: %q", results[0].Format)
		}
	})

	t.Run("rMQR", func(t *testing.T) {
		rmqrImg, err := rmqr.Encode([]byte("abc"), rmqr.WithLevel(rmqr.LevelM), rmqr.WithPriority(rmqr.PriorityHeight))
		if err != nil {
			t.Fatal(err)
		}
		scaled := padWhite(scaleNearest(rmqrImg, 4), 20)
		results, err := reader.DecodeImage(ctx, scaled, defaultOpts)
		if err != nil {
			t.Fatalf("DecodeImage failed: %v", err)
		}
		if len(results) != 1 {
			t.Fatalf("expected 1 result, got %d: %+v", len(results), results)
		}
		if results[0].Text != "abc" {
			t.Fatalf("text = %q, want %q", results[0].Text, "abc")
		}
		if !strings.Contains(strings.ToLower(results[0].Format), "rmqr") {
			t.Fatalf("expected rMQR format, got %q", results[0].Format)
		}
	})

	t.Run("EAN13", func(t *testing.T) {
		eanImg := generateEAN13Image(t, "4901234567894", 3, 120, 12)
		results, err := reader.DecodeImage(ctx, eanImg, defaultOpts)
		if err != nil {
			t.Fatalf("DecodeImage failed: %v", err)
		}
		if len(results) != 1 {
			t.Fatalf("expected 1 result, got %d: %+v", len(results), results)
		}
		if results[0].Text != "4901234567894" {
			t.Fatalf("text = %q, want %q", results[0].Text, "4901234567894")
		}
		if results[0].Format != "EAN-13" {
			t.Fatalf("format = %q, want EAN-13", results[0].Format)
		}
	})

	t.Run("InvertedRMQR", func(t *testing.T) {
		rmqrImg, err := rmqr.Encode([]byte("inverted-test"), rmqr.WithLevel(rmqr.LevelM))
		if err != nil {
			t.Fatal(err)
		}
		inv := invertRGBA(padWhite(scaleNearest(rmqrImg, 4), 20))
		results, err := reader.DecodeImage(ctx, inv, defaultOpts)
		if err != nil {
			t.Fatalf("DecodeImage failed: %v", err)
		}
		if len(results) != 1 || results[0].Text != "inverted-test" {
			t.Fatalf("unexpected inverted result: %+v", results)
		}
	})

	t.Run("MultiAndFormatFilter", func(t *testing.T) {
		qrImg, err := qrcode.Encode([]byte("https://example.com/qr"), qrcode.WithModuleSize(4), qrcode.WithQuietZone(4))
		if err != nil {
			t.Fatal(err)
		}
		rmqrImg, err := rmqr.Encode([]byte("rmqr-payload"), rmqr.WithLevel(rmqr.LevelM))
		if err != nil {
			t.Fatal(err)
		}
		rmqrScaled := padWhite(scaleNearest(rmqrImg, 4), 16)
		eanImg := generateEAN13Image(t, "4901234567894", 3, 100, 10)

		canvas := image.NewRGBA(image.Rect(0, 0, 1200, 600))
		draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
		draw.Draw(canvas, image.Rect(40, 40, 40+qrImg.Bounds().Dx(), 40+qrImg.Bounds().Dy()), qrImg, qrImg.Bounds().Min, draw.Src)
		draw.Draw(canvas, image.Rect(420, 40, 420+rmqrScaled.Bounds().Dx(), 40+rmqrScaled.Bounds().Dy()), rmqrScaled, rmqrScaled.Bounds().Min, draw.Src)
		draw.Draw(canvas, image.Rect(420, 300, 420+eanImg.Bounds().Dx(), 300+eanImg.Bounds().Dy()), eanImg, eanImg.Bounds().Min, draw.Src)

		allResults, err := reader.DecodeImage(ctx, canvas, defaultOpts)
		if err != nil {
			t.Fatalf("DecodeImage(all) failed: %v", err)
		}
		if len(allResults) < 3 {
			t.Fatalf("expected 3 barcodes, got %d: %+v", len(allResults), allResults)
		}

		// Filter to 2D only (AllMatrix): EAN-13 must not be returned.
		only2DOpts := defaultOpts
		only2DOpts.Formats = "AllMatrix"
		res2D, err := reader.DecodeImage(ctx, canvas, only2DOpts)
		if err != nil {
			t.Fatalf("DecodeImage(AllMatrix) failed: %v", err)
		}
		for _, r := range res2D {
			if r.Format == "EAN-13" {
				t.Fatalf("EAN-13 should be excluded by AllMatrix filter: %+v", res2D)
			}
		}
		if len(res2D) != 2 {
			t.Fatalf("expected 2 2D barcodes, got %d: %+v", len(res2D), res2D)
		}
	})

	t.Run("SmallCodeIn4KCanvas", func(t *testing.T) {
		rmqrImg, err := rmqr.Encode([]byte("https://example.com/4k"), rmqr.WithLevel(rmqr.LevelM), rmqr.WithPriority(rmqr.PriorityHeight))
		if err != nil {
			t.Fatal(err)
		}
		small := padWhite(scaleNearest(rmqrImg, 3), 12)
		canvas := image.NewRGBA(image.Rect(0, 0, 3840, 2160))
		draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.RGBA{R: 32, G: 36, B: 44, A: 255}}, image.Point{}, draw.Src)
		x0, y0 := 2800, 1500
		draw.Draw(canvas, image.Rect(x0, y0, x0+small.Bounds().Dx(), y0+small.Bounds().Dy()), small, small.Bounds().Min, draw.Src)

		results, err := reader.DecodeImage(ctx, canvas, defaultOpts)
		if err != nil {
			t.Fatalf("DecodeImage(4K) failed: %v", err)
		}
		if len(results) != 1 || results[0].Text != "https://example.com/4k" {
			t.Fatalf("expected small rMQR in 4K canvas, got %+v", results)
		}
	})

	t.Run("ConcurrentCalls", func(t *testing.T) {
		qrImg, err := qrcode.Encode([]byte("concurrent-ok"), qrcode.WithModuleSize(4), qrcode.WithQuietZone(4))
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res, err := reader.DecodeImage(ctx, qrImg, defaultOpts)
				if err != nil {
					errs <- err
					return
				}
				if len(res) != 1 || res[0].Text != "concurrent-ok" {
					t.Errorf("unexpected concurrent result: %+v", res)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	})
}

func makeDenseStripe4K(w, h int) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		off := y * img.Stride
		bg := byte((y * 180) / h)
		for x := 0; x < w; x++ {
			v := bg
			// Add localized high-contrast repeating textures (similar to rugs/bricks/zippers in 4K screenshots)
			if x >= 400 && x < 1400 && y >= 1200 && y < 1900 {
				if ((x/6)+(y/14))%2 == 0 {
					v = 235
				} else {
					v = 25
				}
			} else if x >= 2200 && x < 3400 && y >= 300 && y < 900 {
				if (x/8)%2 == 0 {
					v = 220
				} else {
					v = 40
				}
			}
			img.Pix[off+x] = v
		}
	}
	return img
}

func TestReaderHighResPDF417AndConcurrentTimeoutIsolation(t *testing.T) {
	reader := NewReader()
	defer reader.Close()

	defaultOpts := DecodeOptions{
		TryHarder:          true,
		TryRotate:          true,
		TryInvert:          true,
		TryDownscale:       true,
		DownscaleThreshold: 500,
		DownscaleFactor:    3,
		MinLineCount:       3,
		MaxSymbols:         16,
	}

	t.Run("HighResDensePatternDoesNotCorruptOrHang", func(t *testing.T) {
		dense := makeDenseStripe4K(3840, 2160)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if _, err := reader.DecodeImage(ctx, dense, defaultOpts); err != nil {
			t.Fatalf("DecodeImage(dense 4K) failed: %v", err)
		}

		// Subsequent QR scan on the same Reader must succeed cleanly.
		qrImg, err := qrcode.Encode([]byte("https://example.com/after-4k"), qrcode.WithModuleSize(6), qrcode.WithQuietZone(4))
		if err != nil {
			t.Fatal(err)
		}
		canvas := image.NewRGBA(image.Rect(0, 0, 3840, 2160))
		draw.Draw(canvas, canvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
		draw.Draw(canvas, image.Rect(1400, 700, 1400+qrImg.Bounds().Dx(), 700+qrImg.Bounds().Dy()), qrImg, qrImg.Bounds().Min, draw.Src)

		ctx2, cancel2 := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel2()
		res, err := reader.DecodeImage(ctx2, canvas, defaultOpts)
		if err != nil {
			t.Fatalf("DecodeImage(4K QR after dense) failed: %v", err)
		}
		if len(res) != 1 || res[0].Text != "https://example.com/after-4k" {
			t.Fatalf("unexpected QR result after dense 4K: %+v", res)
		}
	})

	t.Run("TimedOutCallDoesNotPoisonConcurrentQRCall", func(t *testing.T) {
		dense := makeDenseStripe4K(3840, 2160)
		qrImg, err := qrcode.Encode([]byte("https://example.com/concurrent-qr"), qrcode.WithModuleSize(6), qrcode.WithQuietZone(4))
		if err != nil {
			t.Fatal(err)
		}
		qrCanvas := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
		draw.Draw(qrCanvas, qrCanvas.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
		draw.Draw(qrCanvas, image.Rect(600, 300, 600+qrImg.Bounds().Dx(), 300+qrImg.Bounds().Dy()), qrImg, qrImg.Bounds().Min, draw.Src)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Intentionally short timeout to trigger cancellation mid-scan.
			shortCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			_, _ = reader.DecodeImage(shortCtx, dense, defaultOpts)
		}()

		time.Sleep(10 * time.Millisecond)

		qrCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, qrErr := reader.DecodeImage(qrCtx, qrCanvas, defaultOpts)
		wg.Wait()

		if qrErr != nil {
			t.Fatalf("concurrent QR decode failed while sibling timed out: %v", qrErr)
		}
		if len(res) != 1 || res[0].Text != "https://example.com/concurrent-qr" {
			t.Fatalf("unexpected QR result: %+v", res)
		}
	})
}

func TestPartitionDecodeFormats(t *testing.T) {
	cases := []struct {
		raw  string
		want decodeFormatPlan
	}{
		{"", decodeFormatPlan{primary: primaryAllFormats, rmqr: secondaryRMQRFormats, heavy: secondaryHeavyFormats}},
		{"AllMatrix", decodeFormatPlan{primary: primaryMatrixFormats, rmqr: secondaryRMQRFormats, heavy: secondaryHeavyFormats}},
		{"QRCodeModel1,QRCodeModel2,RMQRCode", decodeFormatPlan{primary: "QRCodeModel1,QRCodeModel2", rmqr: "RMQRCode"}},
		{"AllLinear", decodeFormatPlan{primary: "AllLinear"}},
		{"PDF417", decodeFormatPlan{heavy: "PDF417"}},
		{"DataMatrix,QRCodeModel2", decodeFormatPlan{primary: "QRCodeModel2", heavy: "DataMatrix"}},
	}
	for _, tc := range cases {
		got := partitionDecodeFormats(tc.raw)
		if got != tc.want {
			t.Errorf("partitionDecodeFormats(%q) = %+v; want %+v", tc.raw, got, tc.want)
		}
	}
}

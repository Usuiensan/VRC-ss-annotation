package zxingwasm

import (
	"context"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"sync"
	"testing"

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

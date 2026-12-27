package quality

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readSample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".jpg"))
	if err != nil {
		t.Fatalf("read sample %s: %v", name, err)
	}
	return data
}

func issueCodes(result Result) string {
	codes := make([]string, 0, len(result.Issues))
	for _, issue := range result.Issues {
		codes = append(codes, issue.Code)
	}
	return strings.Join(codes, ",")
}

func TestRealSampleIsOK(t *testing.T) {
	res, err := AnalyzeBytes(readSample(t, "sample_live"))
	if err != nil {
		t.Fatalf("analyze live sample: %v", err)
	}
	if res.Status != "ok" || res.Score != 100 || len(res.Issues) != 0 {
		t.Fatalf("real test-pattern sample should be ok: %+v", res)
	}
	if res.Metrics.Width != 1280 || res.Metrics.Height != 720 {
		t.Fatalf("dimensions wrong: %+v", res.Metrics)
	}
	if res.Metrics.Brightness < 100 || res.Metrics.Brightness > 150 {
		t.Fatalf("brightness out of expected range: %v", res.Metrics.Brightness)
	}
	if res.Metrics.Contrast < 50 || res.Metrics.Sharpness < 500 {
		t.Fatalf("contrast/sharpness unexpectedly low for a crisp frame: %+v", res.Metrics)
	}
	if res.Metrics.ColorCast >= ColorCastThreshold {
		t.Fatalf("colour cast should be small on neutral test pattern: %v", res.Metrics.ColorCast)
	}
}

func TestBlurredSampleIsWarning(t *testing.T) {
	res, err := AnalyzeBytes(readSample(t, "sample_blurred"))
	if err != nil {
		t.Fatalf("analyze blurred: %v", err)
	}
	if res.Status != "warning" || res.Score != 75 {
		t.Fatalf("blurred sample should be warning/75: %+v", res)
	}
	if issueCodes(res) != "blur" || res.Metrics.Sharpness >= BlurSharpness {
		t.Fatalf("blurred sample should only report blur: %s sharp=%v", issueCodes(res), res.Metrics.Sharpness)
	}
}

func TestBlackSampleIsFailed(t *testing.T) {
	res, err := AnalyzeBytes(readSample(t, "sample_black"))
	if err != nil {
		t.Fatalf("analyze black: %v", err)
	}
	if res.Status != "failed" || res.Score != 35 || issueCodes(res) != "black_screen" {
		t.Fatalf("black sample wrong: %+v", res)
	}
	if res.Metrics.Brightness > BlackBrightness {
		t.Fatalf("black sample brightness should be <= %v: %v", BlackBrightness, res.Metrics.Brightness)
	}
}

func TestOccludedSampleIsFailed(t *testing.T) {
	res, err := AnalyzeBytes(readSample(t, "sample_occluded"))
	if err != nil {
		t.Fatalf("analyze occluded: %v", err)
	}
	if res.Status != "failed" || res.Score != 40 || issueCodes(res) != "occlusion" {
		t.Fatalf("occluded sample wrong: %+v", res)
	}
	if res.Metrics.Contrast >= OcclusionContrast || res.Metrics.Sharpness >= OcclusionSharpness {
		t.Fatalf("occluded sample metrics should be below thresholds: %+v", res.Metrics)
	}
}

func TestWhiteoutAndDarkAndCastSamples(t *testing.T) {
	white, err := AnalyzeBytes(readSample(t, "sample_white"))
	if err != nil {
		t.Fatalf("analyze white: %v", err)
	}
	if white.Status != "failed" || issueCodes(white) != "overexposed" {
		t.Fatalf("white sample should be a failed overexposed check (not occlusion): %+v", white)
	}
	if white.Metrics.BrightRatio < BrightRatioLimit {
		t.Fatalf("white sample bright ratio too low: %v", white.Metrics.BrightRatio)
	}

	dark, err := AnalyzeBytes(readSample(t, "sample_dark"))
	if err != nil {
		t.Fatalf("analyze dark: %v", err)
	}
	if dark.Status != "warning" || !strings.Contains(issueCodes(dark), "too_dark") {
		t.Fatalf("dark sample should warn too_dark: %+v", dark)
	}

	cast, err := AnalyzeBytes(readSample(t, "sample_cast"))
	if err != nil {
		t.Fatalf("analyze cast: %v", err)
	}
	if cast.Status != "warning" || !strings.Contains(issueCodes(cast), "color_cast") || cast.Metrics.CastColor != "red" {
		t.Fatalf("cast sample should warn red colour cast: %+v", cast)
	}
	if cast.Metrics.ColorCast < ColorCastThreshold {
		t.Fatalf("cast metric too low: %v", cast.Metrics.ColorCast)
	}
}

func checkerImage(width, height, cell int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if ((x/cell)+(y/cell))%2 == 0 {
				img.SetRGBA(x, y, color.RGBA{10, 10, 10, 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{245, 245, 245, 255})
			}
		}
	}
	return img
}

func TestSyntheticCheckerIsOK(t *testing.T) {
	img := checkerImage(320, 240, 8)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	res, err := AnalyzeBytes(buf.Bytes())
	if err != nil {
		t.Fatalf("analyze checker: %v", err)
	}
	if res.Status != "ok" {
		t.Fatalf("crisp checkerboard should be ok: %+v", res)
	}
	if res.Metrics.Sharpness < BlurSharpness || res.Metrics.Contrast < LowContrast {
		t.Fatalf("checker metrics wrong: %+v", res.Metrics)
	}
}

func TestEvaluateBoundaries(t *testing.T) {
	cases := []struct {
		name      string
		metrics   Metrics
		want      string
		wantCodes []string
	}{
		{"black boundary", Metrics{Brightness: BlackBrightness, Contrast: 40, Sharpness: 200}, "failed", []string{"black_screen"}},
		{"just above black", Metrics{Brightness: BlackBrightness + 1, Contrast: 40, Sharpness: 200}, "warning", []string{"too_dark"}},
		{"whiteout", Metrics{Brightness: 255, Contrast: 5, Sharpness: 0, BrightRatio: 1}, "failed", []string{"overexposed"}},
		{"occlusion", Metrics{Brightness: 128, Contrast: OcclusionContrast - 1, Sharpness: OcclusionSharpness - 1}, "failed", []string{"occlusion"}},
		{"blur", Metrics{Brightness: 128, Contrast: 40, Sharpness: BlurSharpness - 1}, "warning", []string{"blur"}},
		{"low contrast", Metrics{Brightness: 128, Contrast: LowContrast - 1, Sharpness: 100}, "warning", []string{"low_contrast"}},
		{"too dark", Metrics{Brightness: DarkBrightness - 1, Contrast: 40, Sharpness: 100}, "warning", []string{"too_dark"}},
		{"color cast", Metrics{Brightness: 128, Contrast: 40, Sharpness: 100, ColorCast: 60, CastColor: "blue"}, "warning", []string{"color_cast"}},
		{"clean", Metrics{Brightness: 128, Contrast: 40, Sharpness: 100}, "ok", nil},
	}
	for _, c := range cases {
		res := Evaluate(c.metrics)
		if res.Status != c.want {
			t.Fatalf("%s: status=%s want %s (%+v)", c.name, res.Status, c.want, res)
		}
		for _, code := range c.wantCodes {
			if !strings.Contains(issueCodes(res), code) {
				t.Fatalf("%s: missing issue %s in %s", c.name, code, issueCodes(res))
			}
		}
		if c.want == "ok" && len(res.Issues) != 0 {
			t.Fatalf("%s: expected no issues, got %+v", c.name, res.Issues)
		}
	}
	// Score is clamped to 0..100.
	heavy := Evaluate(Metrics{Brightness: 0, Contrast: 0, Sharpness: 0})
	if heavy.Score != 35 {
		t.Fatalf("black score should be 35, got %d", heavy.Score)
	}
	if !strings.Contains(IssueCodes(heavy), "black_screen") {
		t.Fatalf("IssueCodes mismatch: %q", IssueCodes(heavy))
	}
	if IssueCodes(Evaluate(Metrics{Brightness: 128, Contrast: 40, Sharpness: 100})) != "" {
		t.Fatal("clean result should have empty IssueCodes")
	}
}

func TestAnalyzeInvalidInputs(t *testing.T) {
	if _, err := AnalyzeBytes(nil); err == nil {
		t.Fatal("empty bytes should error")
	}
	if _, err := AnalyzeBytes([]byte("definitely not an image")); err == nil {
		t.Fatal("garbage bytes should error")
	}
}

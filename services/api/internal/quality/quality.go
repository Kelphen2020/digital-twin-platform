// Package quality implements P61.0 image-quality diagnostics for camera
// snapshots: blur (Laplacian variance), brightness / over-exposure, contrast,
// colour cast and black-screen / occlusion detection.
//
// The analysis is pure Go (standard image decoders) so it runs without ffmpeg
// on a frame that the caller obtained (live HLS grab or an uploaded sample).
package quality

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"sort"
	"strings"
)

// Thresholds (documented in docs/API_P61.md). They were calibrated on a real
// 1280x720 test-pattern frame and synthetic blurred / dark / covered samples.
const (
	MaxGridWidth = 320

	BlackBrightness    = 15.0 // mean luma <= → black screen
	DarkBrightness     = 55.0 // mean luma <  → too dark
	BrightBrightness   = 228.0
	BrightRatioLimit   = 0.60 // fraction of near-white pixels → over-exposed
	BlurSharpness      = 40.0 // Laplacian variance < → blurred (warning)
	OcclusionContrast  = 10.0 // contrast < 10 and sharpness < 10 (non-black) → occluded
	OcclusionSharpness = 10.0
	LowContrast        = 18.0
	ColorCastThreshold = 45.0 // max pairwise channel mean difference
)

// Issue is one diagnostic finding.
type Issue struct {
	Code     string `json:"code"`
	Severity string `json:"severity"` // warning | failed
	Message  string `json:"message"`
}

// Metrics are the raw measurements used for grading.
type Metrics struct {
	Width        int     `json:"width"`
	Height       int     `json:"height"`
	Brightness   float64 `json:"brightness"`
	Contrast     float64 `json:"contrast"`
	Sharpness    float64 `json:"sharpness"`
	ColorCast    float64 `json:"color_cast"`
	CastColor    string  `json:"cast_color,omitempty"`
	RedMean      float64 `json:"red_mean"`
	GreenMean    float64 `json:"green_mean"`
	BlueMean     float64 `json:"blue_mean"`
	UniformRatio float64 `json:"uniform_ratio"`
	BrightRatio  float64 `json:"bright_ratio"`
}

// Result is the full diagnostic outcome stored for a check.
type Result struct {
	Status  string  `json:"status"` // ok | warning | failed
	Score   int     `json:"score"`  // 0..100
	Metrics Metrics `json:"metrics"`
	Issues  []Issue `json:"issues"`
}

func round(value float64, digits int) float64 {
	scale := math.Pow10(digits)
	return math.Round(value*scale) / scale
}

// AnalyzeBytes decodes JPEG/PNG/GIF bytes and grades the image.
func AnalyzeBytes(data []byte) (Result, error) {
	if len(data) == 0 {
		return Result{}, errors.New("empty image payload")
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Result{}, fmt.Errorf("cannot decode image: %w", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return Result{}, errors.New("image has no pixels")
	}
	if bounds.Dx() > 8000 || bounds.Dy() > 8000 {
		return Result{}, errors.New("image dimensions are too large")
	}
	return Evaluate(Measure(img)), nil
}

// Measure samples the image on a ≤320px grid and computes the raw metrics.
func Measure(img image.Image) Metrics {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	metrics := Metrics{Width: width, Height: height}
	if width <= 0 || height <= 0 {
		return metrics
	}
	step := 1
	if width > MaxGridWidth {
		step = (width + MaxGridWidth - 1) / MaxGridWidth
	}
	cols := (width + step - 1) / step
	rows := (height + step - 1) / step
	luma := make([]float64, cols*rows)
	red := make([]float64, cols*rows)
	green := make([]float64, cols*rows)
	blue := make([]float64, cols*rows)
	index := 0
	for y := 0; y < height; y += step {
		for x := 0; x < width; x += step {
			r, g, b, _ := img.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			r8, g8, b8 := float64(r>>8), float64(g>>8), float64(b>>8)
			red[index], green[index], blue[index] = r8, g8, b8
			luma[index] = 0.299*r8 + 0.587*g8 + 0.114*b8
			index++
		}
	}
	n := float64(index)
	if n == 0 {
		return metrics
	}
	sumR, sumG, sumB, sumL := 0.0, 0.0, 0.0, 0.0
	for i := 0; i < index; i++ {
		sumR += red[i]
		sumG += green[i]
		sumB += blue[i]
		sumL += luma[i]
	}
	metrics.RedMean = round(sumR/n, 2)
	metrics.GreenMean = round(sumG/n, 2)
	metrics.BlueMean = round(sumB/n, 2)
	metrics.Brightness = round(sumL/n, 2)

	variance := 0.0
	for i := 0; i < index; i++ {
		d := luma[i] - metrics.Brightness
		variance += d * d
	}
	metrics.Contrast = round(math.Sqrt(variance/n), 2)

	uniform, bright := 0, 0
	for i := 0; i < index; i++ {
		if math.Abs(luma[i]-metrics.Brightness) <= 3 {
			uniform++
		}
		if luma[i] >= 250 {
			bright++
		}
	}
	metrics.UniformRatio = round(float64(uniform)/n, 4)
	metrics.BrightRatio = round(float64(bright)/n, 4)

	// Sharpness: variance of the 4-neighbour Laplacian on the interior grid.
	// Blurred / covered images have low Laplacian energy; sharp edges have high.
	lapCount := 0
	lapSum, lapSq := 0.0, 0.0
	for row := 1; row < rows-1; row++ {
		for col := 1; col < cols-1; col++ {
			i := row*cols + col
			lap := 4*luma[i] - luma[i-cols] - luma[i+cols] - luma[i-1] - luma[i+1]
			lapSum += lap
			lapSq += lap * lap
			lapCount++
		}
	}
	if lapCount > 0 {
		meanLap := lapSum / float64(lapCount)
		varianceLap := lapSq/float64(lapCount) - meanLap*meanLap
		if varianceLap < 0 {
			varianceLap = 0
		}
		metrics.Sharpness = round(varianceLap, 2)
	}

	// Colour cast: largest pairwise difference between channel means.
	minMean := math.Min(metrics.RedMean, math.Min(metrics.GreenMean, metrics.BlueMean))
	maxMean := math.Max(metrics.RedMean, math.Max(metrics.GreenMean, metrics.BlueMean))
	maxDiff := maxMean - minMean
	metrics.ColorCast = round(maxDiff, 2)
	if maxDiff >= ColorCastThreshold {
		metrics.CastColor = classifyCast(metrics.RedMean, metrics.GreenMean, metrics.BlueMean, maxDiff)
	}
	return metrics
}

func classifyCast(r, g, b, diff float64) string {
	switch {
	case r >= g && r >= b:
		if g >= b+diff*0.5 {
			return "yellow"
		}
		if b >= g+diff*0.5 {
			return "magenta"
		}
		return "red"
	case g >= r && g >= b:
		if b >= r+diff*0.5 {
			return "cyan"
		}
		return "green"
	default:
		return "blue"
	}
}

// Evaluate grades measurements into a result with issues and a 0–100 score.
func Evaluate(metrics Metrics) Result {
	result := Result{Status: "ok", Score: 100, Metrics: metrics, Issues: []Issue{}}
	add := func(code, severity, message string, penalty int) {
		result.Issues = append(result.Issues, Issue{Code: code, Severity: severity, Message: message})
		result.Score -= penalty
		if severity == "failed" {
			result.Status = "failed"
		} else if severity == "warning" && result.Status == "ok" {
			result.Status = "warning"
		}
	}
	brightness, contrast, sharpness := metrics.Brightness, metrics.Contrast, metrics.Sharpness
	black := brightness <= BlackBrightness
	whiteout := !black && brightness > 235 && contrast < 20
	switch {
	case black:
		add("black_screen", "failed", fmt.Sprintf("画面几乎全黑（平均亮度 %.1f），疑似黑屏/断流", brightness), 65)
	case whiteout:
		add("overexposed", "failed", fmt.Sprintf("画面几乎全白（平均亮度 %.1f），疑似过曝/无信号", brightness), 60)
	case contrast < OcclusionContrast && sharpness < OcclusionSharpness:
		add("occlusion", "failed", fmt.Sprintf("画面几乎无细节且亮度均匀（对比度 %.1f / 清晰度 %.1f），疑似遮挡或镜头糊死", contrast, sharpness), 60)
	default:
		if contrast < LowContrast {
			add("low_contrast", "warning", fmt.Sprintf("对比度偏低（%.1f），画面层次不足", contrast), 12)
		}
		if sharpness < BlurSharpness {
			add("blur", "warning", fmt.Sprintf("清晰度偏低（拉普拉斯方差 %.1f），疑似失焦/模糊", sharpness), 25)
		}
		if brightness < DarkBrightness {
			add("too_dark", "warning", fmt.Sprintf("画面偏暗（平均亮度 %.1f）", brightness), 25)
		}
		if brightness > BrightBrightness || metrics.BrightRatio >= BrightRatioLimit {
			add("overexposed", "warning", fmt.Sprintf("画面过曝（平均亮度 %.1f，近白像素占比 %.0f%%）", brightness, metrics.BrightRatio*100), 25)
		}
	}
	if metrics.ColorCast >= ColorCastThreshold && metrics.CastColor != "" {
		add("color_cast", "warning", fmt.Sprintf("画面偏色（%s，通道均值差 %.1f）", metrics.CastColor, metrics.ColorCast), 12)
	}
	if result.Score < 0 {
		result.Score = 0
	}
	if result.Score > 100 {
		result.Score = 100
	}
	sort.SliceStable(result.Issues, func(i, j int) bool {
		if result.Issues[i].Severity == result.Issues[j].Severity {
			return result.Issues[i].Code < result.Issues[j].Code
		}
		return result.Issues[i].Severity == "failed"
	})
	return result
}

// IssueCodes returns a comma-separated list of issue codes for compact output.
func IssueCodes(result Result) string {
	if len(result.Issues) == 0 {
		return ""
	}
	codes := make([]string, 0, len(result.Issues))
	for _, issue := range result.Issues {
		codes = append(codes, issue.Code)
	}
	return strings.Join(codes, ",")
}

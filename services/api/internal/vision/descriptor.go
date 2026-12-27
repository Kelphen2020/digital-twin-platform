// Package vision computes lightweight image descriptors for "search by image":
// a 64-bit difference hash (dHash) for structural similarity and a normalized
// 4x4x4 RGB colour histogram for colour similarity (P60.0).
package vision

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"math/bits"
	"strings"
)

const (
	// HistBins is the number of bins per RGB channel (4 × 4 × 4 = 64 bins).
	HistBins = 4
	// HistSize is the total histogram length.
	HistSize = HistBins * HistBins * HistBins
	// MaxImageBytes is the largest accepted encoded image payload.
	MaxImageBytes = 3 << 20
	// MaxImagePixels guards against decompression bombs.
	MaxImagePixels = 25_000_000
	// HashWeight / HistWeight combine the two similarity components.
	HashWeight = 0.5
	HistWeight = 0.5
)

// Descriptor holds the perceptual hash and colour histogram of one image.
type Descriptor struct {
	DHash     uint64            `json:"dhash"`
	Histogram [HistSize]float64 `json:"histogram"`
}

// Decode decodes a JPEG/PNG/GIF image and validates its byte size and pixel
// dimensions. The returned format is the image format name ("jpeg", "png", …).
func Decode(data []byte) (image.Image, string, error) {
	if len(data) == 0 {
		return nil, "", errors.New("empty image payload")
	}
	if len(data) > MaxImageBytes {
		return nil, "", fmt.Errorf("image is too large (%d bytes, limit %d)", len(data), MaxImageBytes)
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("unsupported or corrupt image: %w", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return nil, "", errors.New("image has no pixels")
	}
	if bounds.Dx()*bounds.Dy() > MaxImagePixels {
		return nil, "", fmt.Errorf("image dimensions %dx%d exceed the pixel limit", bounds.Dx(), bounds.Dy())
	}
	return img, format, nil
}

// Compute derives the descriptor for an image.
func Compute(img image.Image) Descriptor {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	var descriptor Descriptor
	if width <= 0 || height <= 0 {
		return descriptor
	}

	// --- colour histogram (sampled for large images) ---
	// A foreground histogram ignores near-white/near-black background so that a
	// small coloured subject on a white scene still dominates colour similarity;
	// when fewer than 2% of pixels are foreground we fall back to the full image.
	var histogram, foreground [HistSize]float64
	step := 1
	if width*height > 400_000 {
		step = int(math.Sqrt(float64(width*height)/400_000)) + 1
	}
	samples, foregroundSamples := 0, 0
	for y := 0; y < height; y += step {
		for x := 0; x < width; x += step {
			r, g, b, _ := img.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
			idx := int(r>>14)*16 + int(g>>14)*4 + int(b>>14)
			histogram[idx]++
			samples++
			r8, g8, b8 := int(r>>8), int(g>>8), int(b>>8)
			nearWhite := r8 >= 225 && g8 >= 225 && b8 >= 225
			nearBlack := r8 <= 35 && g8 <= 35 && b8 <= 35
			if !nearWhite && !nearBlack {
				foreground[idx]++
				foregroundSamples++
			}
		}
	}
	chosen := histogram
	chosenSamples := samples
	if foregroundSamples*50 >= samples && foregroundSamples > 0 {
		chosen = foreground
		chosenSamples = foregroundSamples
	}
	if chosenSamples > 0 {
		for i := range chosen {
			chosen[i] /= float64(chosenSamples)
		}
	}
	descriptor.Histogram = chosen

	// --- dHash: grayscale 9×8 box average → 8×8 horizontal comparisons ---
	const cols, rows = 9, 8
	gray := make([]float64, cols*rows)
	for gy := 0; gy < rows; gy++ {
		y0 := gy * height / rows
		y1 := (gy + 1) * height / rows
		if y1 <= y0 {
			y1 = y0 + 1
		}
		if y1 > height {
			y1 = height
		}
		for gx := 0; gx < cols; gx++ {
			x0 := gx * width / cols
			x1 := (gx + 1) * width / cols
			if x1 <= x0 {
				x1 = x0 + 1
			}
			if x1 > width {
				x1 = width
			}
			sum, count := 0.0, 0
			// sample the block (up to ~64 pixels per block)
			dx := 1
			if x1-x0 > 8 {
				dx = (x1 - x0) / 8
			}
			dy := 1
			if y1-y0 > 8 {
				dy = (y1 - y0) / 8
			}
			for y := y0; y < y1; y += dy {
				for x := x0; x < x1; x += dx {
					r, g, b, _ := img.At(bounds.Min.X+x, bounds.Min.Y+y).RGBA()
					sum += 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(b>>8)
					count++
				}
			}
			if count > 0 {
				gray[gy*cols+gx] = sum / float64(count)
			}
		}
	}
	var hash uint64
	bit := 0
	for gy := 0; gy < rows; gy++ {
		for gx := 0; gx < cols-1; gx++ {
			// A small intensity epsilon makes flat regions robust against
			// float rounding differences between blocks of different sizes.
			if gray[gy*cols+gx] > gray[gy*cols+gx+1]+0.5 {
				hash |= 1 << uint(63-bit)
			}
			bit++
		}
	}
	descriptor.DHash = hash
	return descriptor
}

// Similarity compares two descriptors. It returns the combined score and its
// two components: hash similarity (1 − Hamming/64) and histogram intersection.
func Similarity(a, b Descriptor) (score, hashSim, histSim float64) {
	distance := bits.OnesCount64(a.DHash ^ b.DHash)
	hashSim = 1 - float64(distance)/64
	for i := range a.Histogram {
		histSim += math.Min(a.Histogram[i], b.Histogram[i])
	}
	if histSim < 0 {
		histSim = 0
	}
	if histSim > 1 {
		histSim = 1
	}
	score = HashWeight*hashSim + HistWeight*histSim
	return score, hashSim, histSim
}

// DHashHex renders the 64-bit hash as 16 lowercase hex characters.
func DHashHex(hash uint64) string {
	return fmt.Sprintf("%016x", hash)
}

// ParseDHashHex parses a 16-char hex hash.
func ParseDHashHex(raw string) (uint64, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	raw = strings.TrimPrefix(raw, "0x")
	if len(raw) == 0 || len(raw) > 16 {
		return 0, errors.New("invalid dhash length")
	}
	decoded, err := hex.DecodeString(raw)
	if err != nil {
		return 0, err
	}
	var value uint64
	for _, b := range decoded {
		value = value<<8 | uint64(b)
	}
	return value, nil
}

// DecodeBase64 decodes a raw base64 image or a data URL ("data:image/png;base64,…").
func DecodeBase64(input string) ([]byte, error) {
	value := strings.TrimSpace(input)
	if value == "" {
		return nil, errors.New("image is required")
	}
	if strings.HasPrefix(value, "data:") {
		comma := strings.Index(value, ",")
		if comma < 0 {
			return nil, errors.New("invalid data URL")
		}
		value = value[comma+1:]
	}
	// Accept both padded and raw standard base64.
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
		if err != nil {
			return nil, errors.New("image_base64 is not valid base64")
		}
	}
	if len(data) > MaxImageBytes {
		return nil, fmt.Errorf("image is too large (%d bytes, limit %d)", len(data), MaxImageBytes)
	}
	return data, nil
}

// ComputeBytes decodes raw image bytes and returns the descriptor. The
// content type is returned as "image/<format>".
func ComputeBytes(data []byte) (Descriptor, string, int, int, error) {
	img, format, err := Decode(data)
	if err != nil {
		return Descriptor{}, "", 0, 0, err
	}
	bounds := img.Bounds()
	contentType := "image/" + format
	if format == "jpeg" {
		contentType = "image/jpeg"
	}
	return Compute(img), contentType, bounds.Dx(), bounds.Dy(), nil
}

// DecodeJPEG is a tiny helper used by tests and demos to encode an image.
func EncodeJPEG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

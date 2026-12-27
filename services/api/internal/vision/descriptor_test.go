package vision

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"strings"
	"testing"
)

func solid(w, h int, c color.RGBA) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// pattern draws a black/white checker-like pattern with a chosen stripe width.
func pattern(w, h, stripe int, invert bool) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dark := ((x/stripe)+(y/stripe))%2 == 0
			if invert {
				dark = !dark
			}
			if dark {
				img.SetRGBA(x, y, color.RGBA{20, 20, 20, 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{235, 235, 235, 255})
			}
		}
	}
	return img
}

func TestComputeIdenticalAndDifferentColours(t *testing.T) {
	red := solid(64, 64, color.RGBA{255, 0, 0, 255})
	blue := solid(64, 64, color.RGBA{0, 0, 255, 255})
	dRed := Compute(red)
	dRed2 := Compute(solid(32, 48, color.RGBA{255, 0, 0, 255}))
	dBlue := Compute(blue)

	scoreSame, hashSame, histSame := Similarity(dRed, dRed2)
	if scoreSame != 1 || hashSame != 1 || histSame < 0.999 {
		t.Fatalf("identical colours should score 1: score=%v hash=%v hist=%v", scoreSame, hashSame, histSame)
	}
	scoreDiff, _, histDiff := Similarity(dRed, dBlue)
	if histDiff > 0.01 {
		t.Fatalf("red vs blue histogram should not overlap: %v", histDiff)
	}
	if scoreDiff >= 0.6 {
		t.Fatalf("red vs blue score should be low (hash degenerate for solids): %v", scoreDiff)
	}
	// Histogram is normalized and bounded.
	sum := 0.0
	for _, v := range dRed.Histogram {
		sum += v
	}
	if sum < 0.999 || sum > 1.001 {
		t.Fatalf("histogram should sum to 1: %v", sum)
	}
}

func TestPatternSimilarityAndHash(t *testing.T) {
	base := Compute(pattern(90, 80, 10, false))
	same := Compute(pattern(180, 160, 20, false)) // same structure, different size
	shifted := Compute(pattern(90, 80, 5, false))
	inverse := Compute(pattern(90, 80, 10, true))

	scoreSame, hashSame, _ := Similarity(base, same)
	if hashSame < 0.99 || scoreSame < 0.99 {
		t.Fatalf("same structure should be similar: hash=%v score=%v", hashSame, scoreSame)
	}
	scoreShift, hashShift, _ := Similarity(base, shifted)
	if hashShift >= hashSame {
		t.Fatalf("shifted pattern should be less similar than identical: %v vs %v", hashShift, hashSame)
	}
	scoreInv, hashInv, _ := Similarity(base, inverse)
	if hashInv > 0.5 {
		t.Fatalf("inverted pattern should have a large hamming distance: hash=%v", hashInv)
	}
	_ = scoreShift
	_ = scoreInv
	if base.DHash == 0 {
		t.Fatal("pattern hash should not be all zero")
	}
}

func TestDHashHexRoundTrip(t *testing.T) {
	original := uint64(0xfedcba9876543210)
	encoded := DHashHex(original)
	if len(encoded) != 16 {
		t.Fatalf("hex length = %d (%s)", len(encoded), encoded)
	}
	decoded, err := ParseDHashHex(encoded)
	if err != nil || decoded != original {
		t.Fatalf("round trip failed: %v %v", decoded, err)
	}
	if parsed, err := ParseDHashHex("ff"); err != nil || parsed != 0xff {
		t.Fatalf("short hex parse: %v %v", parsed, err)
	}
	if _, err := ParseDHashHex("zzzz"); err == nil {
		t.Fatal("invalid hex should error")
	}
	if _, err := ParseDHashHex(""); err == nil {
		t.Fatal("empty hex should error")
	}
}

func TestDecodeAndComputeBytesFormats(t *testing.T) {
	img := pattern(40, 30, 5, false)

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	desc, contentType, w, h, err := ComputeBytes(pngBuf.Bytes())
	if err != nil || contentType != "image/png" || w != 40 || h != 30 || desc.DHash == 0 {
		t.Fatalf("png compute: %v %s %dx%d %+v", err, contentType, w, h, desc)
	}

	jpegBytes, err := EncodeJPEG(img)
	if err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	if _, contentType, _, _, err := ComputeBytes(jpegBytes); err != nil || contentType != "image/jpeg" {
		t.Fatalf("jpeg compute: %v %s", err, contentType)
	}

	var gifBuf bytes.Buffer
	if err := gif.Encode(&gifBuf, solid(10, 10, color.RGBA{10, 200, 30, 255}), nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	if _, contentType, _, _, err := ComputeBytes(gifBuf.Bytes()); err != nil || contentType != "image/gif" {
		t.Fatalf("gif compute: %v %s", err, contentType)
	}

	if _, _, _, _, err := ComputeBytes([]byte("not an image")); err == nil {
		t.Fatal("garbage bytes should fail")
	}
	if _, _, _, _, err := ComputeBytes(nil); err == nil {
		t.Fatal("empty bytes should fail")
	}
	if _, _, err := Decode(make([]byte, MaxImageBytes+1)); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized image should fail: %v", err)
	}
}

func TestDecodeBase64(t *testing.T) {
	raw := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a}
	encoded := base64.StdEncoding.EncodeToString(raw)
	got, err := DecodeBase64(encoded)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("raw base64: %v %v", got, err)
	}
	dataURL := "data:image/png;base64," + encoded
	got, err = DecodeBase64(dataURL)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("data URL: %v %v", got, err)
	}
	if _, err := DecodeBase64(""); err == nil {
		t.Fatal("empty should error")
	}
	if _, err := DecodeBase64("data:image/png;base64"); err == nil {
		t.Fatal("malformed data URL should error")
	}
	if _, err := DecodeBase64("!!!notbase64!!!"); err == nil {
		t.Fatal("invalid base64 should error")
	}
}

func TestSimilaritySymmetryAndRange(t *testing.T) {
	a := Compute(pattern(40, 40, 8, false))
	b := Compute(pattern(40, 40, 8, true))
	scoreAB, hashAB, histAB := Similarity(a, b)
	scoreBA, _, _ := Similarity(b, a)
	if scoreAB != scoreBA {
		t.Fatalf("similarity should be symmetric: %v vs %v", scoreAB, scoreBA)
	}
	if scoreAB < 0 || scoreAB > 1 || hashAB < 0 || hashAB > 1 || histAB < 0 || histAB > 1 {
		t.Fatalf("similarity out of range: %v %v %v", scoreAB, hashAB, histAB)
	}
	if scoreAB != HashWeight*hashAB+HistWeight*histAB {
		t.Fatalf("combined score formula mismatch: %v", scoreAB)
	}
}

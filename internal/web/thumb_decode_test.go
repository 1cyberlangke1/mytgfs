package web

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
)

// injectEXIFOrientation inserts a minimal APP1 Exif segment with the given TIFF orientation tag (1..8)
// right after the JPEG SOI marker (0xFF 0xD8).
func injectEXIFOrientation(t *testing.T, rawJPEG []byte, orient uint16) []byte {
	t.Helper()
	if len(rawJPEG) < 2 || rawJPEG[0] != 0xFF || rawJPEG[1] != 0xD8 {
		t.Fatal("input is not a JPEG")
	}
	// Minimal big-endian TIFF with 1 IFD0 entry (tag 0x0112 Orientation, type SHORT=3, count=1, value=orient).
	var tiff bytes.Buffer
	tiff.WriteString("MM")
	_ = binary.Write(&tiff, binary.BigEndian, uint16(42))
	_ = binary.Write(&tiff, binary.BigEndian, uint32(8)) // offset to IFD0
	_ = binary.Write(&tiff, binary.BigEndian, uint16(1)) // 1 entry
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0x0112))
	_ = binary.Write(&tiff, binary.BigEndian, uint16(3)) // SHORT
	_ = binary.Write(&tiff, binary.BigEndian, uint32(1)) // count
	_ = binary.Write(&tiff, binary.BigEndian, orient)
	_ = binary.Write(&tiff, binary.BigEndian, uint16(0)) // padding
	_ = binary.Write(&tiff, binary.BigEndian, uint32(0)) // next IFD offset

	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	segLen := uint16(len(payload) + 2)

	var out bytes.Buffer
	out.Write(rawJPEG[:2])
	out.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&out, binary.BigEndian, segLen)
	out.Write(payload)
	out.Write(rawJPEG[2:])
	return out.Bytes()
}

// TestGenerateLocalThumbScaledJPEGAndEXIFOrientation6 verifies large JPEGs decode cleanly at scale
// and EXIF orientation 6 (90 deg CW) produces an upright portrait thumbnail with correct pixel orientation.
func TestGenerateLocalThumbScaledJPEGAndEXIFOrientation6(t *testing.T) {
	// 2560x1600 raw landscape image: top half RED, bottom half BLUE.
	const w, h = 2560, 1600
	src := image.NewRGBA(image.Rect(0, 0, w, h))
	red := color.RGBA{R: 230, G: 20, B: 20, A: 255}
	blue := color.RGBA{R: 20, G: 20, B: 230, A: 255}
	for y := range h {
		c := red
		if y >= h/2 {
			c = blue
		}
		for x := range w {
			src.SetRGBA(x, y, c)
		}
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("jpeg.Encode: %v", err)
	}
	withExif := injectEXIFOrientation(t, buf.Bytes(), 6)

	imgPath := filepath.Join(t.TempDir(), "large_orient6.jpg")
	if err := os.WriteFile(imgPath, withExif, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	thumbBytes := generateLocalThumb(imgPath, thumbMaxSide)
	if len(thumbBytes) == 0 {
		t.Fatal("generateLocalThumb returned nil")
	}
	if len(thumbBytes) > thumbMaxBytes {
		t.Fatalf("thumb size %d exceeds thumbMaxBytes %d", len(thumbBytes), thumbMaxBytes)
	}

	got, err := jpeg.Decode(bytes.NewReader(thumbBytes))
	if err != nil {
		t.Fatalf("jpeg.Decode thumb: %v", err)
	}
	b := got.Bounds()
	// After 90 deg CW rotation, 2560x1600 becomes portrait (height > width, height == 320).
	if b.Dy() <= b.Dx() {
		t.Fatalf("expected portrait thumbnail after EXIF orientation 6, got %dx%d", b.Dx(), b.Dy())
	}
	if b.Dy() != thumbMaxSide {
		t.Fatalf("expected height %d, got %d", thumbMaxSide, b.Dy())
	}

	// Raw top half (RED) rotates to RIGHT half; raw bottom half (BLUE) rotates to LEFT half.
	leftR, _, leftB, _ := got.At(b.Dx()/4, b.Dy()/2).RGBA()
	rightR, _, rightB, _ := got.At(b.Dx()*3/4, b.Dy()/2).RGBA()
	if leftB <= leftR {
		t.Fatalf("left pixel should be blue after 90 CW rotation, got R=%d B=%d", leftR, leftB)
	}
	if rightR <= rightB {
		t.Fatalf("right pixel should be red after 90 CW rotation, got R=%d B=%d", rightR, rightB)
	}
}

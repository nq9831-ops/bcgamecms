// Package kyctest provides small, real image fixtures for KYC upload tests.
package kyctest

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

// JPEG returns a valid one-pixel JPEG image.
func JPEG(t testing.TB) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := jpeg.Encode(&out, testImage(), nil); err != nil {
		t.Fatalf("encode JPEG fixture: %v", err)
	}
	return out.Bytes()
}

// PNG returns a valid one-pixel PNG image.
func PNG(t testing.TB) []byte {
	t.Helper()
	var out bytes.Buffer
	if err := png.Encode(&out, testImage()); err != nil {
		t.Fatalf("encode PNG fixture: %v", err)
	}
	return out.Bytes()
}

// WebP returns a valid one-pixel lossless WebP image.
func WebP(t testing.TB) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	if err != nil {
		t.Fatalf("decode WebP fixture: %v", err)
	}
	return data
}

// Image returns a valid fixture for one of the supported KYC MIME types.
func Image(t testing.TB, mime string) []byte {
	t.Helper()
	switch mime {
	case "image/jpeg":
		return JPEG(t)
	case "image/png":
		return PNG(t)
	case "image/webp":
		return WebP(t)
	default:
		t.Fatalf("unsupported fixture MIME %q", mime)
		return nil
	}
}

// Sized returns a valid image padded with trailing bytes to size. PNG permits
// trailing bytes after IEND, which lets size-limit tests stay independent of
// codec dimensions and avoid large generated fixtures.
func Sized(t testing.TB, mime string, size int) []byte {
	t.Helper()
	data := Image(t, mime)
	if size < len(data) {
		t.Fatalf("fixture size %d is smaller than image size %d", size, len(data))
	}
	return append(data, make([]byte, size-len(data))...)
}

func testImage() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 0x42, G: 0x84, B: 0xc6, A: 0xff})
	return img
}

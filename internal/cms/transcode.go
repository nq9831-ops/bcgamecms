package cms

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"regexp"
)

// Allowed media MIME types (CMS-030). Executables are never accepted.
var allowedMediaMIME = map[string]bool{
	"image/jpeg": true, "image/png": true, "image/webp": true,
	"image/svg+xml": true, "video/mp4": true,
}

var (
	svgScriptRE = regexp.MustCompile(`(?is)<script\b.*?</script>`)
	svgEventRE  = regexp.MustCompile(`(?i)\son[a-z]+\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
	svgHrefRE   = regexp.MustCompile(`(?i)(href|xlink:href)\s*=\s*("javascript:[^"]*"|'javascript:[^']*')`)
	svgExtRefRE = regexp.MustCompile(`(?i)(href|xlink:href)\s*=\s*("(https?:)?//[^"]*"|'(https?:)?//[^']*')`)
)

// sanitizeSVG strips scripts, event handlers, javascript: and external
// references (CMS-030). Returns the sanitized bytes.
func sanitizeSVG(data []byte) []byte {
	s := string(data)
	s = svgScriptRE.ReplaceAllString(s, "")
	s = svgEventRE.ReplaceAllString(s, "")
	s = svgHrefRE.ReplaceAllString(s, "")
	s = svgExtRefRE.ReplaceAllString(s, "")
	return []byte(s)
}

// transcodeImage resizes a JPEG/PNG to the given max dimension using only the
// standard library (CMS-031). WebP/video are validated but not transcoded
// (documented deviation). Returns nil, nil when no transcode is needed.
func transcodeImage(data []byte, mime string, maxDim int) ([]byte, error) {
	if maxDim <= 0 {
		return nil, nil
	}
	var img image.Image
	var err error
	switch mime {
	case "image/jpeg":
		img, err = jpeg.Decode(bytes.NewReader(data))
	case "image/png":
		img, err = png.Decode(bytes.NewReader(data))
	default:
		return nil, nil // webp/svg/video: validate only
	}
	if err != nil {
		return nil, err
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= maxDim && h <= maxDim {
		return nil, nil
	}
	scale := float64(maxDim) / float64(max(w, h))
	nw, nh := int(float64(w)*scale), int(float64(h)*scale)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	rect := image.Rect(0, 0, nw, nh)
	dst := image.NewRGBA(rect)
	for y := 0; y < nh; y++ {
		for x := 0; x < nw; x++ {
			dst.Set(x, y, img.At(x*w/nw, y*h/nh))
		}
	}
	var out bytes.Buffer
	if mime == "image/jpeg" {
		err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: 82})
	} else {
		err = png.Encode(&out, dst)
	}
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ValidateMediaPayload checks MIME whitelist and size (CMS-030).
func ValidateMediaPayload(mime string, size int64, maxBytes int64) error {
	if !allowedMediaMIME[mime] {
		return &Violation{Code: "CMS_MEDIA_TYPE_REJECTED", HTTPStatus: 422, Detail: "unsupported MIME: " + mime}
	}
	if size <= 0 || size > maxBytes {
		return &Violation{Code: "CMS_MEDIA_SIZE", HTTPStatus: 422, Detail: "size out of range"}
	}
	return nil
}

// parseVideoMeta reads the MP4 'moov/mvhd' duration when present (CMS-031
// validates container + duration, no transcode). Best-effort: a missing mvhd
// yields duration 0, which is accepted (container validation is the key gate).
func parseVideoMeta(data []byte) (durationMs int64, ok bool) {
	if len(data) < 12 || !bytes.Contains(data[:12], []byte("ftyp")) {
		return 0, false
	}
	idx := bytes.Index(data, []byte("mvhd"))
	if idx < 0 || idx+20 > len(data) {
		return 0, true // valid container, no duration header
	}
	version := data[idx+4]
	var timescale, duration uint32
	if version == 0 {
		if idx+24 > len(data) {
			return 0, true
		}
		timescale = beUint32(data[idx+16 : idx+20])
		duration = beUint32(data[idx+20 : idx+24])
	}
	if timescale == 0 {
		return 0, true
	}
	return int64(duration) * 1000 / int64(timescale), true
}

func beUint32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

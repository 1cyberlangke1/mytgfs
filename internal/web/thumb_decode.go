package web

// 缩略图低内存解码与 EXIF 方向校正。
//
// 大尺寸 JPEG 优先通过纯 Go DCT 缩尺解码（1/8、1/4、1/2）降低峰值内存，
// 解码失败或非 JPEG 时回退标准 image.Decode；并按 EXIF Orientation（2..8）转正。

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"io"

	jpegscaled "github.com/m8rge/go-scaled-jpeg"
)

var errThumbInvalidImage = errors.New("invalid or oversized image")

// chooseJPEGDCTScale 按原图尺寸与目标边长选择 DCT 缩尺因子（1=1/8, 2=1/4, 4=1/2, 8=原尺）。
func chooseJPEGDCTScale(w, h, side int) int {
	if side <= 0 {
		return 8
	}
	longSide := max(w, h)
	switch {
	case longSide >= side*8:
		return 1
	case longSide >= side*4:
		return 2
	case longSide >= side*2:
		return 4
	default:
		return 8
	}
}

// decodeForThumb 校验像素上限并解码图片；JPEG 支持低内存 DCT 缩尺与 EXIF 方向校正。
func decodeForThumb(rs io.ReadSeeker, side int, maxPixels int64) (image.Image, error) {
	cfg, format, err := image.DecodeConfig(rs)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, errThumbInvalidImage
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxPixels {
		return nil, errThumbInvalidImage
	}
	if format == "jpeg" {
		orient := 1
		if _, serr := rs.Seek(0, io.SeekStart); serr == nil {
			orient = readJPEGExifOrientation(rs)
		}
		if dct := chooseJPEGDCTScale(cfg.Width, cfg.Height, side); dct < 8 {
			if _, serr := rs.Seek(0, io.SeekStart); serr == nil {
				if img, derr := jpegscaled.Decode(rs, jpegscaled.DecodeOptions{
					DCTSizeScaled: dct,
					Tolerant:      true,
				}); derr == nil && img != nil {
					return applyOrientation(img, orient), nil
				}
			}
		}
		if _, serr := rs.Seek(0, io.SeekStart); serr != nil {
			return nil, serr
		}
		img, _, derr := image.Decode(rs)
		if derr != nil {
			return nil, derr
		}
		return applyOrientation(img, orient), nil
	}
	if _, serr := rs.Seek(0, io.SeekStart); serr != nil {
		return nil, serr
	}
	img, _, derr := image.Decode(rs)
	if derr != nil {
		return nil, derr
	}
	return img, nil
}

// encodeBoundedJPEG 将图片缩放到目标边长并编码为不超过 maxBytes 的 JPEG。
func encodeBoundedJPEG(src image.Image, side, maxBytes int) []byte {
	curSide := side
	var buf bytes.Buffer
	for range 4 {
		dst := scaleThumb(src, curSide)
		for _, q := range []int{80, 62, 45, 35} {
			buf.Reset()
			if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: q}); err != nil {
				return nil
			}
			if buf.Len() <= maxBytes {
				out := make([]byte, buf.Len())
				copy(out, buf.Bytes())
				return out
			}
		}
		nextSide := curSide * 3 / 4
		if nextSide < 64 || nextSide >= curSide {
			break
		}
		curSide = nextSide
	}
	if buf.Len() == 0 || buf.Len() > maxBytes {
		return nil
	}
	out := make([]byte, buf.Len())
	copy(out, buf.Bytes())
	return out
}

// readJPEGExifOrientation 读取 JPEG APP1 Exif 中的 Orientation（1..8），缺失或异常返回 1。
func readJPEGExifOrientation(r io.Reader) int {
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil || head[0] != 0xFF || head[1] != 0xD8 {
		return 1
	}
	// 只扫前 128 KiB 的段头，避免为损坏文件读完整个大文件
	lr := io.LimitReader(r, 128<<10)
	var marker [2]byte
	for {
		if _, err := io.ReadFull(lr, marker[:]); err != nil {
			return 1
		}
		for marker[0] == 0xFF && marker[1] == 0xFF {
			var b [1]byte
			if _, err := io.ReadFull(lr, b[:]); err != nil {
				return 1
			}
			marker[1] = b[0]
		}
		if marker[0] != 0xFF {
			return 1
		}
		m := marker[1]
		if m == 0xDA || m == 0xD9 { // SOS / EOI
			return 1
		}
		if m >= 0xD0 && m <= 0xD7 { // RSTn 无长度字段
			continue
		}
		var lenBuf [2]byte
		if _, err := io.ReadFull(lr, lenBuf[:]); err != nil {
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(lenBuf[:])) - 2
		if segLen < 0 {
			return 1
		}
		if m == 0xE1 && segLen >= 14 && segLen <= 64<<10 {
			payload := make([]byte, segLen)
			if _, err := io.ReadFull(lr, payload); err != nil {
				return 1
			}
			if orient := parseEXIFOrientation(payload); orient >= 1 && orient <= 8 {
				return orient
			}
			continue
		}
		if _, err := io.CopyN(io.Discard, lr, int64(segLen)); err != nil {
			return 1
		}
	}
}

// parseEXIFOrientation 从 APP1 Exif 负载解析 TIFF IFD0 的 Orientation 标签（0x0112）。
func parseEXIFOrientation(payload []byte) int {
	if len(payload) < 14 || string(payload[:6]) != "Exif\x00\x00" {
		return 0
	}
	tiff := payload[6:]
	var bo binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 0
	}
	ifdOff := int(bo.Uint32(tiff[4:8]))
	if ifdOff < 8 || ifdOff+2 > len(tiff) {
		return 0
	}
	entries := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
	pos := ifdOff + 2
	for range entries {
		if pos+12 > len(tiff) {
			break
		}
		tag := bo.Uint16(tiff[pos : pos+2])
		typ := bo.Uint16(tiff[pos+2 : pos+4])
		cnt := bo.Uint32(tiff[pos+4 : pos+8])
		if tag == 0x0112 && typ == 3 && cnt == 1 {
			v := int(bo.Uint16(tiff[pos+8 : pos+10]))
			if v >= 1 && v <= 8 {
				return v
			}
			return 1
		}
		pos += 12
	}
	return 1
}

// applyOrientation 按 EXIF Orientation（2..8）将图片旋转/翻转到正向。
func applyOrientation(src image.Image, orient int) image.Image {
	if orient <= 1 || orient > 8 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return src
	}
	dw, dh := w, h
	if orient >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range h {
		for x := range w {
			c := src.At(b.Min.X+x, b.Min.Y+y)
			switch orient {
			case 2:
				dst.Set(w-1-x, y, c)
			case 3:
				dst.Set(w-1-x, h-1-y, c)
			case 4:
				dst.Set(x, h-1-y, c)
			case 5:
				dst.Set(y, x, c)
			case 6:
				dst.Set(h-1-y, x, c)
			case 7:
				dst.Set(h-1-y, w-1-x, c)
			case 8:
				dst.Set(y, w-1-x, c)
			}
		}
	}
	return dst
}

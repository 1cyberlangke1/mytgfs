package trayapp

// ICO 帧选择纯逻辑：从标准 .ico 字节流中挑选最贴近目标尺寸的图标帧，供 Windows CreateIconFromResourceEx 使用。

import "encoding/binary"

// selectICOFrame 从标准 ICO 文件字节中选出最接近 targetPx 的图标帧切片。
//
// 输入：ico 完整 .ico 文件字节；targetPx 期望像素尺寸（如 SM_CXSMICON）
// 输出：选中帧的原始字节切片与是否成功
// 预期：优先选择尺寸 >= targetPx 且最接近的帧；若都小于 targetPx 则选最大帧；越界或损坏返回 false
func selectICOFrame(ico []byte, targetPx int) ([]byte, bool) {
	if len(ico) < 6 {
		return nil, false
	}
	if binary.LittleEndian.Uint16(ico[0:2]) != 0 || binary.LittleEndian.Uint16(ico[2:4]) != 1 {
		return nil, false
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	if count <= 0 || len(ico) < 6+count*16 {
		return nil, false
	}
	if targetPx <= 0 {
		targetPx = 16
	}

	bestIdx := -1
	bestWidth := 0
	bestDelta := 0
	bestFits := false

	for i := 0; i < count; i++ {
		ent := ico[6+i*16 : 6+(i+1)*16]
		w := int(ent[0])
		if w == 0 {
			w = 256
		}
		size := uint64(binary.LittleEndian.Uint32(ent[8:12]))
		off := uint64(binary.LittleEndian.Uint32(ent[12:16]))
		if size == 0 || off+size > uint64(len(ico)) {
			continue
		}

		fits := w >= targetPx
		delta := w - targetPx
		if delta < 0 {
			delta = -delta
		}

		if bestIdx == -1 ||
			(fits && !bestFits) ||
			(fits && bestFits && delta < bestDelta) ||
			(!fits && !bestFits && w > bestWidth) {
			bestIdx = i
			bestWidth = w
			bestDelta = delta
			bestFits = fits
		}
	}

	if bestIdx == -1 {
		return nil, false
	}
	ent := ico[6+bestIdx*16 : 6+(bestIdx+1)*16]
	size := binary.LittleEndian.Uint32(ent[8:12])
	off := binary.LittleEndian.Uint32(ent[12:16])
	return ico[off : off+size], true
}

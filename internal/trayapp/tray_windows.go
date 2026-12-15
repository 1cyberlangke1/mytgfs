//go:build windows

package trayapp

// Windows 原生系统托盘实现：直接复刻 Blinue/Magpie NotifyIconService 模式。
//
// 核心要点：
// 1. uVersion = 0（不使用 NOTIFYICON_VERSION_4），右键只触发一次 WM_RBUTTONUP，不连发 WM_CONTEXTMENU；
// 2. 隐藏消息窗口运行在独立锁定 OS 线程，WM_RBUTTONUP 内同步执行 SetForegroundWindow + GetCursorPos + TrackPopupMenuEx；
// 3. 监听 WM_TASKBARCREATED 与 WM_WINDOWPOSCHANGING，资源管理器重启或开机托盘晚到时自动重建图标。

import (
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
	"golang.org/x/sys/windows"

	"mytgfs/internal/brand"
)

const (
	winWMClose             = 0x0010
	winWMNull              = 0x0000
	winWMWindowPosChanging = 0x0046
	winWMLButtonUp         = 0x0202
	winWMRButtonUp         = 0x0205
	winWMNotifyIcon        = 0x8000 + 1
	winWMSetTooltip        = 0x8000 + 2

	winWSOverlappedWindow = 0x00CF0000
	winCWUseDefault       = 0x80000000

	winNIMAdd    = 0x00000000
	winNIMModify = 0x00000001
	winNIMDelete = 0x00000002

	winNIFMessage = 0x00000001
	winNIFIcon    = 0x00000002
	winNIFTip     = 0x00000004

	winMFString    = 0x00000000
	winMFGrayed    = 0x00000001
	winMFDisabled  = 0x00000002
	winMFSeparator = 0x00000800

	winTPMLeftAlign = 0x0000
	winTPMNoNotify  = 0x0080
	winTPMReturnCmd = 0x0100

	winSMCXSmIcon = 49
	winSMCYSmIcon = 50
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procGetModuleHandleW       = modKernel32.NewProc("GetModuleHandleW")
	procRegisterWindowMessageW = modUser32.NewProc("RegisterWindowMessageW")
	procRegisterClassExW       = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW        = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow          = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW         = modUser32.NewProc("DefWindowProcW")
	procGetMessageW            = modUser32.NewProc("GetMessageW")
	procTranslateMessage       = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW       = modUser32.NewProc("DispatchMessageW")
	procPostMessageW           = modUser32.NewProc("PostMessageW")
	procPostQuitMessage        = modUser32.NewProc("PostQuitMessage")
	procSetForegroundWindow    = modUser32.NewProc("SetForegroundWindow")
	procGetCursorPos           = modUser32.NewProc("GetCursorPos")
	procCreatePopupMenu        = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW            = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenuEx       = modUser32.NewProc("TrackPopupMenuEx")
	procDestroyMenu            = modUser32.NewProc("DestroyMenu")
	procGetSystemMetrics       = modUser32.NewProc("GetSystemMetrics")
	procCreateIconFromResource = modUser32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon            = modUser32.NewProc("DestroyIcon")
	procShellNotifyIconW       = modShell32.NewProc("Shell_NotifyIconW")
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type winPoint struct {
	X int32
	Y int32
}

type winMsg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      winPoint
	Private uint32
}

type winWndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type winNotifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         winGUID
	HBalloonIcon     uintptr
}

var (
	winTrayByHWND     sync.Map
	winTrayWndProcPtr = syscall.NewCallback(winTrayWndProc)
)

type winTray struct {
	mu         sync.Mutex
	onClick    func()
	entries    []trayMenuEntry
	tooltip    string
	hwnd       uintptr
	hicon      uintptr
	nid        winNotifyIconDataW
	taskbarMsg uint32
	isShow     bool
	shouldShow bool
	closed     bool
	ready      chan struct{}
	done       chan struct{}
}

func newPlatformTray(_ *application.App, onClick func()) platformTray {
	t := &winTray{
		onClick:    onClick,
		tooltip:    "mytgfs",
		shouldShow: true,
		ready:      make(chan struct{}),
		done:       make(chan struct{}),
	}
	go t.loop()
	<-t.ready
	return t
}

func (t *winTray) SetTooltip(text string) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.tooltip = text
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, winWMSetTooltip, 0, 0)
	}
}

func (t *winTray) SetMenu(entries []trayMenuEntry) {
	cp := append([]trayMenuEntry(nil), entries...)
	t.mu.Lock()
	t.entries = cp
	t.mu.Unlock()
}

func (t *winTray) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.shouldShow = false
	hwnd := t.hwnd
	t.mu.Unlock()
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, winWMClose, 0, 0)
		<-t.done
	}
}

func (t *winTray) loop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(t.done)

	taskbarName, _ := windows.UTF16PtrFromString("TaskbarCreated")
	rMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(taskbarName)))
	t.taskbarMsg = uint32(rMsg)

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := windows.UTF16PtrFromString("MytgfsNotifyIconWindow")
	wcex := winWndClassExW{
		CbSize:        uint32(unsafe.Sizeof(winWndClassExW{})),
		LpfnWndProc:   winTrayWndProcPtr,
		HInstance:     hInst,
		LpszClassName: className,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcex)))

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		0,
		winWSOverlappedWindow,
		winCWUseDefault,
		winCWUseDefault,
		winCWUseDefault,
		winCWUseDefault,
		0,
		0,
		hInst,
		0,
	)
	if hwnd == 0 {
		close(t.ready)
		return
	}

	t.mu.Lock()
	t.hwnd = hwnd
	t.hicon = loadWinTrayIcon(brand.ICO)
	t.nid = winNotifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(winNotifyIconDataW{})),
		HWnd:             hwnd,
		UID:              0,
		UFlags:           winNIFIcon | winNIFMessage | winNIFTip,
		UCallbackMessage: winWMNotifyIcon,
		HIcon:            t.hicon,
		UVersion:         0, // 与 Magpie 一致：不使用 NOTIFYICON_VERSION_4
	}
	copyUTF16Tip(&t.nid.SzTip, t.tooltip)
	t.mu.Unlock()

	winTrayByHWND.Store(hwnd, t)
	t.ensureShown()
	close(t.ready)

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	winTrayByHWND.Delete(hwnd)
	if t.hicon != 0 {
		procDestroyIcon.Call(t.hicon)
		t.hicon = 0
	}
}

func (t *winTray) ensureShown() {
	if !t.shouldShow {
		return
	}
	r, _, _ := procShellNotifyIconW.Call(winNIMAdd, uintptr(unsafe.Pointer(&t.nid)))
	if r == 0 {
		procShellNotifyIconW.Call(winNIMDelete, uintptr(unsafe.Pointer(&t.nid)))
		r, _, _ = procShellNotifyIconW.Call(winNIMAdd, uintptr(unsafe.Pointer(&t.nid)))
		if r == 0 {
			t.isShow = false
			return
		}
	}
	t.isShow = true
}

func (t *winTray) showPopupMenu(hwnd uintptr) {
	t.mu.Lock()
	entries := append([]trayMenuEntry(nil), t.entries...)
	t.mu.Unlock()

	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	actions := make(map[uintptr]func(), len(entries))
	var nextID uintptr = 1
	for _, entry := range entries {
		if entry.separator {
			procAppendMenuW.Call(hMenu, winMFSeparator, 0, 0)
			continue
		}
		text, err := windows.UTF16PtrFromString(entry.label)
		if err != nil {
			continue
		}
		flags := uintptr(winMFString)
		if entry.disabled {
			flags |= winMFGrayed | winMFDisabled
		}
		id := nextID
		nextID++
		procAppendMenuW.Call(hMenu, flags, id, uintptr(unsafe.Pointer(text)))
		if !entry.disabled && entry.onClick != nil {
			actions[id] = entry.onClick
		}
	}

	// 与 Magpie 完全一致：hWnd 必须设为前台窗口，按光标位置同步弹出菜单并直接取返回值
	procSetForegroundWindow.Call(hwnd)
	var pt winPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	cmd, _, _ := procTrackPopupMenuEx.Call(
		hMenu,
		winTPMLeftAlign|winTPMNoNotify|winTPMReturnCmd,
		uintptr(pt.X),
		uintptr(pt.Y),
		hwnd,
		0,
	)
	procPostMessageW.Call(hwnd, winWMNull, 0, 0)

	if cmd != 0 {
		if fn := actions[cmd]; fn != nil {
			go fn()
		}
	}
}

func winTrayWndProc(hwnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	v, ok := winTrayByHWND.Load(hwnd)
	if !ok {
		r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
		return r
	}
	t := v.(*winTray)

	switch msg {
	case winWMNotifyIcon:
		switch uint32(lParam) {
		case winWMLButtonUp:
			if t.onClick != nil {
				go t.onClick()
			}
		case winWMRButtonUp:
			t.showPopupMenu(hwnd)
		}
		return 0
	case winWMSetTooltip:
		t.mu.Lock()
		tip := t.tooltip
		t.mu.Unlock()
		copyUTF16Tip(&t.nid.SzTip, tip)
		if t.isShow {
			procShellNotifyIconW.Call(winNIMModify, uintptr(unsafe.Pointer(&t.nid)))
		}
		return 0
	case winWMWindowPosChanging:
		if !t.isShow && t.shouldShow {
			t.ensureShown()
		}
	case winWMClose:
		if t.isShow {
			procShellNotifyIconW.Call(winNIMDelete, uintptr(unsafe.Pointer(&t.nid)))
			t.isShow = false
		}
		procDestroyWindow.Call(hwnd)
		procPostQuitMessage.Call(0)
		return 0
	default:
		if t.taskbarMsg != 0 && msg == t.taskbarMsg && t.shouldShow {
			t.ensureShown()
			return 0
		}
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), wParam, lParam)
	return r
}

func loadWinTrayIcon(ico []byte) uintptr {
	cx, _, _ := procGetSystemMetrics.Call(winSMCXSmIcon)
	cy, _, _ := procGetSystemMetrics.Call(winSMCYSmIcon)
	if cx == 0 {
		cx = 16
	}
	if cy == 0 {
		cy = 16
	}
	frame, ok := selectICOFrame(ico, int(cx))
	if !ok || len(frame) == 0 {
		return 0
	}
	hicon, _, _ := procCreateIconFromResource.Call(
		uintptr(unsafe.Pointer(&frame[0])),
		uintptr(len(frame)),
		1,
		0x00030000,
		cx,
		cy,
		0,
	)
	return hicon
}

func copyUTF16Tip(dst *[128]uint16, text string) {
	for i := range dst {
		dst[i] = 0
	}
	u16, err := windows.UTF16FromString(text)
	if err != nil {
		return
	}
	if len(u16) > len(dst) {
		u16 = u16[:len(dst)]
		u16[len(dst)-1] = 0
	}
	copy(dst[:], u16)
}

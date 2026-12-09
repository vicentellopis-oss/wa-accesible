package main

import (
	"github.com/lxn/win"
	"syscall"
	"unsafe"
)

var (
	user32          = syscall.NewLazyDLL("user32.dll")
	kernel32        = syscall.NewLazyDLL("kernel32.dll")
	pSetHookEx      = user32.NewProc("SetWindowsHookExW")
	pCallNextHook   = user32.NewProc("CallNextHookEx")
	pGetThreadID    = kernel32.NewProc("GetCurrentThreadId")
	escapeHandler   func() bool // returns true if Escape was handled (swallow it)
	altRHandler     func() bool // Alt+R (WM_SYSKEYDOWN never reaches the control)
	keyboardHookRef uintptr
)

const (
	whKeyboard = 2
	vkEscape   = 0x1B
)

func installEscapeHook(h func() bool) {
	escapeHandler = h
	cb := syscall.NewCallback(func(code int, wParam uintptr, lParam uintptr) uintptr {
		// lParam bit 31 set = key release; bit 30 = auto-repeat
		if code >= 0 && wParam == vkEscape && lParam&(1<<31) == 0 && lParam&(1<<30) == 0 {
			if escapeHandler != nil && escapeHandler() {
				return 1
			}
		}
		if code >= 0 && wParam == 'R' && lParam&(1<<31) == 0 && lParam&(1<<30) == 0 && lParam&(1<<29) != 0 {
			if altRHandler != nil && altRHandler() {
				return 1
			}
		}
		r, _, _ := pCallNextHook.Call(keyboardHookRef, uintptr(code), wParam, lParam)
		return r
	})
	tid, _, _ := pGetThreadID.Call()
	keyboardHookRef, _, _ = pSetHookEx.Call(whKeyboard, cb, 0, tid)
	_ = unsafe.Pointer(nil)
}

var pGetGUIThreadInfo = user32.NewProc("GetGUIThreadInfo")
var pGetKeyState = user32.NewProc("GetKeyState")

type guiThreadInfo struct {
	cbSize                                            uint32
	flags                                             uint32
	hwndActive, hwndFocus, hwndCapture, hwndMenuOwner uintptr
	hwndMoveSize, hwndCaret                           uintptr
	rcCaret                                           [4]int32
}

// inMenuMode reports whether a menu (e.g. the context menu) is open on this thread,
// so that Escape closes the menu instead of the chat.
func inMenuMode() bool {
	tid, _, _ := pGetThreadID.Call()
	var gi guiThreadInfo
	gi.cbSize = uint32(unsafe.Sizeof(gi))
	r, _, _ := pGetGUIThreadInfo.Call(tid, uintptr(unsafe.Pointer(&gi)))
	return r != 0 && gi.flags&0xC != 0
}

// muteEnter stops the Windows "ding" a single-line edit plays when Enter is typed in it.
func muteEnter(hwnd win.HWND) {
	var old uintptr
	cb := syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		if msg == win.WM_CHAR && (wp == 0x0D || wp == 0x0A) {
			return 0
		}
		return win.CallWindowProc(old, win.HWND(h), uint32(msg), wp, lp)
	})
	old = win.SetWindowLongPtr(hwnd, win.GWL_WNDPROC, cb)
}

// muteEnterKeepShift is muteEnter for the multi-line message box: Enter alone is swallowed (it sends),
// Shift+Enter goes through and the edit inserts a line break.
func muteEnterKeepShift(hwnd win.HWND) {
	var old uintptr
	cb := syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		if msg == win.WM_CHAR && (wp == 0x0D || wp == 0x0A) {
			shift, _, _ := pGetKeyState.Call(0x10) // VK_SHIFT
			ctrl, _, _ := pGetKeyState.Call(0x11)
			if shift&0x8000 == 0 || ctrl&0x8000 != 0 {
				return 0
			}
		}
		return win.CallWindowProc(old, win.HWND(h), uint32(msg), wp, lp)
	})
	old = win.SetWindowLongPtr(hwnd, win.GWL_WNDPROC, cb)
}

// muteCtrlChar stops a list box's built-in "jump to the item starting with this letter" from
// firing when the letter arrives with Ctrl or Alt held (our own shortcuts, e.g. Ctrl+Mayús+F).
// Letters on their own (with or without Shift) keep jumping; NVDA and app hotkeys use KeyDown,
// which still reaches the app untouched.
func muteCtrlChar(hwnd win.HWND) {
	var old uintptr
	cb := syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		if msg == win.WM_CHAR {
			ctrl, _, _ := pGetKeyState.Call(0x11) // VK_CONTROL
			alt, _, _ := pGetKeyState.Call(0x12)   // VK_MENU
			if ctrl&0x8000 != 0 || alt&0x8000 != 0 {
				return 0
			}
		}
		return win.CallWindowProc(old, win.HWND(h), uint32(msg), wp, lp)
	})
	old = win.SetWindowLongPtr(hwnd, win.GWL_WNDPROC, cb)
}

// muteSpace stops a list box from handling the Space key itself (it re-selects the item and makes
// NVDA announce it again, cutting off what we are saying). KeyDown still reaches the app.
func muteSpace(hwnd win.HWND) {
	var old uintptr
	cb := syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		if (msg == win.WM_CHAR || msg == win.WM_KEYUP) && wp == 0x20 {
			return 0
		}
		return win.CallWindowProc(old, win.HWND(h), uint32(msg), wp, lp)
	})
	old = win.SetWindowLongPtr(hwnd, win.GWL_WNDPROC, cb)
}

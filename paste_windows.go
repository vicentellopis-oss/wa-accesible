package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/lxn/win"
)

var (
	pOpenClipboard    = user32.NewProc("OpenClipboard")
	pCloseClipboard   = user32.NewProc("CloseClipboard")
	pIsClipFormatAvl  = user32.NewProc("IsClipboardFormatAvailable")
	pGetClipboardData = user32.NewProc("GetClipboardData")
	pRegClipFormat    = user32.NewProc("RegisterClipboardFormatW")
	pGlobalLock       = kernel32.NewProc("GlobalLock")
	pGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
	pGlobalSize       = kernel32.NewProc("GlobalSize")
	shell32           = syscall.NewLazyDLL("shell32.dll")
	pDragQueryFile    = shell32.NewProc("DragQueryFileW")
)

const (
	cfDIB        = 8
	cfUnicodeTxt = 13
	cfHDROP      = 15
	cfDIBV5      = 17
)

func clipAvail(f uintptr) bool {
	r, _, _ := pIsClipFormatAvl.Call(f)
	return r != 0
}

func pngFormat() uintptr {
	n, _ := syscall.UTF16PtrFromString("PNG")
	f, _, _ := pRegClipFormat.Call(uintptr(unsafe.Pointer(n)))
	return f
}

// clipKind says what the clipboard holds that we handle ourselves: "img", "files", or "" (let the edit paste its text).
func clipKind() string {
	if clipAvail(cfUnicodeTxt) {
		return ""
	}
	if clipAvail(cfHDROP) {
		return "files"
	}
	if f := pngFormat(); (f != 0 && clipAvail(f)) || clipAvail(cfDIBV5) || clipAvail(cfDIB) {
		return "img"
	}
	return ""
}

func clipBytes(f uintptr) []byte {
	h, _, _ := pGetClipboardData.Call(f)
	if h == 0 {
		return nil
	}
	sz, _, _ := pGlobalSize.Call(h)
	p, _, _ := pGlobalLock.Call(h)
	if p == 0 || sz == 0 {
		return nil
	}
	defer pGlobalUnlock.Call(h)
	out := make([]byte, sz)
	copy(out, unsafe.Slice((*byte)(unsafe.Pointer(p)), int(sz)))
	return out
}

// clipFiles returns the file paths on the clipboard (copied in Explorer).
func clipFiles() []string {
	h, _, _ := pGetClipboardData.Call(cfHDROP)
	if h == 0 {
		return nil
	}
	n, _, _ := pDragQueryFile.Call(h, 0xFFFFFFFF, 0, 0)
	var out []string
	for i := uintptr(0); i < n; i++ {
		l, _, _ := pDragQueryFile.Call(h, i, 0, 0)
		buf := make([]uint16, l+1)
		pDragQueryFile.Call(h, i, uintptr(unsafe.Pointer(&buf[0])), l+1)
		out = append(out, string(utf16.Decode(buf[:l])))
	}
	return out
}

// dibToPNG converts a clipboard DIB (BITMAPINFOHEADER + pixels) to PNG bytes.
func dibToPNG(d []byte) []byte {
	if len(d) < 40 {
		return nil
	}
	hs := int(binary.LittleEndian.Uint32(d[0:]))
	w := int(int32(binary.LittleEndian.Uint32(d[4:])))
	h := int(int32(binary.LittleEndian.Uint32(d[8:])))
	bpp := int(binary.LittleEndian.Uint16(d[14:]))
	comp := binary.LittleEndian.Uint32(d[16:])
	clr := int(binary.LittleEndian.Uint32(d[32:]))
	if hs < 40 || w <= 0 || h == 0 || w > 20000 {
		return nil
	}
	top := false
	if h < 0 {
		h, top = -h, true
	}
	if h > 20000 || (bpp != 24 && bpp != 32) || (comp != 0 && comp != 3) {
		return nil
	}
	off := hs
	if comp == 3 && hs == 40 {
		off += 12
	}
	if bpp <= 8 || clr > 0 && bpp <= 8 {
		off += clr * 4
	}
	stride := ((w*bpp + 31) / 32) * 4
	if len(d) < off+stride*h {
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sy := h - 1 - y
		if top {
			sy = y
		}
		row := d[off+sy*stride:]
		for x := 0; x < w; x++ {
			if bpp == 24 {
				img.SetRGBA(x, y, color.RGBA{row[x*3+2], row[x*3+1], row[x*3], 255})
			} else {
				img.SetRGBA(x, y, color.RGBA{row[x*4+2], row[x*4+1], row[x*4], 255})
			}
		}
	}
	var b bytes.Buffer
	if png.Encode(&b, img) != nil {
		return nil
	}
	return b.Bytes()
}

// clipImageToFile saves the clipboard image as a PNG in the temp folder and returns its path.
func clipImageToFile() string {
	var data []byte
	if f := pngFormat(); f != 0 && clipAvail(f) {
		data = clipBytes(f)
		if len(data) < 8 || string(data[1:4]) != "PNG" {
			data = nil
		}
	}
	if data == nil {
		for _, f := range []uintptr{cfDIBV5, cfDIB} {
			if clipAvail(f) {
				if data = dibToPNG(clipBytes(f)); data != nil {
					break
				}
			}
		}
	}
	if data == nil {
		return ""
	}
	cleanPasted()
	p := filepath.Join(os.TempDir(), "captura-"+time.Now().Format("20060102-150405")+".png")
	if os.WriteFile(p, data, 0o600) != nil {
		return ""
	}
	return p
}

func cleanPasted() {
	m, _ := filepath.Glob(filepath.Join(os.TempDir(), "captura-*.png"))
	for _, f := range m {
		if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) > 24*time.Hour {
			os.Remove(f)
		}
	}
}

// hookPaste intercepts WM_PASTE on an edit control. onPaste gets the kind ("img" or "files") and the
// path(s) read from the clipboard, and returns true if it used them; otherwise the edit pastes normally.
func hookPaste(hwnd win.HWND, onPaste func(kind string, paths []string) bool) {
	var old uintptr
	cb := syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
		if msg == win.WM_PASTE {
			if r, _, _ := pOpenClipboard.Call(h); r != 0 {
				kind := clipKind()
				var paths []string
				switch kind {
				case "img":
					if p := clipImageToFile(); p != "" {
						paths = []string{p}
					}
				case "files":
					paths = clipFiles()
				}
				pCloseClipboard.Call()
				if kind != "" && onPaste(kind, paths) {
					return 0
				}
			}
		}
		return win.CallWindowProc(old, win.HWND(h), uint32(msg), wp, lp)
	})
	old = win.SetWindowLongPtr(hwnd, win.GWL_WNDPROC, cb)
	_ = strings.TrimSpace
}

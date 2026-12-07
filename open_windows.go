package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var pShellExecute = syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW")

func openFile(path string) error {
	op, _ := syscall.UTF16PtrFromString("open")
	p, _ := syscall.UTF16PtrFromString(path)
	r, _, _ := pShellExecute.Call(0, uintptr(unsafe.Pointer(op)), uintptr(unsafe.Pointer(p)), 0, 0, 1)
	if r <= 32 {
		return errors.New("no hay programa asociado o fallo del sistema, código " + itoa(int(r)))
	}
	return nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

var badName = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)

// saveReceived writes a received file to Downloads\WhatsApp accesible and returns its path.
func saveReceived(data []byte, mt, name, kind, id string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, "Downloads", "WhatsApp accesible")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name = strings.TrimSpace(badName.ReplaceAllString(name, "_"))
	if name == "" {
		ext := ".bin"
		switch {
		case strings.HasPrefix(mt, "image/jpeg"):
			ext = ".jpg"
		case strings.HasPrefix(mt, "image/png"):
			ext = ".png"
		case strings.HasPrefix(mt, "image/gif"):
			ext = ".gif"
		case strings.HasPrefix(mt, "image/webp"):
			ext = ".webp"
		case strings.HasPrefix(mt, "video/mp4"):
			ext = ".mp4"
		case strings.HasPrefix(mt, "video/"):
			ext = ".mp4"
		}
		name = time.Now().Format("20060102-150405") + "-" + kind + ext
	}
	base := strings.TrimSuffix(name, filepath.Ext(name))
	ext := filepath.Ext(name)
	path := filepath.Join(dir, name)
	for i := 2; ; i++ {
		if st, err := os.Stat(path); err == nil {
			if st.Size() == int64(len(data)) {
				return path, nil // same file already saved
			}
			path = filepath.Join(dir, base+" ("+itoa(i)+")"+ext)
			continue
		}
		break
	}
	return path, os.WriteFile(path, data, 0o644)
}

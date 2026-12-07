package main

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

//go:embed assets/nvdaControllerClient.dll.gz
var nvdaGZ []byte

var nvdaDLL = func() []byte {
	r, err := gzip.NewReader(bytes.NewReader(nvdaGZ))
	if err != nil {
		return nil
	}
	b, _ := io.ReadAll(r)
	return b
}()

var (
	pSpeak  *syscall.Proc
	pTest   *syscall.Proc
	pCancel *syscall.Proc
)

func initSpeech() {
	dir := dataDir() // not %TEMP%: dropping a DLL there looks like malware to antivirus
	os.MkdirAll(dir, 0o755)
	p := filepath.Join(dir, "nvdaControllerClient.dll")
	if st, err := os.Stat(p); err != nil || st.Size() != int64(len(nvdaDLL)) {
		if os.WriteFile(p, nvdaDLL, 0o644) != nil {
			return
		}
	}
	d, err := syscall.LoadDLL(p)
	if err != nil {
		return
	}
	pSpeak, _ = d.FindProc("nvdaController_speakText")
	pTest, _ = d.FindProc("nvdaController_testIfRunning")
	pCancel, _ = d.FindProc("nvdaController_cancelSpeech")
}

// speak sends text to NVDA. Returns false if NVDA is not running.
func speak(text string) bool {
	if pSpeak == nil || pTest == nil {
		return false
	}
	if r, _, _ := pTest.Call(); r != 0 {
		return false
	}
	u, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return false
	}
	r, _, _ := pSpeak.Call(uintptr(unsafe.Pointer(u)))
	return r == 0
}

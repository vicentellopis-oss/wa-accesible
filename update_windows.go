package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"
)

var pCreateMutex = kernel32.NewProc("CreateMutexW")

// acquireSingleInstance returns false if another copy is already running. When wait is true
// (we were started by the updater) it waits for the old process to exit.
func acquireSingleInstance(wait bool) bool {
	name, _ := syscall.UTF16PtrFromString(`Local\WhatsAppAccesibleSingle`)
	for i := 0; ; i++ {
		h, _, err := pCreateMutex.Call(0, 1, uintptr(unsafe.Pointer(name)))
		if h != 0 && err.(syscall.Errno) != 183 { // 183 = ERROR_ALREADY_EXISTS
			return true // keep the handle for the life of the process
		}
		if h != 0 {
			syscall.CloseHandle(syscall.Handle(h))
		}
		if !wait || i >= 40 {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func updateDir() string { return filepath.Join(dataDir(), "update") }

// installUpdate swaps the running exe for the new one and starts it. Windows lets a running
// exe be renamed, not overwritten. On any failure the old exe is put back.
func installUpdate(newExe, version string, hidden bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	old := exe + ".old"
	os.Remove(old)
	if err := os.Rename(exe, old); err != nil {
		return err
	}
	if err := copyFile(newExe, exe); err != nil {
		os.Remove(exe)
		os.Rename(old, exe)
		return err
	}
	args := []string{"--actualizado=" + version}
	if hidden {
		args = append(args, "--fondo")
	}
	cmd := exec.Command(exe, args...)
	if err := cmd.Start(); err != nil {
		os.Remove(exe)
		os.Rename(old, exe)
		return err
	}
	os.Remove(newExe)
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func cleanupOld() {
	if exe, err := os.Executable(); err == nil {
		os.Remove(exe + ".old")
	}
	os.RemoveAll(updateDir())
}

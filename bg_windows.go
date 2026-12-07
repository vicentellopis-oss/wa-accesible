package main

import (
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	pRegisterHotKey = user32.NewProc("RegisterHotKey")
	pGetMessage     = user32.NewProc("GetMessageW")
	pCreateEvent    = kernel32.NewProc("CreateEventW")
	pOpenEvent      = kernel32.NewProc("OpenEventW")
	pSetEvent       = kernel32.NewProc("SetEvent")
	pWaitObject     = kernel32.NewProc("WaitForSingleObject")
)

const showEventName = `Local\WhatsAppAccesibleShow`

// signalExisting asks the copy that is already running to come to the front.
func signalExisting() bool {
	name, _ := syscall.UTF16PtrFromString(showEventName)
	for i := 0; i < 8; i++ {
		h, _, _ := pOpenEvent.Call(0x0002, 0, uintptr(unsafe.Pointer(name))) // EVENT_MODIFY_STATE
		if h != 0 {
			pSetEvent.Call(h)
			syscall.CloseHandle(syscall.Handle(h))
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return false
}

// watchShowEvent calls f every time another copy is launched.
func watchShowEvent(f func()) {
	name, _ := syscall.UTF16PtrFromString(showEventName)
	h, _, _ := pCreateEvent.Call(0, 0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return
	}
	go func() {
		for {
			r, _, _ := pWaitObject.Call(h, 0xFFFFFFFF)
			if r != 0 {
				return
			}
			f()
		}
	}()
}

// hotkeyCands are tried in order; every free one is registered, so any of them brings the app back.
var hotkeyCands = []struct {
	name string
	mods uintptr
}{
	{"Windows Mayús W", 0x4 | 0x8},
	{"Control Alt W", 0x2 | 0x1},
	{"Control Alt Mayús W", 0x2 | 0x1 | 0x4},
	{"Windows Alt W", 0x8 | 0x1},
	{"Control Windows W", 0x2 | 0x8},
}

// watchHotkey registers the global shortcuts that are free. It returns the names of those registered.
func watchHotkey(f func()) []string {
	ok := make(chan []string, 1)
	go func() {
		runtime.LockOSThread()
		const noRepeat = 0x4000
		var got []string
		for i, c := range hotkeyCands {
			r, _, _ := pRegisterHotKey.Call(0, uintptr(i+1), c.mods|noRepeat, 'W')
			if r != 0 {
				got = append(got, c.name)
			}
		}
		ok <- got
		if len(got) == 0 {
			return
		}
		var msg [64]byte
		for {
			g, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
			if int32(g) <= 0 {
				return
			}
			if *(*uint32)(unsafe.Pointer(&msg[8])) == 0x0312 {
				f()
			}
		}
	}()
	return <-ok
}

package main

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

var pMci = winmm.NewProc("mciSendStringW")

func mci(cmd string) error {
	p, _ := syscall.UTF16PtrFromString(cmd)
	r, _, _ := pMci.Call(uintptr(unsafe.Pointer(p)), 0, 0, 0)
	if r != 0 {
		return errors.New(cmd + ": " + mciErrText(r))
	}
	return nil
}

// recStart opens the default microphone and records 16 kHz mono 16-bit PCM.
func mciRecStart() error {
	mci("close grab")
	if err := mci("open new type waveaudio alias grab"); err != nil {
		return err
	}
	for _, c := range []string{
		"set grab time format ms",
		"set grab format tag pcm",
		"set grab channels 1",
		"set grab samplespersec 16000",
		"set grab bytespersec 32000",
		"set grab alignment 2",
		"set grab bitspersample 16",
	} {
		if err := mci(c); err != nil {
			mci("close grab")
			return err
		}
	}
	if err := mci("record grab"); err != nil {
		mci("close grab")
		return err
	}
	return nil
}

// recStop stops recording and returns the WAV bytes.
func mciRecStop() ([]byte, error) {
	tmp := filepath.Join(dataDir(), "grabacion.wav")
	os.Remove(tmp)
	mci("stop grab")
	err := mci(`save grab "` + tmp + `"`)
	mci("close grab")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(tmp)
	os.Remove(tmp)
	return b, err
}

func mciRecCancel() {
	mci("stop grab")
	mci("close grab")
}

var voiceBuf []byte

// playVoice plays a WAV (interrupting anything playing).
func playVoice(w []byte) bool {
	if len(w) == 0 {
		return false
	}
	if outWanted != "" && playOnChosenDevice(w) {
		return true
	}
	voiceBuf = w
	r, _, _ := pPlaySoundW.Call(uintptr(unsafe.Pointer(&voiceBuf[0])), 0, 0x4|0x1|0x2)
	return r != 0
}

func stopVoice() {
	stopOut()
	pPlaySoundW.Call(0, 0, 0)
}

var useWave bool

// recStart tries the waveIn API first, then MCI. The error carries the real Windows codes.
func recStart() error {
	err1 := waveStart()
	if err1 == nil {
		useWave = true
		return nil
	}
	err2 := mciRecStart()
	if err2 == nil {
		useWave = false
		return nil
	}
	return errors.New(err1.Error() + ". MCI: " + err2.Error())
}

func recStop() ([]byte, error) {
	if useWave {
		return waveStop()
	}
	return mciRecStop()
}

func recCancel() {
	if useWave {
		waveCancel()
		return
	}
	mciRecCancel()
}

// MCI file playback (DirectShow): mp3, m4a/aac, wma, wav... whatever Windows can decode.
func mciPlayFile(path string) error {
	mci("close aud")
	if err := mci(`open "` + path + `" type mpegvideo alias aud`); err != nil {
		return err
	}
	if err := mci("play aud"); err != nil {
		mci("close aud")
		return err
	}
	return nil
}

func mciStopFile() {
	mci("stop aud")
	mci("close aud")
}

// mciFileMode returns "playing", "stopped", ... or "" if nothing is open.
func mciFileMode() string {
	p, _ := syscall.UTF16PtrFromString("status aud mode")
	var buf [64]uint16
	r, _, _ := pMci.Call(uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&buf[0])), 64, 0)
	if r != 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}

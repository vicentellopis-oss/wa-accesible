package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// The manifest is signed with Ed25519; only this public key is trusted, so even a compromised
// web server cannot make clients install a different program.
const updatePubKeyB64 = "NIoYDfd1vyVeS57yfWXPQWv/Zv1MmVrLdd/0ReyyyFI="


type manifest struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Exe     string `json:"exe"`
}

func versionGreater(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func httpGet(c *http.Client, url string, max int64) ([]byte, error) {
	resp, err := c.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, max))
}

// fetchManifest downloads and verifies the signed manifest.
func fetchManifest(base string, pub ed25519.PublicKey) (*manifest, error) {
	c := &http.Client{Timeout: 15 * time.Second}
	mb, err := httpGet(c, base+"manifest.json", 64<<10)
	if err != nil {
		return nil, err
	}
	sb, err := httpGet(c, base+"manifest.sig", 4<<10)
	if err != nil {
		return nil, err
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sb)))
	if err != nil || !ed25519.Verify(pub, mb, sig) {
		return nil, errors.New("firma no válida")
	}
	var m manifest
	if err := json.Unmarshal(mb, &m); err != nil {
		return nil, err
	}
	if m.Version == "" || m.SHA256 == "" || m.Size <= 0 || m.Size > 200<<20 || m.Exe == "" || strings.ContainsAny(m.Exe, "/\\") {
		return nil, errors.New("manifiesto incompleto")
	}
	return &m, nil
}

// downloadVerified downloads the exe to dst and checks size and SHA-256 against the signed manifest.
func downloadVerified(base string, m *manifest, dst string) error {
	c := &http.Client{Timeout: 5 * time.Minute}
	b, err := httpGet(c, base+m.Exe, m.Size+1)
	if err != nil {
		return err
	}
	if int64(len(b)) != m.Size {
		return errors.New("tamaño distinto al del manifiesto")
	}
	h := sha256.Sum256(b)
	if !strings.EqualFold(hex.EncodeToString(h[:]), m.SHA256) {
		return errors.New("hash distinto al del manifiesto")
	}
	if len(b) < 2 || b[0] != 'M' || b[1] != 'Z' {
		return errors.New("no es un ejecutable de Windows")
	}
	return os.WriteFile(dst, b, 0o755)
}

func pubKey() ed25519.PublicKey {
	b, _ := base64.StdEncoding.DecodeString(updatePubKeyB64)
	return ed25519.PublicKey(b)
}

// checkForUpdate returns the path of a verified, downloaded newer exe, or "" if there is none.
func checkForUpdate(current, dir, have string) (string, string, error) {
	m, err := fetchManifest(updateBase, pubKey())
	if err != nil {
		return "", "", err
	}
	if !versionGreater(m.Version, current) {
		return "", "", nil
	}
	if m.Version == have {
		return "", m.Version, nil
	}
	os.MkdirAll(dir, 0o700)
	dst := dir + string(os.PathSeparator) + "nuevo-" + m.Version + ".exe"
	if err := downloadVerified(updateBase, m, dst); err != nil {
		return "", "", err
	}
	return dst, m.Version, nil
}

var updateBase = "https://conecta.vicentellopis.es/wa-update/pub/"

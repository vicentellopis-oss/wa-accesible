package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

// Account is one linked WhatsApp account. The first one keeps the original data folder, so
// nothing has to be migrated or linked again; the others live in cuentas\N.
type Account struct {
	ID      int    `json:"id"`
	Name    string `json:"nombre"`
	Dir     string `json:"-"`
	Stealth bool   `json:"sigilo"`
	Always  bool   `json:"siempre_en_linea"`
}

type accountFile struct {
	Active   int       `json:"activa"`
	Accounts []Account `json:"cuentas"`
}

var acctMu sync.Mutex

func accountsPath() string { return filepath.Join(dataDir(), "cuentas.json") }

func accountDir(id int) string {
	if id == 1 {
		return dataDir()
	}
	d := filepath.Join(dataDir(), "cuentas", strconv.Itoa(id))
	os.MkdirAll(d, 0o700)
	return d
}

func loadAccounts() accountFile {
	var f accountFile
	if b, err := os.ReadFile(accountsPath()); err == nil {
		json.Unmarshal(b, &f)
	}
	if len(f.Accounts) == 0 {
		f.Accounts = []Account{{ID: 1, Name: "Cuenta 1"}}
		f.Active = 1
	}
	for i := range f.Accounts {
		f.Accounts[i].Dir = accountDir(f.Accounts[i].ID)
		if f.Accounts[i].Name == "" {
			f.Accounts[i].Name = "Cuenta " + strconv.Itoa(f.Accounts[i].ID)
		}
	}
	ok := false
	for _, a := range f.Accounts {
		if a.ID == f.Active {
			ok = true
		}
	}
	if !ok {
		f.Active = f.Accounts[0].ID
	}
	return f
}

func (f *accountFile) save() {
	acctMu.Lock()
	defer acctMu.Unlock()
	b, _ := json.MarshalIndent(f, "", " ")
	os.WriteFile(accountsPath(), b, 0o600)
}

func (f *accountFile) nextID() int {
	n := 1
	for _, a := range f.Accounts {
		if a.ID >= n {
			n = a.ID + 1
		}
	}
	return n
}

// wantOnline: stealth never shows online; Always also shows online in the background;
// otherwise online only while the window is visible.
func (a *Account) wantOnline(hidden bool) bool {
	if a.Stealth {
		return false
	}
	return a.Always || !hidden
}

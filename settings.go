package main

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type settings struct {
	ReadSent      bool     `json:"leer_enviado"`
	Sounds        bool     `json:"sonidos"`
	StatusVoice   bool     `json:"avisar_estado"`
	ViewVoice     bool     `json:"avisar_vistas_estado"`
	StatusPriv    int      `json:"privacidad_estado"` // 0 como en el móvil, 1 excepto, 2 solo con
	StatusList    []string `json:"lista_privacidad_estado"`
	FontSize      int      `json:"tamano_letra"`
	Typing        bool     `json:"avisar_escribiendo"`
	OnlineBG      bool     `json:"en_linea_segundo_plano"`
	ReadInvisible bool     `json:"lectura_invisible"`
	Balloon       bool     `json:"globo_segundo_plano"`
	VerbalBG      bool     `json:"verbalizar_segundo_plano"`
	YTMusic       bool     `json:"youtube_musica"`
	BGText        bool     `json:"texto_segundo_plano"`
	NotifyV       int      `json:"modo_aviso_v"` // 0 unset, else mode+1
	MicName       string   `json:"microfono"`    // "" = Windows default
	OutName       string   `json:"salida_audio"`
	PlaySpeed     int      `json:"velocidad_notas"` // percent, 0 = 100
	CamName       string   `json:"camara"`          // "" = first camera
	CamFlip       bool     `json:"camara_volteada"`
	SendReceipts  bool     `json:"enviar_lecturas"`
	ServerKey     string   `json:"clave_servidor"` // para notas programadas; se pega desde el móvil
}

func dataDir() string {
	d, _ := os.UserConfigDir()
	d = filepath.Join(d, "WhatsAppAccesible")
	os.MkdirAll(d, 0o700)
	return d
}

func loadSettings() settings {
	s := settings{SendReceipts: true, ReadSent: true, Sounds: true, StatusVoice: false, FontSize: 11, Typing: true, Balloon: true, VerbalBG: true, YTMusic: true}
	if b, err := os.ReadFile(filepath.Join(dataDir(), "ajustes.json")); err == nil {
		json.Unmarshal(b, &s)
	}
	if s.FontSize < 9 || s.FontSize > 28 {
		s.FontSize = 11
	}
	return s
}

func (s settings) save() {
	b, _ := json.Marshal(s)
	os.WriteFile(filepath.Join(dataDir(), "ajustes.json"), b, 0o600)
}

// notifyMode: 0 count only, 1 count and who, 2 count, who and text.
func (s settings) notifyMode() int {
	if s.NotifyV > 0 {
		return s.NotifyV - 1
	}
	if s.BGText {
		return 2
	}
	return 1
}

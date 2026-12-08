package main

// Miniatura incrustada de fotos y vídeos (0.44/0.84): el JPEGThumbnail que
// WhatsApp mete en el propio mensaje, servido sin descargar el archivo.

import (
	"errors"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// ThumbBytes devuelve la miniatura JPEG incrustada de una foto o vídeo
// (mensaje o estado). Error si no la hay o el archivo no está.
func (w *WA) ThumbBytes(id string) ([]byte, error) {
	var pb []byte
	var kind string
	if err := w.db.QueryRow(`SELECT proto, kind FROM media WHERE id=?`, id).Scan(&pb, &kind); err != nil || len(pb) == 0 {
		return nil, errors.New("no está el archivo")
	}
	switch kind {
	case "image":
		var m waE2E.ImageMessage
		if proto.Unmarshal(pb, &m) == nil && len(m.GetJPEGThumbnail()) > 0 {
			return m.GetJPEGThumbnail(), nil
		}
	case "video":
		var m waE2E.VideoMessage
		if proto.Unmarshal(pb, &m) == nil && len(m.GetJPEGThumbnail()) > 0 {
			return m.GetJPEGThumbnail(), nil
		}
	}
	return nil, errors.New("sin miniatura")
}

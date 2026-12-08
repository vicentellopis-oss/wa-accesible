package main

// Diálogo con la miniatura incrustada de una foto o vídeo de estado (0.84):
// no baja el archivo; la completa solo si la pide con el botón.

import (
	"bytes"
	"image/jpeg"
	"strings"

	"github.com/lxn/walk"
	. "github.com/lxn/walk/declarative"
)

func showStatusThumb(owner walk.Form, r statusRow, thumb []byte, say func(string), openFull func(), react func(), reply func()) {
	defer func() {
		if msg := recovered("miniatura de estado"); msg != "" {
			say(msg)
		}
	}()
	img, err := jpeg.Decode(bytes.NewReader(thumb))
	if err != nil {
		openFull()
		return
	}
	bmp, err := walk.NewBitmapFromImageForDPI(img, 96)
	if err != nil {
		openFull()
		return
	}
	defer bmp.Dispose()
	var dlg *walk.Dialog
	var iv *walk.ImageView
	var fullBtn, reactBtn, replyBtn, closeBtn *walk.PushButton
	desc := "Miniatura del estado de " + r.Name
	if strings.TrimSpace(r.Text) != "" {
		desc += ". " + r.Text
	}
	say(desc + ". Botones: abrir tamaño completo, reaccionar, responder, cerrar")
	_, _ = Dialog{
		AssignTo: &dlg, Title: "Estado de " + r.Name, MinSize: Size{Width: 420, Height: 420},
		Layout:   VBox{},
		Children: []Widget{
			ImageView{AssignTo: &iv, Image: bmp, Mode: ImageViewModeZoom, MinSize: Size{Width: 340, Height: 260}, Accessibility: Accessibility{Name: desc}},
			PushButton{AssignTo: &fullBtn, Text: "Abrir tamaño completo", Accessibility: Accessibility{Name: "Abrir tamaño completo"}, OnClicked: func() { dlg.Accept(); openFull() }},
			PushButton{AssignTo: &reactBtn, Text: "Reaccionar", Accessibility: Accessibility{Name: "Reaccionar al estado"}, OnClicked: func() { dlg.Accept(); react() }},
			PushButton{AssignTo: &replyBtn, Text: "Responder", Accessibility: Accessibility{Name: "Responder al estado"}, OnClicked: func() { dlg.Accept(); reply() }},
			PushButton{AssignTo: &closeBtn, Text: "Cerrar", Accessibility: Accessibility{Name: "Cerrar"}, OnClicked: func() { dlg.Cancel() }},
		},
	}.Run(owner)
}

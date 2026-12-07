# WhatsApp accesible

Cliente de WhatsApp para Windows, ligero y pensado para lectores de pantalla (NVDA). Se maneja con Tab, Enter y flechas, sin comandos que aprender, y habla con NVDA directamente.

Windows client for WhatsApp designed for screen readers (NVDA). Keyboard-first, small, one single .exe.

Es un cliente no oficial, hecho por y para uso personal de su autor. No está afiliado a WhatsApp ni a Meta. El uso de clientes no oficiales puede incumplir las condiciones de WhatsApp; úsalo bajo tu responsabilidad.

## Qué hace

- Chats, grupos, archivados, búsqueda y chat nuevo.
- Notas de voz (grabar, enviar y escuchar con velocidad 1x, 1,5x y 2x) y adjuntos.
- Avisos hablados con NVDA, sin recibos de lectura (no envía los "azules").
- Llamadas de voz (experimental).
- Actualización con aviso, firmada.

## Compilar

Hace falta Go (versión de `go.mod`). Desde Linux o Windows:

```
GOFLAGS=-mod=mod GOOS=windows GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags "-H windowsgui -s -w -buildid=" -o WhatsAppAccesible.exe .
```

GitHub Actions compila lo mismo en cada cambio (`.github/workflows/build.yml`).

## Datos y privacidad

Ver [PRIVACY.md](PRIVACY.md). En resumen: el programa solo habla con los servidores de WhatsApp y, para avisar de versiones nuevas, con `conecta.vicentellopis.es`. No envía datos a nadie más. Las sesiones y mensajes se guardan solo en tu equipo, en `%APPDATA%\WhatsAppAccesible`.

## Code signing policy

Pendiente de aprobación. Cuando se apruebe, aquí irá: "Free code signing provided by SignPath.io, certificate by SignPath Foundation", los roles del equipo (autores, revisores y aprobadores) y el enlace a la política de privacidad. Ver [CODE_SIGNING.md](CODE_SIGNING.md).

## Licencia y componentes

MIT para el código propio (`LICENSE`). Componentes de terceros:

- [whatsmeow](https://github.com/tulir/whatsmeow), MPL-2.0.
- `third_party/voip`: copia modificada de [whatsmeow-voip](https://github.com/w3nder/whatsmeow-voip), MIT (ver `third_party/voip/LICENSE`). La parte de Opus se sustituye por una versión en Go puro sobre [opus-go](https://github.com/kazzmir/opus-go).
- [lxn/walk](https://github.com/lxn/walk) y lxn/win, BSD-3-Clause.
- NVDA Controller Client (`assets/`), LGPL-2.1, de NV Access. Licencia incluida en `assets/`.
- modernc.org/sqlite, BSD-3-Clause.

Repositorio: https://github.com/vicentellopis-oss/wa-accesible

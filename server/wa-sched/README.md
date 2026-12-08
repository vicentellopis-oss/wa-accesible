# wa-sched

Servicio opcional para enviar mensajes de WhatsApp programados aunque el PC esté apagado. Es un cliente de dispositivo vinculado propio (whatsmeow) con una cola SQLite y una API HTTPS con token. Lo maneja un bot de Telegram (o cualquier cliente HTTP) propio; el cliente de Windows no lo usa.

Optional service that sends scheduled WhatsApp messages while your PC is off. It is its own linked device (whatsmeow) with a SQLite queue and a token-protected HTTPS API. It is driven by your own Telegram bot (or any HTTP client); the Windows client does not use it.

## Qué hay que saber / What to know
- Cliente no oficial: WhatsApp puede limitar o bloquear cuentas. Úsalo con pocos mensajes y bajo tu responsabilidad.
- El servidor guarda la sesión de WhatsApp y los textos pendientes en `/var/lib/wa-sched` (permisos 700). No lo copies a repositorios ni a la nube.
- No registra textos ni números de teléfono.
- Mensajes con más de 15 minutos de retraso no se envían (caducan) y el cliente avisa.

## Instalación (Linux con systemd, como root)
1. Compila: `cd server/wa-sched && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o wa-sched .`
2. `sh install.sh` (crea el usuario `wasched`, copia el binario y la unidad de systemd; no arranca el servicio).
3. Vincula una vez, con el código de teléfono (sin QR). El número se lee de la variable `WA_PHONE` o del terminal y nunca se guarda:
   `read -r -s -p "Numero: " WA_PHONE; export WA_PHONE; echo; sudo -E -u wasched /usr/local/bin/wa-sched -data /var/lib/wa-sched pair; unset WA_PHONE`
   En el móvil: WhatsApp > Dispositivos vinculados > Vincular un dispositivo > Vincular con el número de teléfono.
4. `systemctl enable --now wa-sched`. Escucha solo en `127.0.0.1:8742`.
5. Pon un proxy con TLS delante (`nginx-snippet.conf` o `Caddyfile-snippet.txt`). Sin TLS el token viajaría en claro: el cliente exige `https://`.
6. Enlaza tu cliente (por ejemplo el bot): `sudo -u wasched /usr/local/bin/wa-sched -data /var/lib/wa-sched enroll` imprime un PIN de 8 cifras de un solo uso (10 minutos, 5 intentos). Se cambia por HTTPS con `POST /v1/enroll` por un token de 256 bits; el servidor solo guarda su hash.

## Operación
- `wa-sched status` muestra sesión y pendientes.
- Si desvinculas el servidor desde el móvil, el estado pasa a `loggedout` y el cliente lo avisa. Borra `sesion.db` y repite el paso 3.
- Revocar clientes: `sqlite3 /var/lib/wa-sched/cola.db "DELETE FROM tokens"`.

## API (todas con `Authorization: Bearer <token>` salvo enroll)
`POST /v1/enroll {pin,device}`, `GET /v1/status`, `GET /v1/sched`, `POST /v1/sched {chat,name,text,at}`, `DELETE /v1/sched/{id}`.

## Auditoría y límites
- `wa-sched tokens` lista los tokens (id de 8 caracteres, alta, último uso, IP, programados y enviados por día); `wa-sched revoke ID` y `wa-sched revoke-all` los revocan.
- Límite de ritmo por token y hora (`-rate`, 30 por defecto). Alertas con prefijo ALERTA en el log y, opcionalmente, mediante `-notify programa` (ver `notify-telegram.sh`; sus credenciales viven en `/etc/wa-sched/telegram.env`, nunca en el repositorio).
- El texto de cada mensaje se borra al enviarse, fallar, caducar o cancelarse. No se registran textos ni números.

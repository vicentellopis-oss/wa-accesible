#!/bin/sh
# Recibe el aviso como único argumento (sin textos ni números de mensajes). Lee el bot de /etc/wa-sched/telegram.env:
#   TG_BOT=<token del bot>   TG_CHAT=<id del chat>      (fichero root:wasched 640; NUNCA por chat ni en repositorios)
# Si el fichero no existe, no hace nada.
[ -r /etc/wa-sched/telegram.env ] || exit 0
. /etc/wa-sched/telegram.env
[ -n "${TG_BOT:-}" ] && [ -n "${TG_CHAT:-}" ] || exit 0
curl -s -m 8 "https://api.telegram.org/bot${TG_BOT}/sendMessage" --data-urlencode "chat_id=${TG_CHAT}" --data-urlencode "text=$1" >/dev/null 2>&1 || true

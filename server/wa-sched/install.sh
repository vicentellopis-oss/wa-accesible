#!/bin/sh
# Instala wa-sched (como root). No arranca el servicio: primero hay que vincular (paso 2 de LEEME-INSTALAR.txt).
set -eu
[ "$(id -u)" = 0 ] || { echo "Ejecuta como root"; exit 1; }
cd "$(dirname "$0")"
id wasched >/dev/null 2>&1 || useradd --system --home-dir /var/lib/wa-sched --shell /usr/sbin/nologin wasched
install -d -o wasched -g wasched -m 700 /var/lib/wa-sched
install -m 755 wa-sched /usr/local/bin/wa-sched
install -m 644 wa-sched.service /etc/systemd/system/wa-sched.service
systemctl daemon-reload
echo "Instalado. Siguiente: vincular (paso 2) y luego: systemctl enable --now wa-sched"

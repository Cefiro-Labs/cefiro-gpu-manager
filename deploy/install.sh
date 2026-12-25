#!/bin/sh
# Installs Cefiro GPU Manager without Docker, as a systemd service.
#
# Download cefiro-gpu-manager-VERSION-linux-amd64.tar.gz from the releases, and as root:
#   tar -xzf cefiro-gpu-manager-*-linux-amd64.tar.gz
#   cefiro-gpu-manager-*-linux-amd64/install.sh
# To build those files instead:
#   docker build --platform linux/amd64 --target native --output bin .
#
# It only copies files and starts the service: it never touches the card.
set -eu

app=/opt/cefiro-gpu-manager
conf=/etc/cefiro-gpu-manager/web.env
data=/var/lib/cefiro-gpu-manager
unit=cefiro-gpu-manager.service
unit_file=/etc/systemd/system/$unit

# Spanish first, then English.
say() { printf '%s\n%s\n\n' "$1" "$2"; }
die() {
	printf '\n%s\n%s\n' "$1" "$2" >&2
	exit 1
}

usage() {
	cat <<'END'
install.sh [install] [--listen IP:PORT] [--from DIR]
install.sh uninstall [--keep-boot]

  --listen     Dónde responde. Por defecto 127.0.0.1:8650, solo desde el propio equipo.
               Where it answers. 127.0.0.1:8650 by default, only from the machine itself.
  --from       Carpeta con los ficheros. Por defecto, la de este script.
               Folder with the files. By default, the one this script is in.
  --keep-boot  Desinstala la app web, pero deja lo que Cefiro hace al arrancar.
               Uninstall the web app, but leave what Cefiro does at boot.

Volver a ejecutarlo actualiza la app y conserva la configuración.
Running it again updates the app and keeps the configuration.
END
}

check_machine() {
	[ "$(id -u)" = 0 ] || die "Ejecútalo como root." "Run it as root."
	if command -v midclt >/dev/null 2>&1; then
		die "Esto es TrueNAS, que borra lo instalado a mano en cada actualización. Usa deploy/truenas-compose.yaml." \
			"This is TrueNAS, which wipes what is installed by hand on every update. Use deploy/truenas-compose.yaml."
	fi
	[ -d /run/systemd/system ] || die "Este sistema no usa systemd (¿Unraid?). Usa la versión de Docker." \
		"This system does not use systemd (Unraid?). Use the Docker version."
}

# replace SRC DST MODE: never leaves half a file, and works while the old one runs.
replace() {
	install -m "$3" "$1" "$2.new"
	mv -f "$2.new" "$2"
}

# answers asks the running service, with the address and protocol it really uses.
answers() {
	pid=$(systemctl show -p MainPID --value "$unit")
	[ "${pid:-0}" != 0 ] && grep -z -E '^CEFIRO_GPU_MANAGER_(LISTEN|TLS)=' "/proc/$pid/environ" 2>/dev/null |
		xargs -0 sh -c 'exec env "$@" "$0" health' "$app/bin/cefiro-gpu-manager" 2>/dev/null
}

do_install() {
	check_machine
	for f in cefiro-gpu-manager igsc 7zzs "$unit"; do
		[ -f "$from/$f" ] || die "Falta $from/$f. Las primeras líneas de este script explican cómo crear los ficheros." \
			"$from/$f is missing. The first lines of this script explain how to build the files."
	done
	version=$("$from/cefiro-gpu-manager" version) || die "Cefiro no arranca en este equipo ($(uname -m)): ¿es de otra arquitectura?" \
		"Cefiro does not start on this machine ($(uname -m)): is it for another architecture?"
	if systemd-detect-virt --quiet --container; then
		say "Aviso: esto parece un contenedor (LXC). Cefiro tiene que instalarse en el equipo que tiene la tarjeta." \
			"Note: this looks like a container (LXC). Cefiro has to be installed on the machine that holds the card."
	fi

	mkdir -p "$app/bin"
	for f in cefiro-gpu-manager igsc 7zzs; do replace "$from/$f" "$app/bin/$f" 0755; done
	[ ! -d "$from/licenses" ] || cp -R "$from/licenses" "$app/"
	replace "$from/$unit" "$unit_file" 0644
	# Under SELinux systemd only runs programs that carry the right label.
	if command -v restorecon >/dev/null 2>&1; then restorecon -R "$app" "$unit_file" || true; fi

	mkdir -p "$(dirname "$conf")"
	if [ ! -f "$conf" ]; then
		(umask 077 && cat >"$conf" <<END) || exit 1
# Cefiro GPU Manager. Después de cambiar algo / after changing something: systemctl restart cefiro-gpu-manager
CEFIRO_GPU_MANAGER_LISTEN=127.0.0.1:8650
# Solo mirar / look only:
#CEFIRO_GPU_MANAGER_READONLY=1
# HTTPS con certificado propio / with its own certificate:
#CEFIRO_GPU_MANAGER_TLS=1
# Firmware y drivers nuevos / new firmware and drivers: auto, notify, off
#CEFIRO_GPU_MANAGER_DOWNLOADS=notify
# 10 caracteres o más. Solo cuenta cuando cambia: una puesta en la web vale hasta entonces.
# 10 characters or more. It only counts when it changes: one set in the web page stands until then.
#CEFIRO_GPU_MANAGER_PASSWORD=
END
	fi
	if [ -n "$listen" ]; then
		(umask 077 && { grep -v '^CEFIRO_GPU_MANAGER_LISTEN=' "$conf" || true; echo "CEFIRO_GPU_MANAGER_LISTEN=$listen"; } >"$conf.new")
		mv -f "$conf.new" "$conf"
	fi

	since=$(date '+%Y-%m-%d %H:%M:%S')
	systemctl daemon-reload
	systemctl --quiet enable "$unit"
	say "Arrancando Cefiro $version. Si estaba escribiendo firmware, antes termina." \
		"Starting Cefiro $version. If it was writing firmware, it finishes first."
	systemctl restart "$unit"
	tries=0
	until answers; do
		tries=$((tries + 1))
		[ "$tries" -lt 20 ] || die "Cefiro no responde. Mira el motivo con: journalctl -u cefiro-gpu-manager -n 50" \
			"Cefiro does not answer. See why with: journalctl -u cefiro-gpu-manager -n 50"
		sleep 1
	done
	journalctl -u "$unit" --since "$since" -o cat | grep -i 'password for' && echo

	address=$(sed -n 's/^CEFIRO_GPU_MANAGER_LISTEN=//p' "$conf" | tail -n 1)
	[ -n "$address" ] || address=127.0.0.1:8650
	port=${address##*:}
	scheme=http
	tls=$(sed -n 's/^CEFIRO_GPU_MANAGER_TLS=//p' "$conf" | tail -n 1 | tr '[:upper:]' '[:lower:]' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')
	case $tls in 1 | true | yes | on) scheme=https ;; esac
	case $address in
	127.* | localhost:* | '[::1]':*)
		say "Cefiro funciona, y solo responde desde este equipo. Desde tu ordenador:" \
			"Cefiro is running, and only answers from this machine. From your computer:"
		printf '  ssh -L %s:localhost:%s root@%s\n  %s://localhost:%s\n\n' "$port" "$port" "$(hostname)" "$scheme" "$port"
		say "Para entrar desde tu red: install.sh --listen IP-DE-ESTE-EQUIPO:$port. Quien entre en Cefiro es root aquí: nunca lo abras a internet." \
			"To reach it from your network: install.sh --listen THIS-MACHINE-IP:$port. Whoever gets into Cefiro is root here: never open it to the internet."
		;;
	*)
		say "Cefiro funciona en $address. Quien entre en Cefiro es root en este equipo: nunca lo abras a internet." \
			"Cefiro is running on $address. Whoever gets into Cefiro is root on this machine: never open it to the internet."
		;;
	esac
	say "Trae su propio igsc 1.4.2, la herramienta de Intel que escribe el firmware, en $app/bin. Si ya tenías uno, sigue como estaba." \
		"It brings its own igsc 1.4.2, Intel's tool to write the firmware, in $app/bin. If you already had one, it stays as it was."
}

do_uninstall() {
	check_machine
	if [ "$keep_boot" = no ]; then
		for f in /etc/systemd/system/cefiro-gpu-manager-provision.service /etc/modules-load.d/cefiro-gpu-manager.conf /etc/modprobe.d/cefiro-gpu-manager.conf \
			/etc/initramfs-tools/scripts/init-top/00-cefiro-gpu-manager /usr/lib/dracut/modules.d/90cefiro-gpu-manager /usr/local/sbin/cefiro-gpu-manager-bind; do
			[ ! -e "$f" ] || die "Cefiro prepara la tarjeta en cada arranque ($f). Quítalo primero en la página Arranque de la app: elige «En el host, entera» para cada tarjeta, quita las reservas antiguas si avisa de ellas y quita el servicio de arranque. O usa --keep-boot para conservarlo. No se ha desinstalado nada." \
				"Cefiro sets up the card at every boot ($f). Remove that first on the Boot page of the app: choose \"On the host, whole\" for each card, remove the old reservations if it warns about them, and remove the boot service. Or use --keep-boot to keep it. Nothing was uninstalled."
		done
	fi
	say "Parando Cefiro. Si está escribiendo firmware, antes termina." "Stopping Cefiro. If it is writing firmware, it finishes first."
	if [ -f "$unit_file" ]; then systemctl --quiet disable --now "$unit"; fi
	rm -f "$unit_file"
	rm -rf "$app"
	systemctl daemon-reload
	say "Desinstalado. La configuración y las copias de seguridad de la tarjeta siguen en $data y $conf; si no las quieres, bórralas tú." \
		"Uninstalled. The configuration and the card's backups are still in $data and $conf; if you do not want them, delete them yourself."
}

action=install listen='' keep_boot=no
from=$(cd "$(dirname "$0")" && pwd)
case ${1-} in install | uninstall) action=$1 && shift ;; esac
while [ $# -gt 0 ]; do
	case $1 in
	--listen | --from)
		[ $# -ge 2 ] || die "Falta el valor de $1." "$1 needs a value."
		if [ "$1" = --from ]; then from=$2; else listen=$2; fi
		shift
		;;
	--keep-boot) keep_boot=yes ;;
	-h | --help) usage && exit ;;
	*) usage >&2 && exit 2 ;;
	esac
	shift
done
# It ends up in a file that systemd reads: an address, a port and nothing else.
if [ -n "$listen" ] && ! expr "x$listen" : 'x[]A-Za-z0-9.:[-]*:[0-9][0-9]*$' >/dev/null; then
	die "--listen espera IP:PUERTO, por ejemplo 192.168.1.10:8650." "--listen expects IP:PORT, for example 192.168.1.10:8650."
fi
"do_$action"

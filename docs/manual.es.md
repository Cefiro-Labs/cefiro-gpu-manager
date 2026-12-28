# Manual de Cefiro GPU Manager

Panel web para las **Intel Arc Pro B50, B60, B65, B65 Super y B70** en Linux. Se ejecuta en un contenedor de Docker y
gestiona el host donde está la tarjeta. [English](manual.md)

No depende de ningún hipervisor. Reconoce las máquinas de Proxmox, libvirt (virt-manager, Cockpit), TrueNAS y Unraid,
y de cualquier otro basado en QEMU, como Incus, las que estén encendidas.

- **Firmware:** perfiles ya hechos (máxima flexibilidad, más nueva, estable) o a medida, con cada una de las cuatro piezas
  por separado. Te dice antes qué ganas y qué pierdes. Reconoce la FWDATA «golden» de la B50, la de 24 particiones, por su
  huella y la protege, también de `fwupd`.
- **Descargas:** busca cada día si hay firmware nuevo, comprueba quién lo firma y baja lo que encaja con tus tarjetas,
  también el driver para las VM con Windows. Nunca lo instala ni lo escribe por su cuenta. Se puede apagar.
- **Particiones (SR-IOV):** reparte la memoria y el tiempo de GPU entre tus máquinas virtuales, desde un ejemplo o a mano.
- **Arranque:** decide si la tarjeta se queda en el host (`xe`), se reparte, se reserva entera para una VM
  (`vfio-pci`) o no la toca nadie, y qué opciones del kernel le convienen a cada caso. Se aplica al reiniciar y siempre se
  puede volver atrás.
- **Monitor:** temperatura, consumo, frecuencia, ventilador, memoria y uso por motor y por partición. También
  en `/metrics` para Prometheus. En otra pestaña, lo que el sistema ha escrito sobre la tarjeta (kernel, VM, fwupd), con lo
  que significa cada línea.
- **Rendimiento:** eliges un objetivo (que no pase de una temperatura, menos calor, gastar menos) o ajustas a mano
  temperatura, consumo, ventilador y frecuencia. Si a tu equipo le falta algo para un ajuste, dice qué es y cómo
  conseguirlo. La temperatura la puede mantener el propio Cefiro bajando el consumo, sin parches ni firmware especial.
- **Diagnóstico:** busca los problemas conocidos de estas tarjetas y explica cómo resolverlos.

Tiene en cuenta quién fabrica la placa. Las de ASRock, Sparkle, Gunnir, Maxsun y otras llevan sus propios datos de
configuración, y dos placas pueden tener distinto contenido con el mismo número de versión. Solo ofrece imágenes firmadas
para la tuya, y si no hay ninguna publicada, lo dice.

Cada cambio se enseña antes de hacerse: qué cambia, qué se pierde, los comandos exactos y cómo deshacerlo.

> **Estado:** la monitorización y las particiones se han probado con una B50 de verdad en TrueNAS. **Escribir el firmware
> todavía no:** solo contra una tarjeta simulada y con las imágenes reales de Intel. Empieza en modo de solo lectura y haz
> una copia de la memoria de la tarjeta antes de escribir firmware.

## Probarlo sin tarjeta

```sh
docker run --rm -p 8650:8650 -e CEFIRO_GPU_MANAGER_DEMO=1 ghcr.io/cefiro-labs/cefiro-gpu-manager
```

Abre <http://localhost:8650>. Es un equipo simulado con una B50 golden repartida entre tres máquinas y una B60. Para verlo
como en tu sistema, cambia el `1` por `proxmox`, `truenas`, `unraid`, `debian`, `fedora`, `suse` o `arch`.

## Moverse por el panel

- La cabecera indica el equipo y, en las páginas de una tarjeta, su modelo y dirección PCI. Si hay varias, elige una
  en la cabecera. La etiqueta **Demo** identifica un equipo simulado. En pantallas pequeñas, abre el menú para ver el
  equipo. En **Historial y ajustes** puedes cambiar el idioma y el tema. En pantallas grandes también puedes hacerlo
  desde la cabecera. Al pulsar Tab por primera vez puedes saltar al contenido.
- **Resumen** muestra primero los fallos y luego los avisos. Pulsa una fila para ir a la sección y la tarjeta afectadas.
  **Diagnóstico** contiene la lista completa. Si hay espacio, junto a las cifras en vivo verás los últimos cinco minutos
  con una escala propia para cada medida. Cuando los nombres no caben en la barra de memoria, aparecen en la leyenda.
- En **Monitor → Medidas**, elige el periodo y usa el puntero o las flechas izquierda y derecha sobre una gráfica para
  consultar los valores. Escape cierra el detalle. Pulsa un nombre de la leyenda para ver solo esa serie y vuelve a
  pulsarlo para verlas todas. Abre **Registros** para consultar los mensajes del sistema.
- Antes de aplicar un plan, comprueba el equipo y, si corresponde, la dirección PCI de la tarjeta en la cabecera del plan.

## Instalarlo

Necesitas Linux 6.17 o posterior para repartir la tarjeta (7.1 o posterior es lo más cómodo). Red Hat y los sistemas
derivados conservan un número más antiguo y le añaden drivers nuevos: Cefiro mira lo que trae tu kernel, no solo su número.

```sh
curl -fsSLO https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases/latest/download/docker-compose.yml
echo CEFIRO_GPU_MANAGER_READONLY=1 > .env
docker compose up -d
docker logs cefiro-gpu-manager      # aquí sale la contraseña del primer arranque
```

Abre `http://<ip-del-host>:8650`.

1. Con `CEFIRO_GPU_MANAGER_READONLY=1` en `.env` lo ves todo y puedes revisar los planes, pero no se cambia nada. Déjalo así
   la primera vez.
2. Mira **Diagnóstico**.
3. Ponla a `0`, repite `docker compose up -d` y haz una copia desde **Firmware**.

Para actualizar, `docker compose pull` y `docker compose up -d`. Tus ajustes, el firmware y las copias siguen en `data/`.

**Quien entre en este panel es root en tu host.** El contenedor necesita `privileged` y `pid: host` para cargar
drivers, escribir en `/sys` y ejecutar las herramientas del sistema. No lo expongas a internet.

En TrueNAS, usa [`deploy/truenas-compose.yaml`](../deploy/truenas-compose.yaml). Para instalarlo sin Docker, descarga el
fichero `linux-amd64` de la [última versión](https://github.com/Cefiro-Labs/cefiro-gpu-manager/releases/latest) y ejecuta su `install.sh`.

Cefiro reconoce el sistema y usa sus propias herramientas:

| Sistema | Cómo cambia el arranque | A quién pregunta si hay kernel o archivos más nuevos |
|---|---|---|
| Proxmox VE, Debian, Ubuntu | GRUB o systemd-boot, con initramfs-tools o dracut | apt |
| Fedora, Red Hat, AlmaLinux, Rocky, CentOS Stream | grubby y dracut | dnf |
| openSUSE, SUSE Linux Enterprise | GRUB y dracut. Con las entradas de `sdbootutil` todavía no | zypper |
| Arch y derivados | GRUB o systemd-boot, con mkinitcpio o dracut | pacman |
| TrueNAS, Unraid | Los ajustes del propio sistema | A nadie: vienen con el sistema |

En los sistemas que se actualizan enteros, como Fedora CoreOS, Silverblue u openSUSE MicroOS, todavía no puede cambiar el
arranque. Lo dice en su página, y lo demás funciona.

| Variable | Para qué |
|---|---|
| `CEFIRO_GPU_MANAGER_READONLY=1` | Mirar sin poder cambiar nada. Un valor que no se entienda cuenta como `1`; para quitarlo, `0` o vacía |
| `CEFIRO_GPU_MANAGER_PASSWORD` | Fijar la contraseña (10 caracteres o más). Solo cuenta cuando cambia su valor: si después la cambias en la web, vale la de la web. Si la olvidas, pon otro valor aquí o borra `auth.json` de la carpeta de datos, y reinicia Cefiro |
| `CEFIRO_GPU_MANAGER_DOWNLOADS` | Hasta que lo cambies en la web, el modo de descarga puede ser `auto` (descarga automática, por defecto), `notify` (solo avisar) u `off` (desactivado) |
| `CEFIRO_GPU_MANAGER_LISTEN` | Dirección y puerto, por defecto `:8650` |
| `CEFIRO_GPU_MANAGER_HOSTS` | Nombres DNS adicionales del panel, separados por comas y sin puerto. Por ejemplo, `gpu.example.test,gpu.lan` |
| `CEFIRO_GPU_MANAGER_TLS=1` | HTTPS; usa `tls.crt` y `tls.key` de los datos, o los crea si no hay ninguno |
| `CEFIRO_GPU_MANAGER_DATA` | Carpeta de datos: configuración, firmware, copias e historial. No puede ser `/etc/cefiro-gpu-manager`, que es del servicio de arranque |
| `CEFIRO_GPU_MANAGER_HOST_DATA` | TrueNAS: dataset para el servicio de arranque, solo de root y sin compartir |
| `CEFIRO_GPU_MANAGER_DEMO=1` | Máquina simulada; en lugar de `1` puede llevar el nombre de un sistema, como `proxmox` |

## Lo que conviene saber

- **Acceso al panel por nombre.** Se admiten las direcciones IP, `localhost`, el nombre del equipo donde se ejecuta
  el proceso y el nombre de escucha. En Docker, el nombre del equipo puede ser el identificador del contenedor. Pon en
  `CEFIRO_GPU_MANAGER_HOSTS` los demás nombres, incluido el que uses con un proxy inverso. Configura el proxy para
  conservar la cabecera `Host` original con su puerto. Un nombre desconocido devuelve HTTP 421. Si cambias el
  puerto, usa el mismo valor de `--listen` en `serve` y `health`.
- **Antes de aplicar un plan**, comprueba que Cefiro ve los procesos del host. Si no puede comprobar quién usa una
  partición, no la quitará. Si la tarjeta o la decisión guardada cambian después de la revisión, crea otro plan.
- **Si el trabajo avisa de que el servicio de arranque aún no tiene los cambios**, la decisión está guardada en Cefiro.
  Se reintentará la copia. Comprueba los ajustes de arranque antes de reiniciar. Un trabajo que acaba con error puede
  haber cambiado la tarjeta en uso.
- **Refrigeración al arrancar.** Si una curva guardada necesita protección térmica, Cefiro omite la curva cuando no
  puede confirmar que la protección está activa. El modo de recuperación también suspende el control automático de temperatura.
- **Al editar las particiones**, cambiar el turno normal conserva los turnos sin límite. En ese caso una máquina
  puede dejar a las demás sin GPU. Cefiro avisa y omite los porcentajes de tiempo y la espera máxima estimada.
  Redistribuye la memoria si una partición nueva se queda sin ella. Un trabajo que termina en otra pestaña conserva tu borrador.

- **Lo que sale a internet.** Con las descargas en marcha, Cefiro pregunta una vez al día a `cdn.fwupd.org` (LVFS) y descarga
  de `fwupd.org` y `downloadmirror.intel.com`. Esos servidores ven la IP de tu conexión y la versión de Cefiro. Si además
  activas «Drivers de Intel», mira también en `dsadata.intel.com`; viene apagado porque las condiciones de esa web limitan
  las consultas automáticas. El instalador de Intel para Windows ocupa unos 900 MB.
- **Un driver de Windows puede cambiar el firmware.** En una VM que tenga la tarjeta entera, el instalador de Intel actualiza
  el firmware sin preguntar, y una golden puede pasar de 24 particiones a 2. Cefiro solo ofrece el driver a las VM con una
  partición.
- **La B65 y la B65 Super comparten el mismo identificador PCI (`8086:e222`).** Mientras `xe` lleva la tarjeta y está
  despierta, Cefiro distingue una B65 Super por su frecuencia máxima o su límite de potencia sostenido más altos (a partir de
  250 W, en lugar de 200 W) y lo recuerda mientras duerme. Sin `xe` (por ejemplo, reservada entera para una VM sin lecturas
  anteriores), aparece como B65.
- **24 particiones y 48 GB.** Son 24 ventanas de 2 GB de espacio de direcciones, no memoria. La B50 tiene 16 GB, y
  eso es lo que se reparte.
- **Hay dos FWDATA 203.37 distintas para la B50:** la golden (24 particiones y, según cuentan varios dueños, sin el freno a
  60 °C; Intel no lo ha confirmado) y la pública (2 particiones). Por eso aquí se distinguen por su SHA-256 y no por la
  versión. De la pública 203.37 a la golden se va en dos pasos, porque no se puede escribir una encima de otra con el mismo
  número: Cefiro pasa antes por la 203.41.
- **Ningún firmware desbloquea la frecuencia, el consumo ni el ventilador.** La frecuencia se ajusta con cualquiera. El
  consumo se puede bajar con cualquiera desde Linux 6.17, y nunca subir por encima del valor de arranque (70 W en la B50),
  aunque la golden declare 84. El control del ventilador llega con Linux 7.5. Cambiar el límite de temperatura de la propia
  tarjeta pide un parche no oficial del kernel y, en la B50, además la golden. Para que no se caliente no hace falta: Cefiro
  puede vigilarla mientras está en marcha.
- **La prioridad es un turno.** El hardware no tiene prioridades por partición: a cada una se le da un turno más o
  menos largo, y la que descansa cede el suyo.
- **La tarjeta no se cambia de driver en caliente.** Con ATS activo puede colgar el host entero, así que se
  prepara y se reinicia.
- **El firmware principal nuevo no arranca con un reinicio.** Hay que apagar y cortar la corriente 30 segundos.
- **Si el host no arranca bien,** añade `cefiro-gpu-manager.off=1` a la línea del kernel: anula todo lo de Cefiro en ese
  arranque. En TrueNAS y Unraid solo evita el reparto y los ajustes, porque la tarjeta la reserva el propio
  sistema. Para devolverla al host, quítala de *Dispositivos GPU aislados* (TrueNAS) o borra
  `config/vfio-pci.cfg` del USB (Unraid); si está sin driver, quita `xe.force_probe` de la línea del kernel.

Cefiro nunca ejecuta `igsc arbsvn commit`, `--allow-downgrade` ni `--force`, y nunca escribe en la memoria SPI.

## Desarrollo

Go (solo la biblioteca estándar) y Svelte 5 con TypeScript.

```
cmd/cefiro-gpu-manager  serve, provision (servicio de arranque), health, version
internal/host           única puerta a la máquina: /sys, /etc, comandos
internal/sim            máquina y tarjeta simuladas, para la demo y las pruebas
internal/plan           planes revisables y su ejecución
internal/fwimage        lectura de las imágenes de firmware
internal/downloads      lo que busca y descarga por su cuenta (internal/origin comprueba quién lo firma)
internal/{firmware,sriov,guests,telemetry,tuning,boot,doctor}
internal/server         API (API.md) y web
web                     interfaz
```

```sh
docker run --rm -v "$PWD":/src -w /src golang:1.27-alpine go test ./...
docker run --rm -v "$PWD/web":/web -w /web node:24-alpine sh -c 'npm ci && npm run check && npm run build'
```

`docker compose up -d --build` lo construye desde el código y lo arranca. Con la imagen construida, `docker/smoke.sh
cefiro-gpu-manager` comprueba que arranca y que lleva sus herramientas. Para sacar solo los programas, sin contenedor:

```sh
docker build --platform linux/amd64 --target native --output bin .
```

`web/test` prueba la web en un navegador; cómo lanzarlo está al principio de `ui.test.mjs`.

No está afiliado a Intel. El firmware es propiedad de Intel y se descarga de sus servidores o de LVFS.

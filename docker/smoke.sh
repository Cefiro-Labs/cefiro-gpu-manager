#!/bin/sh
# Checks a built image: its tools run, the demo answers without any privileges and
# it stops cleanly. It does not touch the machine.
#   docker/smoke.sh [IMAGE] [PLATFORM]       docker/smoke.sh cefiro-gpu-manager linux/amd64
set -eu

image=${1:-cefiro-gpu-manager}
platform=${2:-}
name=cefiro-gpu-manager-smoke-$$
trap 'docker rm -fv "$name" >/dev/null 2>&1 || true' EXIT

run() { docker run --rm ${platform:+--platform "$platform"} --network none --entrypoint "$1" "$image" "$2" ${3:+"$3"}; }
# check WHAT PATTERN: the output on stdin must have it.
check() {
	out=$(cat)
	printf '%s\n' "$out" | grep -Eq "$2" || { printf 'FAIL %s\n%s\n' "$1" "$out" && exit 1; }
	printf 'ok   %s\n' "$1"
}

run igsc -V | check "igsc runs" 'igsc version 1\.4\.2'
run igsc list-devices 2>&1 | check "igsc looks for cards" 'No device found'
run 7zzs i | check "7zzs opens RAR5" ' Rar5 '
run nsenter -V | check "nsenter is util-linux's" 'util-linux'
run cefiro-gpu-manager version | check "cefiro-gpu-manager version" '^[0-9a-z]'
run sh -c 'ldd /usr/local/bin/cefiro-gpu-manager /usr/local/bin/igsc 2>&1 || true' | check "static binaries" 'Not a valid dynamic program'

docker run -d --name "$name" ${platform:+--platform "$platform"} --cap-drop ALL -p 127.0.0.1::8650 -e CEFIRO_GPU_MANAGER_DEMO=1 "$image" >/dev/null
url=http://$(docker port "$name" 8650/tcp | head -n 1)
tries=0
until curl -fsS "$url/api/session" >/dev/null 2>&1; do
	tries=$((tries + 1))
	[ "$tries" -lt 60 ] || { docker logs "$name" && echo "FAIL the demo does not answer" && exit 1; }
	sleep 1
done
curl -fsS "$url/api/session" | check "demo session" '"simulated":true'
curl -fsS "$url/api/state" | check "demo state" '"gpus":\[\{'
curl -fsS "$url/" | check "web UI" '<script type="module"'
docker exec "$name" cefiro-gpu-manager health && echo "ok   health check"
docker stop -t 30 "$name" >/dev/null
docker inspect -f 'exit {{.State.ExitCode}}' "$name" | check "clean stop" '^exit 0$'

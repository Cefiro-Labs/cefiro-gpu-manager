# Cefiro GPU Manager: linux/amd64 for the real thing, linux/arm64 to try the demo on a Mac.
#   docker build -t cefiro-gpu-manager .
#   docker build --target native --output bin .     (native install, see deploy/install.sh)
# It needs BuildKit 0.12 or newer, which comes with Docker 25.

ARG ALPINE=3.25
# The version of Cefiro is written only here. A release needs its notes in docs/releases.
ARG VERSION=0.1.4

# igsc writes the firmware. Distributions ship old versions or none, so it is built
# from Intel's source, pinned by commit, and fully static: the native install uses
# the same binary on any distribution.
FROM alpine:${ALPINE} AS igsc
RUN apk add --no-cache build-base cmake samurai eudev-dev linux-headers
# MeTee 6.2.6. Left alone, igsc's build would clone whatever master is that day.
ADD https://github.com/intel/metee.git#15e93551dcaffb04b71b659475f72b1664305f87 /src/metee
# igsc V1.4.2
ADD https://github.com/intel/igsc.git#dbd2931a7e5a2d29e2c0bdd5d93b7b63f01432e8 /src/igsc
WORKDIR /src
# musl declares ioctl(int, int, ...), which MeTee's -Werror takes for a mistake.
RUN sed -i 's/-Wall -Werror/-Wall/' metee/linux.cmake \
 && cmake -G Ninja -S metee -B metee/build -DCMAKE_BUILD_TYPE=Release -DCMAKE_INSTALL_PREFIX=/usr \
 && cmake --build metee/build && cmake --install metee/build
# "-pie" next to "-static" makes a binary that asks for a loader the host may not
# have. "-static-pie" keeps the address randomisation without one.
RUN sed -i 's/"-pie"/"-static-pie"/' igsc/CMakeLists.txt \
 && cmake -G Ninja -S igsc -B igsc/build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF \
      -DSYSLOG=OFF -DENABLE_WERROR=OFF -DUDEV_LIB=/usr/lib/libudev.a \
 && cmake --build igsc/build \
 && install -Ds igsc/build/src/igsc /out/igsc \
 && ! readelf -l /out/igsc | grep -i interpreter \
 && /out/igsc -V \
 && install -Dm644 igsc/LICENSE.txt /out/licenses/igsc.txt \
 && install -Dm644 metee/COPYING /out/licenses/metee.txt

# Intel's driver installers are RAR5 archives, which neither Alpine's 7zip nor
# libarchive can open. The official static build can.
FROM alpine:${ALPINE} AS sevenzip
ARG TARGETARCH
# BusyBox's own xz fails on the amd64 archive.
RUN apk add --no-cache tar xz
ADD --checksum=sha256:2b539cf067b2ad48e1baa5093dbaa8818b73542d1222a0ffde9dc5f2922ea62e \
    https://github.com/ip7z/7zip/releases/download/26.06/7z2606-linux-x64.tar.xz /dl/amd64.tar.xz
ADD --checksum=sha256:edcc408aacce77da5223728f2eceb5e9f6dc713b8a9df934ad21e2a7f7560627 \
    https://github.com/ip7z/7zip/releases/download/26.06/7z2606-linux-arm64.tar.xz /dl/arm64.tar.xz
RUN mkdir -p /out/licenses \
 && tar -xJf "/dl/${TARGETARCH}.tar.xz" -C /out 7zzs License.txt \
 && mv /out/License.txt /out/licenses/7zip.txt \
 && /out/7zzs i | grep -w Rar5

# The UI and the Go binary do not depend on the machine that builds them, so they
# are built natively even when the target is another architecture.
FROM --platform=$BUILDPLATFORM node:26-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web ./
RUN npm run build
# What ends up inside the page has licenses of its own.
RUN mkdir /licenses && for p in svelte @fontsource-variable/geist @fontsource/ibm-plex-mono; do \
      cat node_modules/$p/LICENSE* > "/licenses/$(basename "$p").txt"; done

# Static on purpose: the app copies itself to the host for the boot service.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS app
ARG TARGETOS TARGETARCH VERSION
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
COPY web/embed.go ./web/
COPY --from=web /src/web/dist ./web/dist
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/cefiro-gpu-manager ./cmd/cefiro-gpu-manager

# Everything deploy/install.sh needs, in one directory.
FROM scratch AS native
COPY --from=app /out/cefiro-gpu-manager /
COPY --from=igsc /out/ /
COPY --from=sevenzip /out/ /
COPY --from=web /licenses /licenses/
COPY LICENSE /licenses/cefiro-gpu-manager.txt
COPY deploy/install.sh deploy/cefiro-gpu-manager.service /

FROM alpine:${ALPINE}
ARG VERSION
LABEL org.opencontainers.image.title="Cefiro GPU Manager" \
      org.opencontainers.image.description="Firmware, boot driver, SR-IOV and monitoring for Intel Arc Pro B50/B60/B65/B65 Super/B70 on Linux" \
      org.opencontainers.image.source="https://github.com/Cefiro-Labs/cefiro-gpu-manager" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="$VERSION"
# util-linux-misc has nsenter, which runs the host's own commands.
RUN apk add --no-cache ca-certificates util-linux-misc
COPY --from=igsc /out/igsc /usr/local/bin/
COPY --from=igsc /out/licenses /usr/share/licenses/
COPY --from=sevenzip /out/7zzs /usr/local/bin/
COPY --from=sevenzip /out/licenses /usr/share/licenses/
COPY --from=web /licenses /usr/share/licenses/
COPY LICENSE /usr/share/licenses/cefiro-gpu-manager.txt
COPY --from=app /out/cefiro-gpu-manager /usr/local/bin/
ENV CEFIRO_GPU_MANAGER_DATA=/data
EXPOSE 8650
VOLUME /data
HEALTHCHECK --interval=30s --timeout=10s --start-period=30s CMD ["/usr/local/bin/cefiro-gpu-manager", "health"]
ENTRYPOINT ["/usr/local/bin/cefiro-gpu-manager"]
CMD ["serve"]

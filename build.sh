#!/usr/bin/env sh
# Usage: ./build.sh [arm32|arm64]   (default: both)
VERSION=0.1.0
set -eu
EMPTY_LAYER_SHA256=5f70bf18a086007016e948b04aed3b82103a36bea41755b6cddfaf10ace3c6ef
build_arch() {
    _name="$1"; _platform="$2"; _goarch="$3"; _goarm="$4"
    _out="gnmi-${_name}.tar"
    _tag="mikrotik-gnmi:${VERSION}-${_name}"
    echo ">>> Building ${_name} (${_platform}, GOARCH=${_goarch} GOARM=${_goarm:-none}) -> ${_out}"
    rm -f "${_out}"
    docker buildx build --pull --platform "${_platform}" \
      --build-arg GOARCH="${_goarch}" --build-arg GOARM="${_goarm}" \
      --load -t "${_tag}" .
    _layers=$(docker image inspect \
      --format '{{range .RootFS.Layers}}{{println .}}{{end}}' "${_tag}" | sed '/^$/d')
    _dups=$(printf '%s\n' "$_layers" | sort | uniq -d)
    if [ -n "$_dups" ]; then
        echo "ERROR: image has duplicate layers (RouterOS overlayfs will fail):" >&2
        printf '  %s\n' $_dups >&2
        exit 1
    fi
    if printf '%s\n' "$_layers" | grep -q "${EMPTY_LAYER_SHA256}"; then
        echo "ERROR: image has an empty layer; RouterOS cannot mount it." >&2
        exit 1
    fi
    skopeo copy "docker-daemon:${_tag}" "docker-archive:${_out}"
    echo ">>> Done: ${_out}"
}
case "${1:-all}" in
    arm64) build_arch arm64 linux/arm64 arm64 "" ;;
    arm32) build_arch arm32 linux/arm/v5 arm 5 ;;
    all)   build_arch arm64 linux/arm64 arm64 ""
           build_arch arm32 linux/arm/v5 arm 5 ;;
    *) echo "usage: $0 [arm32|arm64]" >&2; exit 2 ;;
esac
ls -lh gnmi-*.tar

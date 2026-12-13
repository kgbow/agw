#!/usr/bin/env sh
set -eu

REPO="kgbow/agw"
BIN_NAME="agw"
INSTALL_DIR="${INSTALL_DIR:-$HOME/.local/bin}"
VERSION="${VERSION:-latest}"
GH_PROXY="${GH_PROXY:-}"

err() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

need_cmd() {
  command -v "$1" >/dev/null 2>&1 || err "required command not found: $1"
}

detect_os() {
  case "$(uname -s)" in
    Linux*)  echo "linux" ;;
    Darwin*) echo "darwin" ;;
    *)       err "unsupported OS: $(uname -s)" ;;
  esac
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64)  echo "amd64" ;;
    arm64|aarch64) echo "arm64" ;;
    *)             err "unsupported architecture: $(uname -m)" ;;
  esac
}

download() {
  url="$1"
  out="$2"
  if command -v curl >/dev/null 2>&1; then
    curl -fsSL "$url" -o "$out"
  elif command -v wget >/dev/null 2>&1; then
    wget -qO "$out" "$url"
  else
    err "curl or wget is required"
  fi
}

sha256_of() {
  file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  else
    echo ""
  fi
}

main() {
  need_cmd tar

  os="$(detect_os)"
  arch="$(detect_arch)"
  archive="${BIN_NAME}_${os}_${arch}.tar.gz"

  proxy=""
  if [ -n "$GH_PROXY" ]; then
    proxy="${GH_PROXY%/}/"
  fi

  if [ "$VERSION" = "latest" ]; then
    base_url="${proxy}https://github.com/${REPO}/releases/latest/download"
  else
    case "$VERSION" in
      v*) tag="$VERSION" ;;
      *)  tag="v$VERSION" ;;
    esac
    base_url="${proxy}https://github.com/${REPO}/releases/download/${tag}"
  fi

  tmpdir="$(mktemp -d)"
  trap 'rm -rf "$tmpdir"' EXIT INT TERM

  printf 'Downloading %s (%s/%s)...\n' "$BIN_NAME" "$os" "$arch"
  download "${base_url}/${archive}" "${tmpdir}/${archive}"

  if download "${base_url}/checksums.txt" "${tmpdir}/checksums.txt" 2>/dev/null; then
    expected="$(grep " ${archive}\$" "${tmpdir}/checksums.txt" | awk '{print $1}' || true)"
    actual="$(sha256_of "${tmpdir}/${archive}")"
    if [ -n "$expected" ] && [ -n "$actual" ]; then
      if [ "$expected" != "$actual" ]; then
        err "checksum mismatch for ${archive}: expected ${expected}, got ${actual}"
      fi
      printf 'Checksum verified (SHA256).\n'
    fi
  fi

  tar -C "$tmpdir" -xzf "${tmpdir}/${archive}" "$BIN_NAME"

  mkdir -p "$INSTALL_DIR"
  mv "${tmpdir}/${BIN_NAME}" "${INSTALL_DIR}/${BIN_NAME}"
  chmod 0755 "${INSTALL_DIR}/${BIN_NAME}"

  printf 'Installed %s to %s/%s\n' "$BIN_NAME" "$INSTALL_DIR" "$BIN_NAME"
  "${INSTALL_DIR}/${BIN_NAME}" --version || true

  case ":${PATH}:" in
    *":${INSTALL_DIR}:"*) ;;
    *)
      printf '\nNote: %s is not in your PATH. Add it with:\n' "$INSTALL_DIR"
      printf '  export PATH="%s:$PATH"\n' "$INSTALL_DIR"
      ;;
  esac
}

main "$@"

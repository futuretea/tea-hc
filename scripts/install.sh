#!/bin/sh
set -eu

REPO="${TEA_HC_REPO:-futuretea/tea-hc}"
VERSION="${TEA_HC_VERSION:-latest}"
VARIANT="${TEA_HC_VARIANT:-headless}"

case "$VARIANT" in
  headless|desktop) ;;
  *)
    echo "tea-hc install: invalid TEA_HC_VARIANT=${VARIANT} (expected headless or desktop)" >&2
    exit 1
    ;;
esac

if [ -n "${TEA_HC_INSTALL_DIR:-}" ]; then
  INSTALL_DIR="$TEA_HC_INSTALL_DIR"
elif [ "$(id -u)" = "0" ]; then
  INSTALL_DIR="/usr/local/bin"
else
  INSTALL_DIR="${HOME}/.local/bin"
fi

detect_os() {
  case "$(uname -s)" in
    Linux)  echo "linux" ;;
    Darwin) echo "darwin" ;;
    *)
      echo "tea-hc install: unsupported OS $(uname -s)" >&2
      exit 1
      ;;
  esac
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64)  echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *)
      echo "tea-hc install: unsupported architecture $(uname -m)" >&2
      exit 1
      ;;
  esac
}

sha256_file() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    echo "tea-hc install: sha256sum or shasum is required to verify binary integrity" >&2
    exit 1
  fi
}

download() {
  url="$1"
  dest="$2"
  if command -v curl >/dev/null 2>&1; then
    if [ -n "${TEA_HC_BASE_URL:-}" ]; then
      curl -fsSL "$url" -o "$dest"
    else
      curl -fsSL --proto '=https' --tlsv1.2 "$url" -o "$dest"
    fi
  elif command -v wget >/dev/null 2>&1; then
    if [ -n "${TEA_HC_BASE_URL:-}" ]; then
      wget -qO "$dest" "$url"
    else
      wget -q --https-only -O "$dest" "$url"
    fi
  else
    echo "tea-hc install: curl or wget is required" >&2
    exit 1
  fi
}

OS="$(detect_os)"
ARCH="$(detect_arch)"

if [ "$OS" = "linux" ]; then
  if [ "$VARIANT" = "desktop" ]; then
    echo "tea-hc install: desktop variant is only prebuilt for darwin/arm64; use TEA_HC_VARIANT=headless on Linux" >&2
    exit 1
  fi
  ASSET="tea-hc-linux-${ARCH}"
elif [ "$OS" = "darwin" ] && [ "$ARCH" = "arm64" ]; then
  if [ "$VARIANT" = "desktop" ]; then
    ASSET="tea-hc-darwin-arm64"
  else
    ASSET="tea-hc-darwin-arm64-headless"
  fi
else
  echo "tea-hc install: no prebuilt binary for ${OS}/${ARCH}" >&2
  exit 1
fi

if [ -n "${TEA_HC_BASE_URL:-}" ]; then
  BASE_URL="${TEA_HC_BASE_URL%/}"
elif [ "$VERSION" = "latest" ]; then
  BASE_URL="https://github.com/${REPO}/releases/latest/download"
else
  BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"
fi

TMPDIR_WORK="$(mktemp -d)"
STAGE_TMP=""
cleanup() {
  rm -rf "$TMPDIR_WORK"
  if [ -n "$STAGE_TMP" ]; then
    rm -f "$STAGE_TMP"
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "Downloading ${ASSET} from ${BASE_URL}..." >&2
download "${BASE_URL}/${ASSET}" "${TMPDIR_WORK}/${ASSET}"
download "${BASE_URL}/SHA256SUMS" "${TMPDIR_WORK}/SHA256SUMS"

EXPECTED="$(awk -v f="$ASSET" '$2 == f || $2 == "*" f {print $1; exit}' "${TMPDIR_WORK}/SHA256SUMS")"
if [ -z "$EXPECTED" ]; then
  echo "tea-hc install: checksum entry for ${ASSET} not found in SHA256SUMS" >&2
  exit 1
fi

ACTUAL="$(sha256_file "${TMPDIR_WORK}/${ASSET}")"
if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "tea-hc install: checksum mismatch for ${ASSET} (expected ${EXPECTED}, got ${ACTUAL})" >&2
  exit 1
fi

mkdir -p "$INSTALL_DIR"
TARGET_PATH="${INSTALL_DIR}/tea-hc"
if [ -d "$TARGET_PATH" ] || [ -L "$TARGET_PATH" ]; then
  echo "tea-hc install: refusing to overwrite existing directory or symlink at ${TARGET_PATH}" >&2
  exit 1
fi

# Stage inside INSTALL_DIR so rename(2) is atomic on the same filesystem (avoids ETXTBSY on Linux).
STAGE_TMP="$(mktemp "${INSTALL_DIR}/.tea-hc.tmp.XXXXXX")"
cp "${TMPDIR_WORK}/${ASSET}" "$STAGE_TMP"
chmod 0755 "$STAGE_TMP"
mv -f "$STAGE_TMP" "$TARGET_PATH"
STAGE_TMP=""

echo "Installed tea-hc to ${TARGET_PATH}" >&2
"${TARGET_PATH}" version >&2 || true

AUTO_RESTART="${TEA_HC_AUTO_RESTART:-0}"
for arg in "$@"; do
  if [ "$arg" = "--restart" ]; then
    AUTO_RESTART="1"
  fi
done

if "${TARGET_PATH}" daemon status --json 2>/dev/null | grep -Eq '"running"[[:space:]]*:[[:space:]]*true'; then
  if [ "$AUTO_RESTART" = "1" ]; then
    echo "Restarting running tea-hc daemon service..." >&2
    "${TARGET_PATH}" daemon restart >&2 || true
  else
    echo "Tip: a background tea-hc daemon is running; run 'tea-hc daemon restart' to load the new binary." >&2
  fi
fi

case ":${PATH:-}:" in
  *":${INSTALL_DIR}:"*) ;;
  *)
    echo "Add ${INSTALL_DIR} to PATH: export PATH=\"${INSTALL_DIR}:\$PATH\"" >&2
    ;;
esac

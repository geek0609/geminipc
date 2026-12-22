#!/bin/sh
# Installs geminipc, and cloudflared if it is missing, in ~/.local/bin.
set -e

download() { curl -fL --connect-timeout 30 --max-time 600 --progress-bar -o "$1" "$2"; }

install() {
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case $os in
    linux | darwin) ;;
    *) echo "geminipc does not support this system: $(uname -s). On Windows, install it from PowerShell." >&2; exit 1 ;;
  esac
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) echo "geminipc does not support this processor: $(uname -m)" >&2; exit 1 ;;
  esac
  folder=$HOME/.local/bin
  mkdir -p "$folder"

  echo "Downloading geminipc"
  release=https://github.com/geek0609/geminipc/releases/latest/download
  download "$folder/geminipc.new" "$release/geminipc-$os-$arch"
  want=$(curl -fsSL --connect-timeout 30 --max-time 60 "$release/checksums.txt" | awk -v name="geminipc-$os-$arch" '$2 == name || $2 == "*" name { print $1 }')
  if command -v sha256sum >/dev/null; then got=$(sha256sum "$folder/geminipc.new"); else got=$(shasum -a 256 "$folder/geminipc.new"); fi
  if [ -z "$want" ] || [ "${got%% *}" != "$want" ]; then
    rm -f "$folder/geminipc.new"
    echo "geminipc does not match its checksum, or the checksum could not be downloaded. Try again." >&2
    exit 1
  fi
  chmod +x "$folder/geminipc.new"
  mv "$folder/geminipc.new" "$folder/geminipc"

  if ! command -v cloudflared >/dev/null && [ ! -x "$folder/cloudflared" ]; then
    echo "Downloading cloudflared"
    url=https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-$os-$arch
    if [ "$os" = darwin ]; then
      download "$folder/cloudflared.tgz" "$url.tgz"
      tar -xzf "$folder/cloudflared.tgz" -C "$folder"
      rm -f "$folder/cloudflared.tgz"
    else
      download "$folder/cloudflared.new" "$url"
      mv "$folder/cloudflared.new" "$folder/cloudflared"
    fi
    chmod +x "$folder/cloudflared"
  fi

  case ":$PATH:" in
    *":$folder:"*) echo "Installed. To start, run: geminipc" ;;
    *)
      case $SHELL in
        */zsh) profile=$HOME/.zshrc ;;
        */bash) profile=$HOME/.bashrc
          # terminals on macOS start login shells, which skip .bashrc
          if [ "$os" = darwin ]; then profile=$HOME/.bash_profile; [ -f "$profile" ] || profile=$HOME/.profile; fi ;;
        *) profile=$HOME/.profile ;;
      esac
      line='export PATH="$HOME/.local/bin:$PATH"'
      grep -qsxF "$line" "$profile" || printf '\n%s\n' "$line" >>"$profile"
      echo "Installed. Open a new terminal, then run: geminipc"
      ;;
  esac
}

install

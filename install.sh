#!/bin/sh
# Installs geminipc, and cloudflared if it is missing, in ~/.local/bin.
set -e

install() {
  os=$(uname -s | tr '[:upper:]' '[:lower:]')
  case $(uname -m) in
    x86_64 | amd64) arch=amd64 ;;
    arm64 | aarch64) arch=arm64 ;;
    *) echo "geminipc does not support this processor: $(uname -m)" >&2; exit 1 ;;
  esac
  folder=$HOME/.local/bin
  mkdir -p "$folder"

  echo "Downloading geminipc"
  curl -fL --progress-bar -o "$folder/geminipc.new" "https://github.com/geek0609/geminipc/releases/latest/download/geminipc-$os-$arch"
  chmod +x "$folder/geminipc.new"
  mv "$folder/geminipc.new" "$folder/geminipc"

  if ! command -v cloudflared >/dev/null && [ ! -x "$folder/cloudflared" ]; then
    echo "Downloading cloudflared"
    url=https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-$os-$arch
    if [ "$os" = darwin ]; then
      curl -fL --progress-bar "$url.tgz" | tar -xz -C "$folder"
    else
      curl -fL --progress-bar -o "$folder/cloudflared" "$url"
    fi
    chmod +x "$folder/cloudflared"
  fi

  case ":$PATH:" in
    *":$folder:"*) echo "Installed. To start, run: geminipc" ;;
    *)
      case $SHELL in
        */zsh) profile=$HOME/.zshrc ;;
        */bash) profile=$HOME/.bashrc ;;
        *) profile=$HOME/.profile ;;
      esac
      echo 'export PATH="$HOME/.local/bin:$PATH"' >>"$profile"
      echo "Installed. Open a new terminal, then run: geminipc"
      ;;
  esac
}

install

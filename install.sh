#!/bin/sh
# Installs geminipc in ~/.local/bin, and cloudflared if it is missing. Run it again to update both.
# GEMINIPC_VERSION=v1.2.3 installs that version instead of the newest one.
set -e

download() { curl -fL --connect-timeout 30 --max-time 600 --progress-bar -o "$1" "$2"; }

checksum() {
  if command -v sha256sum >/dev/null; then set -- "$(sha256sum "$1")"; else set -- "$(shasum -a 256 "$1")"; fi
  echo "${1%% *}"
}

# Uses the variables of install. Checks each step itself, because set -e does nothing in a function called by "if".
save_cloudflared() {
  if ! download "$folder/cloudflared.download" "$url"; then echo "Could not download cloudflared." >&2; return 1; fi
  if [ -n "$want" ] && [ "$(checksum "$folder/cloudflared.download")" != "$want" ]; then
    echo "cloudflared does not match its checksum." >&2
    return 1
  fi
  if [ "$os" = darwin ]; then
    tar -xzOf "$folder/cloudflared.download" cloudflared >"$folder/cloudflared.new" || return 1
    rm -f "$folder/cloudflared.download"
  else
    mv "$folder/cloudflared.download" "$folder/cloudflared.new" || return 1
  fi
  chmod +x "$folder/cloudflared.new" && mv "$folder/cloudflared.new" "$folder/cloudflared"
}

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
  if [ -n "$GEMINIPC_VERSION" ]; then release=https://github.com/geek0609/geminipc/releases/download/$GEMINIPC_VERSION; fi
  if ! download "$folder/geminipc.new" "$release/geminipc-$os-$arch"; then
    rm -f "$folder/geminipc.new"
    echo "Could not download geminipc. Try again." >&2
    exit 1
  fi
  want=$(curl -fsSL --connect-timeout 30 --max-time 60 "$release/checksums.txt" | awk -v name="geminipc-$os-$arch" '$2 == name || $2 == "*" name { print $1 }')
  if [ -z "$want" ] || [ "$(checksum "$folder/geminipc.new")" != "$want" ]; then
    rm -f "$folder/geminipc.new"
    echo "geminipc does not match its checksum, or the checksum could not be downloaded. Try again." >&2
    exit 1
  fi
  chmod +x "$folder/geminipc.new"
  mv "$folder/geminipc.new" "$folder/geminipc"

  # a link in our folder, or a copy anywhere else, belongs to the user or a package manager
  if [ -x "$folder/cloudflared" ] && [ ! -L "$folder/cloudflared" ]; then cloudflared=ours
  elif command -v cloudflared >/dev/null || [ -x "$folder/cloudflared" ]; then cloudflared=theirs
  else cloudflared=missing; fi
  if [ $cloudflared != theirs ]; then
    file=cloudflared-$os-$arch
    if [ "$os" = darwin ]; then file=$file.tgz; fi
    url=https://github.com/cloudflare/cloudflared/releases/latest/download/$file
    # GitHub's own digest of the file. For macOS, the checksums in Cloudflare's release text are not the ones of the download.
    # Prints the version and the digest, or nothing if GitHub does not answer: it allows 60 requests an hour from one address.
    # Each file in the answer starts with its address.
    found=$(curl -fsL --connect-timeout 30 --max-time 60 https://api.github.com/repos/cloudflare/cloudflared/releases/latest |
      tr ',{}' '\n\n\n' | tr -d ' "' | awk -v file="$file" '
        /^url:.*\/releases\/assets\// { name = digest = "" }
        tag == "" && sub(/^tag_name:/, "") { tag = $0 }
        sub(/^name:/, "") { name = $0 }
        sub(/^digest:sha256:/, "") { digest = $0 }
        found == "" && name == file && length(digest) == 64 { found = digest }
        END { if (tag != "" && found != "") print tag, found }')
    want=${found#* }
    if [ -n "$found" ]; then url=https://github.com/cloudflare/cloudflared/releases/download/${found% *}/$file; fi
    if [ -z "$found" ] && [ $cloudflared = ours ]; then
      echo "Kept your cloudflared, because GitHub did not say which version is the newest."
    elif [ $cloudflared = ours ] && [ "$(checksum "$folder/cloudflared")" = "$want" ]; then
      echo "cloudflared is up to date"
    else
      echo "Downloading cloudflared"
      if [ -z "$found" ]; then echo "GitHub did not give its checksum, so the download is not checked."; fi
      if ! save_cloudflared; then
        rm -f "$folder/cloudflared.download" "$folder/cloudflared.new"
        if [ $cloudflared = missing ]; then
          echo "geminipc is installed, but it also needs cloudflared. Try again." >&2
          exit 1
        fi
        echo "Kept your cloudflared."
      fi
    fi
  fi

  case ":$PATH:" in
    *":$folder:"*) echo "Installed. To start, run: geminipc" ;;
    *)
      line='export PATH="$HOME/.local/bin:$PATH"'
      case $SHELL in
        */zsh) profile=$HOME/.zshrc ;;
        */bash) profile=$HOME/.bashrc
          # terminals on macOS start login shells, which skip .bashrc
          if [ "$os" = darwin ]; then profile=$HOME/.bash_profile; [ -f "$profile" ] || profile=$HOME/.profile; fi ;;
        */fish) profile=${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish
          mkdir -p "${profile%/*}"
          line='contains -- "$HOME/.local/bin" $PATH; or set -gx PATH "$HOME/.local/bin" $PATH' ;;
        *) profile=$HOME/.profile ;;
      esac
      grep -qsxF "$line" "$profile" || printf '\n%s\n' "$line" >>"$profile"
      echo "Installed. Open a new terminal, then run: geminipc"
      ;;
  esac
}

install

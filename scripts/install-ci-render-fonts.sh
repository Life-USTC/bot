#!/usr/bin/env bash
set -euo pipefail

apt_limited() {
  sudo -n env DEBIAN_FRONTEND=noninteractive timeout -k 10s 90s apt-get \
    -o DPkg::Lock::Timeout=30 -o Acquire::Retries=1 \
    -o Acquire::http::Timeout=20 -o Acquire::https::Timeout=20 "$@"
}

fonts=(fonts-firacode fonts-noto-cjk fonts-noto-cjk-extra)
if ! apt_limited install -y --no-install-recommends "${fonts[@]}"; then
  apt_limited update
  apt_limited install -y --no-install-recommends "${fonts[@]}"
fi

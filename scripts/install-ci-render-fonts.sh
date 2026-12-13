#!/usr/bin/env bash
set -euo pipefail

# The render fixture uses the same Fira Code and Noto fonts as Ubuntu 24.04.
# Extract the verified font files without running APT or package scripts.
staging="$(mktemp -d "${RUNNER_TEMP:?}/render-fonts.XXXXXX")"
trap 'rm -rf -- "$staging"' EXIT

while read -r sha path; do
  archive="$staging/${path##*/}"
  curl --fail --silent --show-error --location --retry 2 --connect-timeout 10 \
    --max-time 90 "https://archive.ubuntu.com/ubuntu/$path" --output "$archive"
  printf '%s  %s\n' "$sha" "$archive" | sha256sum --check
  dpkg-deb --extract "$archive" "$staging/payload"
done <<'PACKAGES'
4ca2fd43ecfbe3a46fc8f66ac5b8c2a59b494a8ae5a64ccb2688e1694267a19b pool/universe/f/fonts-firacode/fonts-firacode_6.2-2_all.deb
7d64b985f6fe128c99eae5610d5c047338e572bdcfb2bb09736be01b824a7f6c pool/main/f/fonts-noto-cjk/fonts-noto-cjk_20230817+repack1-3_all.deb
68c8da6484bfefebc68d38e871b67ce75c1e951ef0c3c8ef8564b7bed5250688 pool/main/f/fonts-noto-cjk/fonts-noto-cjk-extra_20230817+repack1-3_all.deb
d99a5f5e3a416946b5b584a017cf56c5e27944b945cee015f78b85ba0b559b07 pool/main/f/fonts-noto-color-emoji/fonts-noto-color-emoji_2.042-1_all.deb
PACKAGES

test -s "$staging/payload/usr/share/fonts/truetype/noto/NotoColorEmoji.ttf"
sudo -n cp -r -- "$staging/payload/usr/share/fonts/." /usr/share/fonts/

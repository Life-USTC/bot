#!/usr/bin/env bash
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
bash -n scripts/deploy-mac.sh
fixture="$(mktemp -d "${TMPDIR:-/tmp}/native-release.XXXXXXXX")"
trap 'rm -rf -- "$fixture"' EXIT
export REMOTE_HOST=sample.invalid REMOTE_USER=deployer REMOTE_ROOT=/srv/service/production
export DEPLOY_DRY_RUN=1
printf '#!/bin/sh\ntouch "%s/contacted"\nexit 1\n' "$fixture" > "$fixture/ssh"
chmod +x "$fixture/ssh"
export PATH="$fixture:$PATH"
scripts/deploy-mac.sh | grep -q 'dry-run performs no SSH'
for setting in 'REMOTE_HOST=-oProxyCommand' 'REMOTE_USER=-V' 'REMOTE_ROOT=/' \
	'REMOTE_ROOT=/a/../b' 'REMOTE_ROOT=/a//b' 'REMOTE_ROOT=relative' 'REMOTE_ROOT=/a;echo' \
	'DEPLOY_HEALTH_TIMEOUT=0' 'DEPLOY_HEALTH_TIMEOUT=3660' 'DEPLOY_DRY_RUN=yes'; do
	if env "$setting" scripts/deploy-mac.sh >/dev/null 2>&1; then
		echo "invalid deployment argument accepted" >&2
		exit 1
	fi
done
test ! -e "$fixture/contacted"
python3 -B scripts/deploy_native_test.py

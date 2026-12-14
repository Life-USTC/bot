#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
server_dir="${LIFE_USTC_SERVER_DIR:-$root/../server}"
server_port="${DEV_E2E_SERVER_PORT:-3100}"
postgres_port="${DEV_E2E_POSTGRES_PORT:-55432}"
inspector_port="${DEV_E2E_INSPECTOR_PORT:-9311}"
compose_project="life-ustc-bot-e2e-$$"
database_name="life_ustc_bot_e2e"
database_host="127.0.0.1:${postgres_port}/${database_name}"
database_owner_url="postgresql://postgres:postgres@${database_host}"
server_origin="http://127.0.0.1:${server_port}"

require_command() {
	if ! command -v "$1" >/dev/null 2>&1; then
		echo "dev E2E requires $1" >&2
		exit 1
	fi
}

compose() {
	COMPOSE_PROJECT_NAME="$compose_project" \
		POSTGRES_PORT="$postgres_port" \
		POSTGRES_DB="$database_name" \
		docker compose --env-file /dev/null -f "$server_dir/docker-compose.dev.yml" "$@"
}

for command in bun curl docker go node psql; do
	require_command "$command"
done
if [[ ! -f "$server_dir/package.json" || ! -f "$server_dir/docker-compose.dev.yml" ]]; then
	echo "Life@USTC server checkout not found at $server_dir" >&2
	exit 1
fi
for port in "$server_port" "$postgres_port" "$inspector_port"; do
	if ! [[ "$port" =~ ^[1-9][0-9]{0,4}$ ]] || ((port > 65535)); then
		echo "invalid dev E2E port: $port" >&2
		exit 1
	fi
done
node - "$server_port" "$postgres_port" "$inspector_port" <<'NODE'
const { createServer } = require('node:net');
const ports = process.argv.slice(2).map(Number);
if (new Set(ports).size !== ports.length) {
  console.error('dev E2E requires distinct Server, PostgreSQL and inspector ports');
  process.exit(1);
}
for (const port of ports) {
  const socket = createServer();
  socket.once('error', ({ code }) => {
    console.error(`dev E2E cannot bind 127.0.0.1:${port} (${code}); choose an unused port`);
    process.exit(1);
  });
  socket.listen(port, '127.0.0.1', () => socket.close());
}
NODE

mkdir -p "$root/.run"
run_dir="$(mktemp -d "$root/.run/dev-e2e.XXXXXX")"
: >"$run_dir/worker.env"
worker_pid=""
runner_pid=""

stop_group() {
	local pid=$1
	if [[ -n "$pid" ]]; then
		kill -TERM -- "-$pid" >/dev/null 2>&1 || true
		wait "$pid" >/dev/null 2>&1 || true
	fi
}

cleanup() {
	local exit_code=$?
	stop_group "$runner_pid"
	stop_group "$worker_pid"
	if ! compose down --volumes >"$run_dir/postgres-cleanup.log" 2>&1; then
		echo "could not stop isolated PostgreSQL project $compose_project" >&2
		if [[ "$exit_code" == 0 ]]; then exit_code=1; fi
	fi
	if [[ "$exit_code" == 0 ]]; then
		rm -rf "$run_dir"
	else
		echo "dev E2E artifacts retained at $run_dir" >&2
	fi
	exit "$exit_code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo "[1/6] Starting isolated PostgreSQL on 127.0.0.1:${postgres_port}"
compose up -d --wait postgres

echo "[2/6] Preparing and seeding the local Life@USTC server"
(
	cd "$server_dir"
	bun install --frozen-lockfile
	DATABASE_URL="$database_owner_url" bun run db:migrate:deploy
	psql "$database_owner_url" -X --single-transaction \
		--set="database_name=$database_name" \
		--set=app_password=runtime-test-password \
		--set=auth_password=auth-runtime-test-password \
		--set=maintenance_password=maintenance-runtime-test-password \
		--file=prisma/roles/production-runtime-bootstrap.sql
	DATABASE_URL="$database_owner_url" ALLOW_DATABASE_SEED=true \
		DEV_DEBUG_PASSWORD=dev-debug-password DEV_ADMIN_PASSWORD=dev-admin-password \
		bunx prisma db seed
	bun run build
) >"$run_dir/server-prepare.log" 2>&1

echo "[3/6] Starting the real local Worker at ${server_origin}"
# Give preview its own process group so Bun, Wrangler and workerd stop together.
set -m
(
	cd "$server_dir"
	CLOUDFLARE_HYPERDRIVE_LOCAL_CONNECTION_STRING_HYPERDRIVE="postgresql://life_ustc_runtime:runtime-test-password@${database_host}" \
	CLOUDFLARE_HYPERDRIVE_LOCAL_CONNECTION_STRING_HYPERDRIVE_AUTH="postgresql://life_ustc_auth_runtime:auth-runtime-test-password@${database_host}" \
	CLOUDFLARE_HYPERDRIVE_LOCAL_CONNECTION_STRING_HYPERDRIVE_MAINTENANCE="postgresql://life_ustc_maintenance_runtime:maintenance-runtime-test-password@${database_host}" \
	exec bun run preview --ip 127.0.0.1 --port "$server_port" \
		--inspector-ip 127.0.0.1 --inspector-port "$inspector_port" \
		--env-file "$run_dir/worker.env" --persist-to "$run_dir/server-worker" \
		--var "APP_PUBLIC_ORIGIN:$server_origin" --var AUTH_SECRET:local-bot-e2e-only
) >"$run_dir/server-preview.log" 2>&1 &
worker_pid=$!
set +m

for _ in $(seq 1 300); do
	if curl --silent --show-error --fail --max-time 2 --noproxy '*' \
		"http://127.0.0.1:${server_port}/api/health" >/dev/null 2>&1; then
		break
	fi
	if ! kill -0 "$worker_pid" >/dev/null 2>&1; then
		echo "local Life@USTC server stopped during startup" >&2
		exit 1
	fi
	sleep 1
done
curl --silent --show-error --fail --max-time 2 --noproxy '*' \
	"http://127.0.0.1:${server_port}/api/health" >/dev/null

echo "[4/6] Building the Bot and protocol E2E runner"
go build -buildvcs=false -o "$run_dir/life-ustc-bot" ./cmd/life-ustc-bot
go build -buildvcs=false -o "$run_dir/life-ustc-bot-dev-e2e" ./cmd/life-ustc-bot-dev-e2e

echo "[5/6] Running private resume/iCalendar and shared-chat routing E2E"
set -m
"$run_dir/life-ustc-bot-dev-e2e" \
	-bot "$run_dir/life-ustc-bot" \
	-server "$server_origin" \
	-run-dir "$run_dir" &
runner_pid=$!
set +m
wait "$runner_pid"
runner_pid=""

echo "[6/6] Local dev E2E passed"

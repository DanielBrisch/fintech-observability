#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
HOME_DIR="${FINTECH_OBSERVABILITY_HOME:-$HOME/.local/share/fintech-observability}"
BIN="$HOME_DIR/bin"
RUN="$HOME_DIR/run"

GRAFANA_VERSION=13.4.1
ALLOY_VERSION=1.23.0
LOKI_VERSION=3.7.11
TEMPO_VERSION=3.1.2
MIMIR_VERSION=3.2.8

SERVICES=(mimir loki tempo alloy grafana simulator)

export CONFIG_DIR="$ROOT/config"
export DATA_DIR="$HOME_DIR/data"
export LISTEN_ADDRESS=127.0.0.1
export MIMIR_URL=http://127.0.0.1:9009
export LOKI_URL=http://127.0.0.1:3100
export TEMPO_URL=http://127.0.0.1:3200
export TEMPO_OTLP_URL=http://127.0.0.1:4328
export GRAFANA_URL=http://127.0.0.1:3000
export ALLOY_OTLP_URL=http://127.0.0.1:4318

die() {
  echo "error: $*" >&2
  exit 1
}

install_package() {
  local name=$1 version=$2 sha=$3 url=$4
  local target="$BIN/$name-$version"
  [ ! -d "$target" ] || return 0

  local tmp
  tmp="$(mktemp -d "$HOME_DIR/downloading.XXXXXX")"
  local package="$tmp/package" output="$tmp/output"
  mkdir -p "$output"
  curl -fsSL --retry 3 --connect-timeout 10 -o "$package" "$url"
  if ! echo "$sha  $package" | sha256sum --check --status; then
    rm -rf "$tmp"
    echo "  $name: checksum mismatch, discarded ($url)" >&2
    return 1
  fi

  case "$name" in
    grafana) tar -xzf "$package" -C "$output" --strip-components=1 ;;
    tempo) tar -xzf "$package" -C "$output" tempo ;;
    mimir) mv "$package" "$output/mimir" ;;
    loki | alloy)
      unzip -q "$package" -d "$output"
      mv "$output/$name-linux-amd64" "$output/$name"
      ;;
  esac
  [ "$name" = grafana ] || chmod +x "$output/$name"
  mv "$output" "$target"
  rm -rf "$tmp"
  echo "  $name $version ready"
}

download() {
  mkdir -p "$BIN" "$RUN" "$DATA_DIR"
  local item missing=()
  for item in "grafana-$GRAFANA_VERSION" "alloy-$ALLOY_VERSION" "loki-$LOKI_VERSION" "tempo-$TEMPO_VERSION" "mimir-$MIMIR_VERSION"; do
    [ -d "$BIN/$item" ] || missing+=("$item")
  done
  [ ${#missing[@]} -gt 0 ] || return 0

  for item in curl unzip tar sha256sum; do
    command -v "$item" >/dev/null || die "the '$item' command is missing"
  done
  echo "Downloading ${missing[*]} (about 840 MB for the whole set)"
  local github=https://github.com/grafana pids=() pid failed=0
  install_package grafana $GRAFANA_VERSION b5b19a018c5cd20bb94b6fdbe248a1572a04a51b060e9cf4ee16275ccc8f32ba \
    "https://dl.grafana.com/oss/release/grafana-$GRAFANA_VERSION.linux-amd64.tar.gz" & pids+=($!)
  install_package alloy $ALLOY_VERSION 4f29754be839b01d336fc5cc1432a78f8e8c1dc6b827cc92d9f5adfcea5a7863 \
    "$github/alloy/releases/download/v$ALLOY_VERSION/alloy-linux-amd64.zip" & pids+=($!)
  install_package loki $LOKI_VERSION 85063c20203a7c1f24c2eaab3b057ae088a849118a1ee7828351785ce195af79 \
    "$github/loki/releases/download/v$LOKI_VERSION/loki-linux-amd64.zip" & pids+=($!)
  install_package tempo $TEMPO_VERSION 93a1ee385673eb9b9bfc1a02c7ca63493364b68f17418fb428a701f43b504b2b \
    "$github/tempo/releases/download/v$TEMPO_VERSION/tempo_${TEMPO_VERSION}_linux_amd64.tar.gz" & pids+=($!)
  install_package mimir $MIMIR_VERSION bd23ce8e62761acb67401ba056fccf83f38dcbddfe34ebda8dc2ef5a63433d64 \
    "$github/mimir/releases/download/mimir-$MIMIR_VERSION/mimir-linux-amd64" & pids+=($!)
  for pid in "${pids[@]}"; do wait "$pid" || failed=1; done
  [ $failed = 0 ] || die "a download failed; run './stack.sh download' again"
}

build() {
  local go output="$BIN/simulator.new"
  echo "Building the simulator"
  mkdir -p "$BIN"
  if ! go="$(command -v go)"; then
    go="$(command -v go.exe)" || die "Go not found (https://go.dev/dl)"
    [[ "$ROOT" == /mnt/* ]] || die "Go for Windows can't build from $ROOT; install Go inside WSL"
    output="$(wslpath -w "$BIN")\\simulator.new"
    export WSLENV="GOOS:GOARCH:CGO_ENABLED:${WSLENV:-}"
  fi
  (cd "$ROOT/simulator" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 "$go" build -buildvcs=false -trimpath -ldflags="-s -w" -o "$output" . </dev/null)
  chmod +x "$BIN/simulator.new"
  mv -f "$BIN/simulator.new" "$BIN/simulator"
}

simulator_is_stale() {
  [ ! -x "$BIN/simulator" ] || [ -n "$(find "$ROOT/simulator" -type f -newer "$BIN/simulator" -print -quit)" ]
}

health_url() {
  case "$1" in
    mimir) echo "$MIMIR_URL/ready" ;;
    loki) echo "$LOKI_URL/ready" ;;
    tempo) echo "$TEMPO_URL/ready" ;;
    alloy) echo "http://$LISTEN_ADDRESS:12345/-/ready" ;;
    grafana) echo "$GRAFANA_URL/api/health" ;;
    simulator) echo "http://$LISTEN_ADDRESS:8090/incidents" ;;
  esac
}

is_ready() {
  curl -fs -m 2 -o /dev/null "$(health_url "$1")"
}

pid_of() {
  local file="$RUN/$1.pid" pid
  [ -f "$file" ] || return 1
  pid="$(cat "$file")"
  [[ "$(readlink "/proc/$pid/exe" 2>/dev/null)" == "$BIN/$1"* ]] || return 1
  echo "$pid"
}

start() {
  local name=$1 memory_limit=$2
  shift 2
  if pid_of "$name" >/dev/null; then
    echo "  $name was already running"
    return 0
  fi
  GOMEMLIMIT="$memory_limit" setsid nohup "$@" >"$RUN/$name.log" 2>&1 </dev/null &
  echo $! >"$RUN/$name.pid"
}

wait_for() {
  local name pid i
  for name in "$@"; do
    for ((i = 0; ; i++)); do
      is_ready "$name" && break
      pid="$(cat "$RUN/$name.pid" 2>/dev/null)" || die "$name was stopped by another command while starting"
      [ -d "/proc/$pid" ] || {
        tail -n 15 "$RUN/$name.log" >&2
        die "$name crashed on startup"
      }
      [ $i -lt 90 ] || die "$name was not ready after 90 s (see: ./stack.sh logs $name)"
      sleep 1
    done
    echo "  $name ready"
  done
}

up() {
  if simulator_is_stale; then
    build
    down simulator
  fi
  download

  echo "Starting"
  cd "$HOME_DIR"
  start mimir 300MiB "$BIN/mimir-$MIMIR_VERSION/mimir" -config.file="$CONFIG_DIR/mimir/mimir.yaml" -config.expand-env=true
  start loki 180MiB "$BIN/loki-$LOKI_VERSION/loki" -config.file="$CONFIG_DIR/loki.yaml" -config.expand-env=true
  start tempo 200MiB "$BIN/tempo-$TEMPO_VERSION/tempo" -config.file="$CONFIG_DIR/tempo.yaml" -config.expand-env=true
  start alloy 180MiB "$BIN/alloy-$ALLOY_VERSION/alloy" run "$CONFIG_DIR/alloy" \
    --storage.path="$DATA_DIR/alloy" --server.http.listen-addr="$LISTEN_ADDRESS:12345" --disable-reporting
  GF_PATHS_DATA="$DATA_DIR/grafana" GF_PATHS_LOGS="$DATA_DIR/grafana/log" GF_PATHS_PLUGINS="$DATA_DIR/grafana/plugins" \
    GF_PATHS_PROVISIONING="$CONFIG_DIR/grafana/provisioning" DASHBOARDS_DIR="$CONFIG_DIR/grafana/dashboards" \
    start grafana 200MiB "$BIN/grafana-$GRAFANA_VERSION/bin/grafana" server \
    --homepath "$BIN/grafana-$GRAFANA_VERSION" --config "$CONFIG_DIR/grafana/grafana.ini"
  start simulator 64MiB "$BIN/simulator"
  wait_for "${SERVICES[@]}"
  echo
  echo "Stack ready: http://localhost:3000"
}

down() {
  local name pid i
  [ $# -gt 0 ] || set -- simulator grafana alloy tempo loki mimir
  for name in "$@"; do
    if pid="$(pid_of "$name")"; then
      kill "$pid"
      for ((i = 0; i < 300; i++)); do
        [ -d "/proc/$pid" ] || break
        sleep 0.2
      done
      if [ -d "/proc/$pid" ]; then
        echo "  $name did not stop within 60 s, killing it"
        kill -9 -- "-$pid"
      else
        echo "  $name stopped"
      fi
    fi
    rm -f "$RUN/$name.pid"
  done
}

status() {
  local name pid mb total=0 state
  printf '%-10s %-8s %8s  %s\n' SERVICE PID MEMORY STATE
  for name in "${SERVICES[@]}"; do
    if pid="$(pid_of "$name")"; then
      mb=$(ps -o rss= -s "$pid" | awk '{sum += $1} END {print int(sum / 1024)}')
      total=$((total + mb))
      if is_ready "$name"; then state=ready; else state="starting or unhealthy"; fi
      printf '%-10s %-8s %5s MB  %s\n' "$name" "$pid" "$mb" "$state"
    else
      printf '%-10s %-8s %8s  %s\n' "$name" - - stopped
    fi
  done
  echo "Total: $total MB"
}

clean() {
  local name
  for name in "${SERVICES[@]}"; do
    ! pid_of "$name" >/dev/null || die "stop everything first: ./stack.sh down"
  done
  rm -rf "$DATA_DIR"/{mimir,loki,tempo,alloy}
  echo "Metrics, logs and traces deleted. Dashboards saved in Grafana are still there."
}

usage() {
  cat <<'USAGE'
usage: ./stack.sh <command>

  up         downloads what is missing, builds the simulator and starts everything
  status     shows what is running and how much memory it uses
  logs NAME  follows the log of one service (mimir, loki, tempo, alloy, grafana, simulator)
  down       stops everything (or just one: ./stack.sh down mimir)
  clean      deletes the stored metrics, logs and traces
USAGE
}

[ "$(uname -sm)" = "Linux x86_64" ] || die "this script only runs on Linux x86_64 (on Windows, use: wsl bash ./stack.sh)"

case "${1:-}" in
  up | download | build | status | clean) "$1" ;;
  down) down "${@:2}" ;;
  logs) tail -n 40 -f "$RUN/${2:?usage: ./stack.sh logs NAME}.log" ;;
  *) usage ;;
esac

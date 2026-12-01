#!/usr/bin/env bash
# AgentFlow bind-local-CLI helper (bind-cli).
#
# Run this on your laptop or CVM to attach that machine's Codex / Claude Code CLI
# to the platform: after a role binds this runner, tasks route to the local CLI,
# while CLI login credentials stay on this machine. Unbound roles still use cloud API keys.
#
# Usage (the binding code is embedded automatically in the command copied from
# Platform → Personal → Runners):
#   curl -fsSL https://<platform-host>/runners/install.sh | bash -s -- \
#     --server https://workflow.example.com --token <runner-binding-code-or-access-token>
#
# Optional flags:
#   --name <name>          Machine display name (default: hostname)
#   --concurrency <N>      Max concurrent tasks (default: 1)
#   --bin-dir <dir>        Binary install directory (default: ~/.local/bin)
#   --from <file>          Use a locally built agentflow-runner binary
#   --download-url <URL>   Download the binary from a URL (supports {os} {arch} placeholders)
#   --source <dir>         Build from a local AgentFlow source tree when the platform does not ship a binary (requires Go)
#   --strict-https         Do not fall back to HTTP when HTTPS is unreachable
#   --service              Install a persistent service. macOS uses launchd; Linux uses a systemd user
#                          service when available, starting a systemd user instance if needed. Without
#                          systemd, run in the background instead.
#   --no-start             Install config only; do not start immediately
#   --no-auto-update       Disable automatic updates from the platform (custom binaries disable this by default)
#   --upgrade              In-place upgrade of an already-bound runner; keep config, binding, and workspaces
#   --uninstall            Uninstall: unregister with the platform, stop the service, delete files and config
#
# By default the matching OS/arch binary is downloaded from the platform
# (served by /runners/agentflow-runner). The script installs agentflow-runner plus
# cross-sandbox Git/MCP and Gate MCP helpers, writes config, and starts the daemon.
# The runner only makes outbound HTTPS calls to the platform and opens no inbound ports.

set -euo pipefail

SERVER=""
TOKEN=""
NAME=""
CONCURRENCY="1"
BIN_DIR="${HOME}/.local/bin"
LOCAL_BINARY=""
DOWNLOAD_URL=""
SOURCE_DIR=""
RUNNER_BUILD_SOURCE=""
INSTALL_SERVICE=0
NO_START=0
UNINSTALL=0
UPGRADE=0
STRICT_HTTPS=0
AUTO_UPDATE=1

while [[ $# -gt 0 ]]; do
  case "$1" in
    --server) SERVER="${2:-}"; shift 2 ;;
    --token) TOKEN="${2:-}"; shift 2 ;;
    --name) NAME="${2:-}"; shift 2 ;;
    --concurrency) CONCURRENCY="${2:-1}"; shift 2 ;;
    --bin-dir) BIN_DIR="${2:-}"; shift 2 ;;
    --from) LOCAL_BINARY="${2:-}"; shift 2 ;;
    --download-url) DOWNLOAD_URL="${2:-}"; shift 2 ;;
    --source) SOURCE_DIR="${2:-}"; shift 2 ;;
    --strict-https) STRICT_HTTPS=1; shift ;;
    --service) INSTALL_SERVICE=1; shift ;;
    --no-start) NO_START=1; shift ;;
    --no-auto-update) AUTO_UPDATE=0; shift ;;
    --upgrade) UPGRADE=1; shift ;;
    --uninstall) UNINSTALL=1; shift ;;
    *) echo "Unknown argument: $1" >&2; exit 1 ;;
  esac
done

# Custom artifacts are managed by the provider so the platform does not overwrite them.
if [[ -n "$LOCAL_BINARY" || -n "$DOWNLOAD_URL" || -n "$SOURCE_DIR" ]]; then
  AUTO_UPDATE=0
fi

fail() { echo "[bind-cli] error: $*" >&2; exit 1; }
info() { echo "[bind-cli] $*"; }
warn() { echo "[bind-cli] warning: $*" >&2; }

# systemctl --user talks to the user D-Bus. After SSH into a CVM, running as root,
# or when this shell has no login session, that bus may not exist yet and you get
# Failed to connect to bus. The system bus is usually still available: use it to
# enable linger and start user@<uid>, then point XDG_RUNTIME_DIR at /run/user/<uid>
# so the user bus appears.
prepare_systemd_user_env() {
  local uid runtime
  uid="$(id -u)"
  runtime="/run/user/${uid}"
  if [[ -z "${XDG_RUNTIME_DIR:-}" && -d "${runtime}" ]]; then
    export XDG_RUNTIME_DIR="${runtime}"
  fi
  if [[ -n "${XDG_RUNTIME_DIR:-}" && -z "${DBUS_SESSION_BUS_ADDRESS:-}" && -S "${XDG_RUNTIME_DIR}/bus" ]]; then
    export DBUS_SESSION_BUS_ADDRESS="unix:path=${XDG_RUNTIME_DIR}/bus"
  fi
}

systemd_user_reachable() {
  systemctl --user show-environment >/dev/null 2>&1
}

# Try as the current user first. On failure, retry with passwordless sudo: install
# commands often arrive via curl|bash with no TTY for a password prompt.
run_privileged() {
  if [[ "$(id -u)" -eq 0 ]]; then
    SYSTEMD_ASK_PASSWORD=0 "$@"
    return
  fi
  if SYSTEMD_ASK_PASSWORD=0 "$@" >/dev/null 2>&1; then
    return 0
  fi
  if command -v sudo >/dev/null 2>&1; then
    sudo -n "$@"
    return
  fi
  return 1
}

# quiet: connect to the bus without printing status. Return 0 when systemctl --user works.
ensure_systemd_user_bus() {
  local announce="${1:-announce}" uid runtime user_name linger_ok attempt
  uid="$(id -u)"
  user_name="$(id -un)"
  runtime="/run/user/${uid}"
  linger_ok=0
  command -v systemctl >/dev/null 2>&1 || return 1
  SYSTEMD_ASK_PASSWORD=0 systemctl show --property=Version >/dev/null 2>&1 || return 1
  prepare_systemd_user_env
  if systemd_user_reachable; then
    return 0
  fi
  if [[ "${announce}" == announce ]]; then
    info "No systemd user bus yet; starting a user instance for ${user_name}..."
  fi
  if command -v loginctl >/dev/null 2>&1 && run_privileged loginctl enable-linger "${user_name}" >/dev/null 2>&1; then
    linger_ok=1
  fi
  run_privileged systemctl start "user@${uid}.service" >/dev/null 2>&1 || true
  if [[ -z "${XDG_RUNTIME_DIR:-}" || -S "${runtime}/bus" ]]; then
    export XDG_RUNTIME_DIR="${runtime}"
  fi
  attempt=0
  while [[ "${attempt}" -lt 10 ]]; do
    attempt=$((attempt + 1))
    if [[ -S "${runtime}/bus" && -z "${DBUS_SESSION_BUS_ADDRESS:-}" ]]; then
      export DBUS_SESSION_BUS_ADDRESS="unix:path=${runtime}/bus"
    fi
    if systemd_user_reachable; then
      if [[ "${announce}" == announce ]]; then
        if [[ "${linger_ok}" -eq 1 ]]; then
          info "Connected to the systemd user bus; the service will keep running after logout"
        else
          info "Connected to the systemd user bus"
        fi
      fi
      return 0
    fi
    sleep 0.2
  done
  return 1
}

require_systemd_user_bus() {
  if ensure_systemd_user_bus; then
    return 0
  fi
  if ! command -v systemctl >/dev/null 2>&1 || ! SYSTEMD_ASK_PASSWORD=0 systemctl show --property=Version >/dev/null 2>&1; then
    fail "No usable systemd on this system; cannot install a persistent service. Omit --service to run in the foreground of this terminal"
  fi
  if [[ "$(id -u)" -eq 0 ]]; then
    fail "Could not start the systemd user instance. Confirm systemd-logind is running, then reinstall"
  fi
  fail "Cannot connect to the systemd user bus. Run: sudo loginctl enable-linger $(id -un), then rerun the install command"
}

# Containers and cloud IDEs often ship systemctl even when PID 1 is not systemd.
linux_has_systemd() {
  command -v systemctl >/dev/null 2>&1 || return 1
  SYSTEMD_ASK_PASSWORD=0 systemctl show --property=Version >/dev/null 2>&1
}

shell_quote() { printf '%q' "$1"; }

# Decide whether pid is actually running run-service.sh: argv[0] is this script, or
# argv[0] is bash/sh and argv[1] is this script. The PID file may hold a stale value
# from before a restart that another process reused; viewers/editors (less, vim, …)
# also show this path on their command line and must not count.
is_background_runner_pid() {
  local pid="$1"
  local -a args=()
  [[ "$pid" =~ ^[0-9]+$ ]] || return 1
  if [[ -r "/proc/${pid}/cmdline" ]]; then
    mapfile -d '' -t args < "/proc/${pid}/cmdline" 2>/dev/null || return 1
  else
    read -r -a args <<< "$(ps -o args= -p "$pid" 2>/dev/null || true)" || true
  fi
  [[ "${#args[@]}" -gt 0 ]] || return 1
  [[ "${args[0]}" == "$BACKGROUND_SCRIPT" ]] && return 0
  case "${args[0]##*/}" in
    bash|sh) [[ "${args[1]:-}" == "$BACKGROUND_SCRIPT" ]] ;;
    *) return 1 ;;
  esac
}

# Only signal a run-service.sh process whose command line was verified. If the PID
# file is stale, just delete it; if missing/expired, find a still-running
# run-service.sh via /proc command lines.
stop_background_runner() {
  local pid="" proc
  local -a pids=()
  if [[ -f "$BACKGROUND_PID" ]]; then
    pid="$(tr -d '[:space:]' < "$BACKGROUND_PID" 2>/dev/null || true)"
    rm -f "$BACKGROUND_PID"
  fi
  if [[ -n "$pid" ]] && is_background_runner_pid "$pid"; then
    pids+=("$pid")
  fi
  if [[ -n "$BACKGROUND_SCRIPT" && -d /proc ]]; then
    for proc in /proc/[0-9]*; do
      proc="${proc#/proc/}"
      [[ "$proc" == "$pid" || "$proc" == "$$" ]] && continue
      is_background_runner_pid "$proc" && pids+=("$proc")
    done
  fi
  [[ "${#pids[@]}" -gt 0 ]] || return 0
  for proc in "${pids[@]}"; do
    kill -TERM "$proc" >/dev/null 2>&1 || true
  done
  sleep 0.2
  for proc in "${pids[@]}"; do
    pkill -P "$proc" >/dev/null 2>&1 || true
  done
}

# Read the current user's crontab into CRONTAB_CURRENT. Return 0 on success or when
# there is clearly no crontab yet; other failures (permissions, unreadable spool)
# return 1 and put the reason in CRONTAB_ERROR. Callers must abandon rewrites on
# failure: treating a read failure as an empty table would overwrite existing jobs.
read_user_crontab() {
  local err_file status=0
  CRONTAB_CURRENT=""
  CRONTAB_ERROR=""
  err_file="$(mktemp "${TMPDIR:-/tmp}/bind-cli-crontab.XXXXXX")" || {
    CRONTAB_ERROR="Could not create temporary file"
    return 1
  }
  CRONTAB_CURRENT="$(crontab -l 2>"$err_file")" || status=$?
  CRONTAB_ERROR="$(head -n 1 "$err_file" 2>/dev/null || true)"
  rm -f "$err_file"
  [[ "$status" -eq 0 ]] && return 0
  CRONTAB_CURRENT=""
  if [[ "$CRONTAB_ERROR" == *"no crontab for"* ]]; then
    CRONTAB_ERROR=""
    return 0
  fi
  [[ -n "$CRONTAB_ERROR" ]] || CRONTAB_ERROR="crontab -l exit code ${status}"
  return 1
}

remove_background_reboot_hook() {
  command -v crontab >/dev/null 2>&1 || return 0
  local filtered
  if ! read_user_crontab; then
    warn "Failed to read crontab (${CRONTAB_ERROR}); left crontab unchanged. If an # agentflow-runner reboot entry exists, delete it manually"
    return 0
  fi
  [[ "$CRONTAB_CURRENT" == *"# agentflow-runner"* ]] || return 0
  filtered="$(printf '%s\n' "$CRONTAB_CURRENT" | grep -v '# agentflow-runner' || true)"
  printf '%s\n' "$filtered" | crontab - >/dev/null 2>&1 ||
    warn "Failed to write crontab back; delete the # agentflow-runner reboot entry manually"
}

install_background_reboot_hook() {
  command -v crontab >/dev/null 2>&1 || return 0
  [[ "$BACKGROUND_SCRIPT" != *" "* && "$RUNNER_HOME" != *" "* ]] || return 0
  local entry
  if ! read_user_crontab; then
    warn "Failed to read crontab (${CRONTAB_ERROR}); skipped reboot autostart to avoid overwriting existing jobs. The runner is still running in the background for this session"
    return 0
  fi
  entry="@reboot ${BACKGROUND_SCRIPT} >> ${RUNNER_HOME}/runner.log 2>&1 # agentflow-runner"
  {
    if [[ -n "$CRONTAB_CURRENT" ]]; then
      printf '%s\n' "$CRONTAB_CURRENT" | grep -v '# agentflow-runner' || true
    fi
    printf '%s\n' "$entry"
  } | crontab - >/dev/null 2>&1 ||
    warn "Failed to write crontab; reboot autostart was not installed. The runner is still running in the background for this session"
}

launch_background_wrapper() {
  mkdir -p "$RUNNER_HOME"
  if command -v nohup >/dev/null 2>&1; then
    nohup "$BACKGROUND_SCRIPT" >> "${RUNNER_HOME}/runner.log" 2>&1 < /dev/null &
  else
    "$BACKGROUND_SCRIPT" >> "${RUNNER_HOME}/runner.log" 2>&1 < /dev/null &
  fi
  echo "$!" > "$BACKGROUND_PID"
  disown "$!" >/dev/null 2>&1 || true
}

# Without systemd, keep the runner in the background so install does not stop on an opaque error.
start_background_runner() {
  local arg
  stop_background_runner
  {
    echo '#!/usr/bin/env bash'
    # @reboot runs this script directly (not via launch_background_wrapper); the script
    # writes its own PID file so it still points at the current process after reboot.
    echo "echo \$\$ > $(shell_quote "$BACKGROUND_PID")"
    echo "trap '' HUP"
    echo 'child=0'
    echo 'trap '\''if [[ "$child" != 0 ]]; then kill "$child" 2>/dev/null || true; fi; exit 0'\'' TERM INT'
    echo "export PATH=$(shell_quote "$USER_PATH")"
    echo "export AGENTFLOW_GATE_MCP_BINARY=$(shell_quote "$GATE_BINARY_PATTERN")"
    echo 'while true; do'
    printf '  %s' "$(shell_quote "$BINARY")"
    for arg in "${RUN_ARGS[@]}"; do
      printf ' %s' "$(shell_quote "$arg")"
    done
    echo ' &'
    echo '  child=$!'
    echo '  wait "$child" || true'
    echo '  sleep 5'
    echo 'done'
  } > "$BACKGROUND_SCRIPT"
  chmod 700 "$BACKGROUND_SCRIPT"
  launch_background_wrapper
  install_background_reboot_hook
  info "Install complete; running in the background. Logs: ${RUNNER_HOME}/runner.log"
}

restart_background_runner() {
  [[ -x "$BACKGROUND_SCRIPT" ]] || fail "Background start script not found; cannot upgrade in place"
  stop_background_runner
  launch_background_wrapper
  install_background_reboot_hook
  info "In-place upgrade complete and background process restarted; machine binding and workspaces are unchanged"
}

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
ARCH="$(uname -m)"
case "$ARCH" in
  arm64|aarch64) ARCH="arm64" ;;
  x86_64|amd64) ARCH="amd64" ;;
  *) fail "Unsupported architecture: $ARCH" ;;
esac
[[ "$OS" == "darwin" || "$OS" == "linux" ]] || fail "Unsupported OS: ${OS} (on Windows use the PowerShell install path)"

# Use the Mach-O slices instead of uname. A universal Runner installed under
# Rosetta can later be launched natively by launchd. List the native slice first.
macos_runner_arches() {
  local header="" entry_size little=0 arches
  if [[ -f "$1" ]]; then
    header="$(LC_ALL=C od -An -v -t x1 -N 8 "$1" | tr -d '[:space:]')"
  fi
  case "$header" in
    cffaedfe07000001) printf '%s\n' amd64; return ;;
    cffaedfe0c000001) printf '%s\n' arm64; return ;;
    cafebabe*) entry_size=20 ;;
    cafebabf*) entry_size=32 ;;
    bebafeca*) entry_size=20; little=1 ;;
    bfbafeca*) entry_size=32; little=1 ;;
    *) printf '%s\n' "$ARCH"; return ;;
  esac
  # A fat header is eight bytes. Bound the read to the architecture table
  # and accept only the CPU types for which we distribute Linux companions.
  arches=$(LC_ALL=C od -An -v -t u1 -N 4104 "$1" |
    awk -v stride="$entry_size" -v little="$little" '
      { for (i = 1; i <= NF; i++) bytes[count++] = $i }
      function word(offset,   i, value) {
        for (i = 0; i < 4; i++) value = 256 * value + bytes[offset + (little ? 3-i : i)]
        return value
      }
      END {
        slices = word(4)
        if (slices < 1 || 8 + slices * stride > count) exit 1
        for (slice = 0; slice < slices; slice++) {
          cpu = word(8 + slice * stride)
          if (cpu == 16777223) amd64 = 1
          if (cpu == 16777228) arm64 = 1
        }
        if (amd64 && arm64) print "arm64 amd64"
        else if (amd64) print "amd64"
        else if (arm64) print "arm64"
      }') || arches=""
  # uname reports x86_64 under Rosetta too. Intel Macs can use only amd64.
  if [[ "$arches" == "arm64 amd64" && "$ARCH" == "amd64" &&
        "$(PATH="$PATH:/usr/sbin" sysctl -n hw.optional.arm64 2>/dev/null || true)" != "1" ]]; then
    arches="amd64"
  fi
  printf '%s\n' "${arches:-$ARCH}"
}

RUNNER_HOME="${HOME}/.agentflow-runner"
ENV_FILE="${RUNNER_HOME}/env"
STATE_FILE="${RUNNER_HOME}/state.json"
BINARY="${BIN_DIR}/agentflow-runner"
GATE_BINARY_PATTERN="${BIN_DIR}/agentflow-gate-mcp-{os}-{arch}"
PLIST="${HOME}/Library/LaunchAgents/com.agentflow.runner.plist"
UNIT="${HOME}/.config/systemd/user/agentflow-runner.service"
BACKGROUND_SCRIPT="${RUNNER_HOME}/run-service.sh"
BACKGROUND_PID="${RUNNER_HOME}/service.pid"

# ---------- uninstall ----------
if [[ "$UNINSTALL" == "1" ]]; then
  info "Stopping and removing agentflow-runner..."

  # Stop the daemon first so a surviving process cannot re-register with the
  # bootstrap token after unregister returns; keep state/env for the unregister call below.
  if [[ "$OS" == "darwin" ]]; then
    [[ -f "$PLIST" ]] && launchctl unload "$PLIST" >/dev/null 2>&1 || true
  else
    stop_background_runner
    ensure_systemd_user_bus quiet || true
    systemctl --user stop agentflow-runner.service >/dev/null 2>&1 || true
  fi
  pkill -f 'agentflow-runner -server' >/dev/null 2>&1 || true

  # Read server URL and session token from state.json and call the unregister API
  # directly. This does not depend on daemon binary version: even an old daemon
  # without proactive unregister still lets the server drop the machine record immediately.
  if [[ -f "$STATE_FILE" ]]; then
    SERVER_FROM_STATE=$(sed -n 's/.*"serverUrl"\s*:\s*"\([^"]*\)".*/\1/p' "$STATE_FILE" 2>/dev/null || true)
    SESSION_TOKEN=$(sed -n 's/.*"sessionToken"\s*:\s*"\([^"]*\)".*/\1/p' "$STATE_FILE" 2>/dev/null || true)
    if [[ -n "$SESSION_TOKEN" ]]; then
      # Read server URL from the env file (state.json may omit serverUrl)
      if [[ -z "$SERVER_FROM_STATE" ]] && [[ -f "$ENV_FILE" ]]; then
        SERVER_FROM_STATE=$(sed -n 's/^AGENTFLOW_SERVER_URL=//p' "$ENV_FILE" 2>/dev/null | head -1 || true)
      fi
      if [[ -n "$SERVER_FROM_STATE" ]]; then
        info "Notifying platform to unregister the machine..."
        curl -fsSL -X POST -H "Authorization: Bearer $SESSION_TOKEN" \
          -H "Content-Type: application/json" -d '{}' \
          "$SERVER_FROM_STATE/runners/deregister" >/dev/null 2>&1 \
          && info "Platform unregistered the machine" \
          || info "Failed to notify the platform (possibly a network issue; the server will clean up after heartbeat timeout)"
      fi
    fi
  fi

  if [[ "$OS" == "darwin" ]]; then
    if [[ -f "$PLIST" ]]; then
      launchctl unload "$PLIST" >/dev/null 2>&1 || true
      rm -f "$PLIST"
      info "Removed launchd service"
    fi
  else
    if [[ -f "$BACKGROUND_SCRIPT" || -f "$BACKGROUND_PID" ]]; then
      stop_background_runner
      remove_background_reboot_hook
      rm -f "$BACKGROUND_SCRIPT"
      info "Stopped background process"
    fi
    if [[ -f "$UNIT" ]]; then
      ensure_systemd_user_bus quiet || true
      systemctl --user disable --now agentflow-runner.service >/dev/null 2>&1 || true
      rm -f "$UNIT"
      systemctl --user daemon-reload >/dev/null 2>&1 || true
      info "Removed systemd service"
    fi
  fi
  # Reclaim runner-owned containers and temp images that may remain after a crash.
  # Names are strictly agentflow-rt-* so control-plane or user containers are untouched.
  if command -v docker >/dev/null 2>&1; then
    while IFS= read -r container; do
      [[ -n "$container" ]] || continue
      docker rm -f "$container" >/dev/null 2>&1 || true
    done < <(docker ps -aq --filter 'name=^/agentflow-rt-' 2>/dev/null || true)
    while IFS= read -r image; do
      [[ -n "$image" ]] || continue
      docker rmi -f "$image" >/dev/null 2>&1 || true
    done < <(docker images --format '{{.Repository}}' 2>/dev/null | awk '/^agentflow-tmp-rt-/' || true)
    info "Cleaned runner Docker sandboxes and temporary images"
  fi
  if [[ "$OS" == "darwin" ]]; then
    read -r -a runner_arches <<< "$(macos_runner_arches "$BINARY")"
    for runner_arch in "${runner_arches[@]}"; do
      rm -f "${BIN_DIR}/agentflow-runner-linux-${runner_arch}"
    done
  fi
  rm -f "$BINARY"
  rm -f "${BIN_DIR}"/agentflow-gate-mcp-darwin-amd64 \
    "${BIN_DIR}"/agentflow-gate-mcp-darwin-arm64 \
    "${BIN_DIR}"/agentflow-gate-mcp-linux-amd64 \
    "${BIN_DIR}"/agentflow-gate-mcp-linux-arm64
  rm -rf "$RUNNER_HOME"
  info "Deleted binary ${BINARY}"
  info "Deleted config directory and all workspaces ${RUNNER_HOME}"
  info "Uninstall complete."
  exit 0
fi

if [[ "$UPGRADE" == "1" ]]; then
  [[ -f "$ENV_FILE" && -f "$STATE_FILE" && -f "$BINARY" ]] || fail "No complete runner install found; cannot upgrade in place"
  if [[ -z "$SERVER" ]]; then
    SERVER=$(sed -n 's/^AGENTFLOW_SERVER_URL=//p' "$ENV_FILE" | head -1)
  fi
else
  [[ -n "$TOKEN" ]] || fail "Provide --token (a runner binding code, or an admin-issued access token)"
fi
[[ -n "$SERVER" ]] || fail "Provide --server <platform URL or hostname>"

# Prefer HTTPS by default. Fall back only for connect/DNS/timeout/TLS failures.
# If HTTPS is reachable but returns an HTTP error, do not fall back—avoid treating
# a server failure as network isolation.
probe_server() {
  curl -fsS --connect-timeout 3 --max-time 8 "$1/runners/health" >/dev/null 2>&1
}

resolve_server() {
  local requested="${SERVER%/}" host https_url http_url status
  case "$requested" in
    http://*)
      SERVER="$requested"
      echo "[bind-cli] warning: using plaintext HTTP; binding codes and task traffic are only for trusted internal networks" >&2
      return
      ;;
    https://*) host="${requested#https://}" ;;
    *://*) fail "--server only supports http://, https://, or a hostname without a scheme" ;;
    *) host="$requested" ;;
  esac
  [[ -n "$host" ]] || fail "--server hostname cannot be empty"
  https_url="https://${host}"
  http_url="http://${host}"
  info "Probing platform connectivity; preferring ${https_url}"
  if probe_server "$https_url"; then
    SERVER="$https_url"
    return
  else
    status=$?
  fi
  if [[ "$STRICT_HTTPS" == "1" ]]; then
    fail "HTTPS connection failed (curl exit ${status}) and --strict-https is enabled"
  fi
  case "$status" in
    5|6|7|28|35|60) ;;
    *) fail "HTTPS responded but the health check failed (curl exit ${status}); stopping instead of falling back unsafely" ;;
  esac
  info "HTTPS is unreachable; trying fallback to ${http_url}"
  if ! probe_server "$http_url"; then
    fail "Neither HTTPS nor HTTP can reach the platform; check DNS, firewall, and service ports"
  fi
  SERVER="$http_url"
  echo "[bind-cli] warning: automatically fell back to plaintext HTTP; use only on trusted isolated networks" >&2
}

resolve_server

# ---------- 0. Preflight local CLIs ----------
# Mirror runner extraSearchPaths: a systemd/launchd or non-login shell may omit
# ~/.local/bin even when Cursor/Codex live there.
cli_probe_path() {
  local name="$1" candidate
  if candidate="$(command -v "$name" 2>/dev/null)" && [[ -n "$candidate" ]]; then
    printf '%s\n' "$candidate"
    return 0
  fi
  candidate="${HOME}/.local/bin/${name}"
  if [[ -x "$candidate" && -f "$candidate" ]]; then
    printf '%s\n' "$candidate"
    return 0
  fi
  return 1
}

# Cursor installs as cursor-agent (often under ~/.local/bin). The installer may
# also provide an `agent` alias; only treat that name as Cursor when the
# resolved binary is cursor-agent or --version/--help text identifies Cursor.
find_cursor_cli() {
  local path resolved version help
  if path="$(cli_probe_path cursor-agent)"; then
    printf '%s\n' "$path"
    return 0
  fi
  if ! path="$(command -v agent 2>/dev/null)" || [[ -z "$path" ]]; then
    return 1
  fi
  resolved="$(readlink "$path" 2>/dev/null || true)"
  if [[ -z "$resolved" ]]; then
    resolved="$path"
  elif [[ "$resolved" != /* ]]; then
    resolved="$(cd "$(dirname "$path")" 2>/dev/null && pwd)/$resolved"
  fi
  case "${resolved##*/}" in
    cursor-agent|cursor-agent.*)
      printf '%s\n' "$path"
      return 0
      ;;
  esac
  version="$("$path" --version 2>/dev/null | head -1 || true)"
  help="$("$path" --help 2>/dev/null | head -20 || true)"
  if [[ "$version" == *[Cc]ursor* || "$help" == *[Cc]ursor* || "$help" == *cursor-agent* ]]; then
    printf '%s\n' "$path"
    return 0
  fi
  return 1
}

report_cli_found() {
  local label="$1" path="$2" version
  version="$("$path" --version 2>/dev/null | head -1 || echo version unknown)"
  info "  Found ${label}: ${path}（${version}）"
}

info "Detecting local Agent CLIs..."
for cli in claude codex codebuddy; do
  if path="$(cli_probe_path "$cli")"; then
    report_cli_found "$cli" "$path"
  else
    echo "[bind-cli] note: ${cli} not found; this CLI will not be bound (finish CLI login, then rerun this script)" >&2
  fi
done
if CURSOR_CLI_PATH="$(find_cursor_cli)"; then
  report_cli_found "cursor-agent" "$CURSOR_CLI_PATH"
else
  echo "[bind-cli] note: cursor-agent not found; this CLI will not be bound (install with curl https://cursor.com/install -fsS | bash, run cursor-agent login or set CURSOR_API_KEY, then rerun this script)" >&2
fi

# ---------- 0.5 Agent browser ----------
# Docker sandboxes ship a browser sidecar; local execution (runner/local/seatbelt) needs host Chromium.
find_chromium() {
  local name path
  for name in chromium chromium-browser google-chrome-stable google-chrome; do
    if path="$(command -v "$name" 2>/dev/null)"; then printf '%s\n' "$path"; return 0; fi
  done
  for path in "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" "/Applications/Chromium.app/Contents/MacOS/Chromium" \
    "$HOME"/.cache/ms-playwright/chromium-*/chrome-linux*/chrome \
    "$HOME"/Library/Caches/ms-playwright/chromium-*/chrome-mac*/"Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing"; do
    if [[ -x "$path" ]]; then printf '%s\n' "$path"; return 0; fi
  done
  return 1
}
case "$(printf '%s' "${AGENTFLOW_BROWSER:-}" | tr '[:upper:]' '[:lower:]')" in
  off|0|false|no)
    info "AGENTFLOW_BROWSER=${AGENTFLOW_BROWSER}; skipping Agent browser detection"
    ;;
  *)
    info "Detecting Agent browser..."
    if CHROMIUM_PATH="$(find_chromium)"; then
      info "  Found Chromium: ${CHROMIUM_PATH}"
    elif command -v npx >/dev/null 2>&1; then
      info "  Chromium not found; installing Playwright Chromium into the user cache (no sudo)..."
      # A stalled download must not hang the whole bind; it only costs browser tools.
      install_limit=""
      if command -v timeout >/dev/null 2>&1; then install_limit="timeout 600"; fi
      PLAYWRIGHT_DOWNLOAD_HOST="${PLAYWRIGHT_DOWNLOAD_HOST:-https://npmmirror.com/mirrors/playwright}" $install_limit npx -y playwright install chromium >/dev/null 2>&1 || true
      if CHROMIUM_PATH="$(find_chromium)"; then
        info "  Installed Chromium: ${CHROMIUM_PATH}"
      else
        echo "[bind-cli] note: Chromium install failed; local tasks will have no browser tools (docker sandboxes are unaffected)" >&2
      fi
    else
      echo "[bind-cli] note: Chromium not found and npx unavailable; local tasks will have no browser tools. Install Chrome and rerun this script" >&2
    fi
    ;;
esac

# ---------- 1. Install binary ----------
download_runner_binary() {
  local target_os="$1" url
  if [[ -n "$DOWNLOAD_URL" && ( "$target_os" == "$OS" || "$DOWNLOAD_URL" == *"{os}"* ) ]]; then
    url="${DOWNLOAD_URL//\{os\}/$target_os}"
    url="${url//\{arch\}/$ARCH}"
  else
    url="${SERVER}/runners/agentflow-runner?os=${target_os}&arch=${ARCH}"
  fi
  info "Downloading agentflow-runner from ${url} (${target_os}/${ARCH})..."
  curl -fsSL "$url" -o "$TEMP_BINARY" && [[ -s "$TEMP_BINARY" ]]
}

build_runner_binary() {
  local target_os="$1" source="$2" command="${3:-agentflow-runner}" output="$TEMP_BINARY"
  [[ "$output" == /* ]] || output="$PWD/$output"
  info "Building ${command} from source ${source} (${target_os}/${ARCH})..."
  (cd "$source" && CGO_ENABLED=0 GOOS="$target_os" GOARCH="$ARCH" go build -o "$output" "./cmd/$command")
}

publish_runner_binary() {
  [[ -s "$TEMP_BINARY" ]] || fail "Downloaded or built runner binary is empty"
  chmod +x "$TEMP_BINARY"
  mv -f "$TEMP_BINARY" "$1"
  TEMP_BINARY=""
}

stage_runner_binary() {
  mkdir -p "$BIN_DIR"
  TEMP_BINARY=$(mktemp "${BIN_DIR}/.agentflow-runner.XXXXXX")
  if [[ -n "$LOCAL_BINARY" ]]; then
    [[ -f "$LOCAL_BINARY" ]] || fail "Local binary does not exist: $LOCAL_BINARY"
    cp "$LOCAL_BINARY" "$TEMP_BINARY"
  elif [[ -n "$DOWNLOAD_URL" ]]; then
    download_runner_binary "$OS"
  else
    # Default: platform ships the matching OS/arch binary; no local Go toolchain needed.
    if download_runner_binary "$OS"; then
      :
    else
      # Platform is not shipping binaries: fall back to a local source build (--source or cwd checkout).
      AUTO_UPDATE=0
      RUNNER_BUILD_SOURCE="${SOURCE_DIR:-$PWD}"
      if [[ ! -d "$RUNNER_BUILD_SOURCE/cmd/agentflow-runner" ]]; then
        fail "Platform did not provide a binary and no source was found. Pick one:
  1) A platform admin sets AGENTFLOW_SOURCE_ROOT (source dir) or AGENTFLOW_RUNNER_BINARY (prebuilt binary), then restarts the service
  2) Rerun with --source <AgentFlow source dir> (requires local Go)
  3) Rerun with --from <path to a built agentflow-runner binary>"
      fi
      command -v go >/dev/null 2>&1 || fail "Go is not installed locally, so a source build is not possible; provide a binary with --from"
      build_runner_binary "$OS" "$RUNNER_BUILD_SOURCE" \
        || fail "Source build failed; check the Go version (needs 1.22+) or use --from"
    fi
  fi
  [[ -s "$TEMP_BINARY" ]] || fail "Downloaded or built runner binary is empty"
}

is_linux_runner_binary() {
  local binary="$1" machine size layout offset table_size
  case "${2:-$ARCH}" in
    amd64) machine=62 ;;
    arm64) machine=183 ;;
    *) return 1 ;;
  esac
  size=$(wc -c < "$binary") || return 1
  local decode_bytes='
    { for (i = 1; i <= NF; i++) bytes[count++] = $i }
    function little_endian(offset, width,   i, value) {
      for (i = width - 1; i >= 0; i--) value = 256 * value + bytes[offset + i]
      return value
    }'
  # ELF64 starts with 64 bytes, followed by a table of 56-byte program headers.
  layout=$(LC_ALL=C od -An -v -t u1 -N 64 "$binary" |
    awk -v machine="$machine" -v size="$size" "$decode_bytes"'
      END {
        if (count != 64 || bytes[0] != 127 || bytes[1] != 69 ||
            bytes[2] != 76 || bytes[3] != 70 || bytes[4] != 2 ||
            bytes[5] != 1 || bytes[6] != 1 || (bytes[7] != 0 && bytes[7] != 3)) exit 1
        type = little_endian(16, 2)
        offset = little_endian(32, 8)
        num = little_endian(56, 2)
        if ((type != 2 && type != 3) || little_endian(18, 2) != machine ||
            little_endian(54, 2) != 56 || num == 0 || num * 56 > 65536 ||
            offset < 64 || num * 56 > size - offset) exit 1
        printf "%.0f %d\n", offset, num * 56
      }') || return 1
  read -r offset table_size <<< "$layout"
  # The header can be valid even when the server only has part of the file.
  LC_ALL=C od -An -v -t u1 -j "$offset" -N "$table_size" "$binary" |
    awk -v size="$size" -v table_size="$table_size" "$decode_bytes"'
      END {
        if (count != table_size) exit 1
        for (header = 0; header < count; header += 56) {
          type = little_endian(header, 4)
          flags = little_endian(header + 4, 4)
          offset = little_endian(header + 8, 8)
          file_size = little_endian(header + 32, 8)
          if (type != 0 && file_size > 0 && (offset > size || file_size > size - offset)) exit 1
          if (type != 1) continue
          if (file_size > little_endian(header + 40, 8)) exit 1
          if (file_size > 0 && flags % 2 == 1) executable = 1
        }
        if (!executable) exit 1
      }'
}

is_usable_docker_runner_helper() {
  # The runtime copies the source into the sandbox with executable mode.
  [[ -r "$1" && -f "$1" ]] || return 1
  # A custom installer may also provide an executable script wrapper.
  [[ "$(LC_ALL=C od -An -v -t x1 -N 2 "$1" | tr -d '[:space:]')" == 2321 ]] ||
    is_linux_runner_binary "$1" "${2:-$ARCH}"
}

stage_docker_runner_binary() {
  local source="${SOURCE_DIR:-$PWD}"
  if [[ -n "$RUNNER_BUILD_SOURCE" ]]; then
    build_runner_binary linux "$RUNNER_BUILD_SOURCE" && is_linux_runner_binary "$TEMP_BINARY"
    return
  fi
  if download_runner_binary linux && is_linux_runner_binary "$TEMP_BINARY"; then
    return 0
  fi
  [[ -d "$source/cmd/agentflow-runner" ]] && command -v go >/dev/null 2>&1 &&
    build_runner_binary linux "$source" && is_linux_runner_binary "$TEMP_BINARY"
}

install_docker_runner_binary() {
  # A custom host runner may have a matching helper managed by its installer.
  # A per-OS download URL can replace the helper when it is the selected source.
  if [[ -n "$LOCAL_BINARY" || -n "$RUNNER_BUILD_SOURCE" ||
        ( "$DOWNLOAD_URL" != *"{os}"* && ( -n "$DOWNLOAD_URL" || -n "$SOURCE_DIR" ) ) ]] &&
      is_usable_docker_runner_helper "$DOCKER_RUNNER_BINARY"; then
    info "Keeping the custom Runner Linux Git/MCP helper: ${DOCKER_RUNNER_BINARY}"
    return
  fi
  local helper_dir
  helper_dir=$(dirname "$DOCKER_RUNNER_BINARY")
  if [[ -d "$DOCKER_RUNNER_BINARY" || "$DOCKER_RUNNER_BINARY" -ef "$BINARY" ]] ||
     ! mkdir -p "$helper_dir" || ! TEMP_BINARY=$(mktemp "${helper_dir}/.agentflow-runner.XXXXXX"); then
    warn "Could not prepare the Linux Git/MCP helper install path: ${DOCKER_RUNNER_BINARY}"
    return
  fi
  if stage_docker_runner_binary; then
    publish_runner_binary "$DOCKER_RUNNER_BINARY"
    return
  fi
  rm -f "$TEMP_BINARY"
  TEMP_BINARY=""
  warn "Could not obtain a valid Linux/${ARCH} Git/MCP helper; Docker workspaces need that file: ${DOCKER_RUNNER_BINARY}"
}

TEMP_BINARY=""
STAGED_RUNNER=""
trap '[[ -z "$TEMP_BINARY" ]] || rm -f "$TEMP_BINARY"; [[ -z "$STAGED_RUNNER" ]] || rm -f "$STAGED_RUNNER"' EXIT
stage_runner_binary
STAGED_RUNNER="$TEMP_BINARY"
TEMP_BINARY=""

saved_runner_binary_pattern() {
  awk 'sub(/^AGENTFLOW_RUNNER_BINARY=/, "") { print; exit }' "$ENV_FILE"
}

normalize_runner_binary_pattern() {
  local pattern="$1" working_dir="$2"
  # Keep the template expansion in sync with runtime.DockerRunnerHelperPath.
  pattern="${pattern#"${pattern%%[![:space:]]*}"}"
  pattern="${pattern%"${pattern##*[![:space:]]}"}"
  if [[ "$pattern" == *"{os}"* && "$pattern" != /* ]]; then
    pattern="${working_dir%/}/$pattern"
  fi
  printf '%s\n' "$pattern"
}

installed_macos_runner_binary_pattern() {
  local pattern working_dir
  if [[ -f "$PLIST" ]] &&
     pattern=$(/usr/bin/plutil -extract EnvironmentVariables.AGENTFLOW_RUNNER_BINARY raw "$PLIST" 2>/dev/null); then
    working_dir=$(/usr/bin/plutil -extract WorkingDirectory raw "$PLIST" 2>/dev/null) || working_dir="/"
    normalize_runner_binary_pattern "$pattern" "${working_dir:-/}"
  else
    pattern=$(saved_runner_binary_pattern)
    normalize_runner_binary_pattern "$pattern" "$PWD"
  fi
}

configure_macos_docker_runner_helper() {
  local pattern
  pattern=$(normalize_runner_binary_pattern "${AGENTFLOW_RUNNER_BINARY-$1}" "$PWD")
  if [[ "${#runner_arches[@]}" -gt 1 && "$pattern" == *"{os}"* && "$pattern" != *"{arch}"* ]]; then
    fail "A universal macOS Runner needs a Linux Git/MCP helper for each architecture; include {arch} in AGENTFLOW_RUNNER_BINARY"
  fi
  export AGENTFLOW_RUNNER_BINARY="$pattern"
}

macos_docker_runner_helper_path() {
  local target_arch="$1" pattern="$2" target="${BIN_DIR}/agentflow-runner-linux-${1}"
  if [[ "$pattern" == *"{os}"* ]]; then
    target="${pattern//\{os\}/linux}"
    target="${target//\{arch\}/$target_arch}"
  fi
  printf '%s\n' "$target"
}

canonical_helper_target() {
  local target="$1" dir
  dir=$(dirname "$target")
  (mkdir -p "$dir" && cd -P "$dir" && printf '%s/%s\n' "$PWD" "${target##*/}")
}

check_macos_helper_paths() {
  local host_target target resolved runner_arch previous_target="" previous_resolved=""
  host_target=$(canonical_helper_target "$BINARY")
  for runner_arch in "${runner_arches[@]}"; do
    target=$(macos_docker_runner_helper_path "$runner_arch" "$AGENTFLOW_RUNNER_BINARY")
    # Compare physical parents even on fresh installs, where -ef cannot
    # compare inodes yet. Unavailable helper destinations are warned about
    # by the installer when it tries to stage the companion.
    resolved=$(canonical_helper_target "$target" 2>/dev/null) || resolved=""
    if [[ "$target" -ef "$BINARY" ]] || [[ -n "$resolved" && "$resolved" == "$host_target" ]]; then
      fail "Linux Git/MCP helper path matches the macOS Runner: ${target}"
    fi
    if [[ -n "$previous_target" && "$target" -ef "$previous_target" ]] ||
       [[ -n "$resolved" && "$resolved" == "$previous_resolved" ]]; then
      fail "Linux Git/MCP helper paths collide across architectures; use separate architecture directories"
    fi
    previous_target="$target"
    previous_resolved="$resolved"
  done
}

save_runner_binary_pattern() {
  [[ "$(saved_runner_binary_pattern)" != "$AGENTFLOW_RUNNER_BINARY" ]] || return 0
  local tmp
  tmp=$(mktemp "${RUNNER_HOME}/.env.XXXXXX")
  if ! { sed '/^AGENTFLOW_RUNNER_BINARY=/d' "$ENV_FILE" &&
         printf 'AGENTFLOW_RUNNER_BINARY=%s\n' "$AGENTFLOW_RUNNER_BINARY"; } > "$tmp" ||
     ! mv -f "$tmp" "$ENV_FILE"; then
    rm -f "$tmp"
    fail "Could not save Git/MCP helper path config"
  fi
}

if [[ "$OS" == "darwin" ]]; then
  read -r -a runner_arches <<< "$(macos_runner_arches "$STAGED_RUNNER")"
  required_arch="${runner_arches[0]}"
  previous_pattern=""
  require_replacement_helper=0
  if [[ "$UPGRADE" == "1" ]]; then
    previous_pattern=$(installed_macos_runner_binary_pattern)
    read -r -a previous_arches <<< "$(macos_runner_arches "$BINARY")"
    # The old universal binary may be running its Intel slice under Rosetta.
    for previous_arch in "${previous_arches[@]}"; do
      previous_helper=$(macos_docker_runner_helper_path "$previous_arch" "$previous_pattern")
      if [[ ! "$previous_helper" -ef "$BINARY" ]] &&
         is_usable_docker_runner_helper "$previous_helper" "$previous_arch"; then
        require_replacement_helper=1
        break
      fi
    done
  fi
  configure_macos_docker_runner_helper "$previous_pattern"
  check_macos_helper_paths
fi

install_gate_binary() {
  local target_os="$1" target_arch="$ARCH" optional="${2:-0}" target
  local src="${SOURCE_DIR:-$PWD}" error
  target="${GATE_BINARY_PATTERN//\{os\}/$target_os}"
  target="${target//\{arch\}/$target_arch}"
  info "Downloading Gate MCP from ${SERVER} (${target_os}/${target_arch})..."
  TEMP_BINARY=$(mktemp "${BIN_DIR}/.agentflow-gate-mcp.XXXXXX")
  if curl -fsSL "${SERVER}/runners/agentflow-gate-mcp?os=${target_os}&arch=${target_arch}" -o "$TEMP_BINARY" &&
     [[ -s "$TEMP_BINARY" ]]; then
    publish_runner_binary "$target"
    return
  fi
  if [[ ! -d "$src/cmd/agentflow-gate-mcp" ]]; then
    error="Platform did not provide a Gate MCP ${target_os}/${target_arch} binary, and no local source was found"
  elif ! command -v go >/dev/null 2>&1; then
    error="Go is not installed locally, so Gate MCP cannot be built; have the platform set AGENTFLOW_GATE_MCP_BINARY"
  elif build_runner_binary "$target_os" "$src" agentflow-gate-mcp && [[ -s "$TEMP_BINARY" ]]; then
    publish_runner_binary "$target"
    return
  else
    error="Gate MCP ${target_os}/${target_arch} source build failed"
  fi
  rm -f "$TEMP_BINARY"
  TEMP_BINARY=""
  if [[ "$optional" == "1" ]]; then
    warn "$error"
  else
    fail "$error"
  fi
}

# Install the primary slice's companions before touching the optional slice.
if [[ "$OS" == "darwin" ]]; then
  for ARCH in "${runner_arches[@]}"; do
    DOCKER_RUNNER_BINARY=$(macos_docker_runner_helper_path "$ARCH" "$AGENTFLOW_RUNNER_BINARY")
    optional_gate=0
    [[ "$ARCH" == "$required_arch" ]] || optional_gate=1
    install_gate_binary darwin "$optional_gate"
    install_gate_binary linux "$optional_gate"
    install_docker_runner_binary
    if [[ "$ARCH" == "$required_arch" && "$require_replacement_helper" == "1" ]] &&
       ! is_usable_docker_runner_helper "$DOCKER_RUNNER_BINARY"; then
      fail "Missing the Linux/${ARCH} Git/MCP helper required for upgrade (${DOCKER_RUNNER_BINARY}); kept the current Runner and service"
    fi
  done
else
  install_gate_binary "$OS"
fi

TEMP_BINARY="$STAGED_RUNNER"
STAGED_RUNNER=""
publish_runner_binary "$BINARY"

if [[ "$UPGRADE" == "1" ]]; then
  if [[ "$OS" == "darwin" ]]; then
    save_runner_binary_pattern
  fi
  if [[ "$OS" == "darwin" && -f "$PLIST" ]]; then
    if [[ "$AUTO_UPDATE" == "0" ]]; then
      arg_count=$(/usr/bin/plutil -extract ProgramArguments raw -expect array "$PLIST")
      if [[ "$arg_count" -eq 0 ]] ||
         [[ "$(/usr/bin/plutil -extract "ProgramArguments.$((arg_count - 1))" raw "$PLIST")" != "-auto-update=false" ]]; then
        /usr/bin/plutil -insert ProgramArguments -string -auto-update=false -append "$PLIST"
      fi
    fi
    if [[ "$AGENTFLOW_RUNNER_BINARY" == *"{os}"* ]]; then
      if ! /usr/bin/plutil -type EnvironmentVariables "$PLIST" >/dev/null 2>&1; then
        /usr/bin/plutil -insert EnvironmentVariables -dictionary "$PLIST"
      fi
      /usr/bin/plutil -replace EnvironmentVariables.AGENTFLOW_RUNNER_BINARY -string "$AGENTFLOW_RUNNER_BINARY" "$PLIST"
    elif /usr/bin/plutil -type EnvironmentVariables.AGENTFLOW_RUNNER_BINARY "$PLIST" >/dev/null 2>&1; then
      /usr/bin/plutil -remove EnvironmentVariables.AGENTFLOW_RUNNER_BINARY "$PLIST"
    fi
    launchctl unload "$PLIST"
    launchctl load "$PLIST"
    info "In-place upgrade complete and launchd service restarted; machine binding and workspaces are unchanged"
  elif [[ "$OS" == "linux" && -f "$UNIT" ]] && linux_has_systemd; then
    require_systemd_user_bus
    systemctl --user restart agentflow-runner.service
    info "In-place upgrade complete and systemd service restarted; machine binding and workspaces are unchanged"
  elif [[ "$OS" == "linux" && -x "$BACKGROUND_SCRIPT" ]]; then
    restart_background_runner
  else
    info "Runner upgraded in place; restart the foreground process to use the new binary"
  fi
  exit 0
fi

# ---------- 2. Write config ----------
mkdir -p "$RUNNER_HOME" "$RUNNER_HOME/workspace"
chmod 700 "$RUNNER_HOME"
cat > "$ENV_FILE" <<EOF
AGENTFLOW_SERVER_URL=${SERVER}
AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN=${TOKEN}
AGENTFLOW_RUNNER_NAME=${NAME:-$(hostname)}
AGENTFLOW_RUNNER_CONCURRENCY=${CONCURRENCY}
AGENTFLOW_GATE_MCP_BINARY=${GATE_BINARY_PATTERN}
AGENTFLOW_RUNNER_BINARY=${AGENTFLOW_RUNNER_BINARY:-}
EOF
chmod 600 "$ENV_FILE"
info "Config written to ${ENV_FILE} (mode 600)"
export AGENTFLOW_GATE_MCP_BINARY="$GATE_BINARY_PATTERN"

# ---------- 3. Register / start ----------
RUN_ARGS=(-server "$SERVER" -token "$TOKEN" -name "${NAME:-$(hostname)}" -concurrency "$CONCURRENCY" -state "$STATE_FILE")
if [[ "$AUTO_UPDATE" == "0" ]]; then
  RUN_ARGS+=(-auto-update=false)
fi
RUNNER_LAUNCH=("$BINARY")
if [[ "$OS" == "darwin" && "${#runner_arches[@]}" -gt 1 ]]; then
  # Use the required native slice for foreground and manual starts, even
  # when the shell runs under Rosetta and the optional amd64 files are absent.
  RUNNER_LAUNCH=(/usr/bin/arch -arm64 "$BINARY")
fi

# Current user PATH: launchd/systemd service environments only have /usr/bin:/bin and
# omit ~/.local/bin, Homebrew, nvm, and other CLI install dirs—pass PATH explicitly.
# Ensure ~/.local/bin stays reachable when Cursor (or other CLIs) live only there.
USER_PATH="${PATH}"
if [[ -d "${HOME}/.local/bin" ]]; then
  case ":${USER_PATH}:" in
    *":${HOME}/.local/bin:"*) ;;
    *) USER_PATH="${HOME}/.local/bin:${USER_PATH}" ;;
  esac
fi

if [[ "$NO_START" == "1" ]]; then
  info "Install and config complete (--no-start, not started). Start manually:"
  runner_command=""
  if [[ "${AGENTFLOW_RUNNER_BINARY:-}" == *"{os}"* ]]; then
    runner_command="AGENTFLOW_RUNNER_BINARY=$(shell_quote "$AGENTFLOW_RUNNER_BINARY") "
  fi
  for arg in "${RUNNER_LAUNCH[@]}" "${RUN_ARGS[@]}"; do
    runner_command+="$(shell_quote "$arg") "
  done
  info "  ${runner_command% }"
  info "To run as a service: rerun this script with --service. Uninstall: add --uninstall (--purge removes all config)"
elif [[ "$INSTALL_SERVICE" == "1" ]]; then
  if [[ "$OS" == "darwin" ]]; then
    cat > "$PLIST" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>com.agentflow.runner</string>
  <key>ProgramArguments</key><array>
    <string>${BINARY}</string>
EOF
    for arg in "${RUN_ARGS[@]}"; do printf '    <string>%s</string>\n' "$arg" >> "$PLIST"; done
    # plist values need XML escaping (&, etc.)
    ESCAPED_PATH=$(printf '%s' "$USER_PATH" | sed 's/&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g')
    ESCAPED_GATE_PATTERN=$(printf '%s' "$GATE_BINARY_PATTERN" | sed 's/&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g')
    ESCAPED_RUNNER_PATTERN=$(printf '%s' "$AGENTFLOW_RUNNER_BINARY" | sed 's/&/\&amp;/g; s/</\&lt;/g; s/>/\&gt;/g')
    cat >> "$PLIST" <<EOF
  </array>
  <key>EnvironmentVariables</key><dict>
    <key>PATH</key><string>${ESCAPED_PATH}</string>
    <key>AGENTFLOW_GATE_MCP_BINARY</key><string>${ESCAPED_GATE_PATTERN}</string>
    <key>AGENTFLOW_RUNNER_BINARY</key><string>${ESCAPED_RUNNER_PATTERN}</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>${RUNNER_HOME}/runner.log</string>
  <key>StandardErrorPath</key><string>${RUNNER_HOME}/runner.log</string>
</dict></plist>
EOF
    launchctl unload "$PLIST" >/dev/null 2>&1 || true
    launchctl load "$PLIST"
    info "launchd service installed and started (logs: ${RUNNER_HOME}/runner.log)"
  elif linux_has_systemd; then
    mkdir -p "$(dirname "$UNIT")"
    {
      echo "[Unit]"
      echo "Description=AgentFlow CLI Runner"
      echo "After=network-online.target"
      echo ""
      echo "[Service]"
      echo "Environment=PATH=${USER_PATH}"
      echo "Environment=AGENTFLOW_GATE_MCP_BINARY=${GATE_BINARY_PATTERN}"
      printf 'ExecStart=%s' "$BINARY"
      for arg in "${RUN_ARGS[@]}"; do printf ' %s' "$arg"; done
      echo ""
      echo "Restart=always"
      echo "RestartSec=5"
      echo ""
      echo "[Install]"
      echo "WantedBy=default.target"
    } > "$UNIT"
    require_systemd_user_bus
    systemctl --user daemon-reload
    systemctl --user enable agentflow-runner.service
    systemctl --user restart agentflow-runner.service
    info "systemd service installed and started (logs: journalctl --user -u agentflow-runner -f)"
  else
    start_background_runner
  fi
  info "Uninstall: curl -fsSL ${SERVER}/runners/install.sh | bash -s -- --uninstall"
else
  info "Starting agentflow-runner in the foreground (Ctrl+C to stop; add --service for a persistent install)..."
  exec "${RUNNER_LAUNCH[@]}" "${RUN_ARGS[@]}"
fi

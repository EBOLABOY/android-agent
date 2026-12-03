#!/system/bin/sh
MODDIR="${0%/*}"
DATA_DIR="/data/adb/android_agent"
RUN_DIR="$DATA_DIR/run"
AGENT_PID="$RUN_DIR/agentd.pid"
SSHD_PID="$RUN_DIR/sshd.pid"

is_pid_matching() {
  _pid="$1"
  _pat="$2"
  case "$_pid" in
    ''|*[!0-9]*) return 1 ;;
  esac
  [ -r "/proc/$_pid/cmdline" ] || return 1
  kill -0 "$_pid" 2>/dev/null || return 1
  tr '\0' ' ' < "/proc/$_pid/cmdline" 2>/dev/null | grep -qE "$_pat"
}

NEED_START=0

if [ -f "$AGENT_PID" ] && is_pid_matching "$(cat "$AGENT_PID" 2>/dev/null)" 'android_agent.*agentd|agentd.*android_agent'; then
  echo "agentd running (PID=$(cat "$AGENT_PID"))"
else
  echo "agentd is NOT running"
  rm -f "$AGENT_PID"
  NEED_START=1
fi

if [ -f "$SSHD_PID" ] && is_pid_matching "$(cat "$SSHD_PID" 2>/dev/null)" 'android_agent.*ksu-sshd|ksu-sshd.*android_agent'; then
  echo "ksu-sshd running (PID=$(cat "$SSHD_PID"))"
else
  echo "ksu-sshd is NOT running"
  rm -f "$SSHD_PID"
  NEED_START=1
fi

if [ "$NEED_START" -eq 1 ]; then
  echo "Starting stopped daemons via service.sh..."
  rm -f "$DATA_DIR/stop" "$DATA_DIR/stop_agentd" "$DATA_DIR/stop_sshd"
  sh "$MODDIR/service.sh"
  sleep 3
  [ -f "$AGENT_PID" ] && echo "agentd PID=$(cat "$AGENT_PID")"
  [ -f "$SSHD_PID" ] && echo "ksu-sshd PID=$(cat "$SSHD_PID")"
fi

echo "Config: $DATA_DIR/config.json"
echo "SSH dir: $DATA_DIR/ssh"
echo "Logs: $DATA_DIR/agentd.log | $DATA_DIR/ssh/sshd.log"

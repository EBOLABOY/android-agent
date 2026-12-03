#!/system/bin/sh
MODDIR="${0%/*}"
TARGET="${1:-all}"
DATA_DIR="/data/adb/android_agent"
SSH_DIR="$DATA_DIR/ssh"
RUN_DIR="$DATA_DIR/run"

AGENT_BIN="$MODDIR/bin/agentd"
AGENT_CONF="$DATA_DIR/config.json"
AGENT_LOG="$DATA_DIR/agentd.log"
AGENT_WATCHDOG_PID="$RUN_DIR/watchdog.pid"
AGENT_PID="$RUN_DIR/agentd.pid"

SSHD_BIN="$MODDIR/bin/ksu-sshd"
SSHD_LOG="$SSH_DIR/sshd.log"
SSHD_WATCHDOG_PID="$RUN_DIR/sshd_watchdog.pid"
SSHD_PID="$RUN_DIR/sshd.pid"

LISTEN_ADDR=":2222"
ALLOW_CIDRS="127.0.0.1/8,::1/128,192.168.100.0/24,100.64.0.0/10,fd7a:115c:a1e0::/48"
[ -f "$SSH_DIR/sshd.conf" ] && . "$SSH_DIR/sshd.conf"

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

mkdir -p "$DATA_DIR" "$SSH_DIR" "$RUN_DIR"
chmod 700 "$DATA_DIR" "$SSH_DIR" "$RUN_DIR"
rm -rf /dev/android_agent 2>/dev/null || true
rm -f "$DATA_DIR/watchdog.pid" "$DATA_DIR/agentd.pid" 2>/dev/null || true

start_agentd_watchdog() {
  if [ -f "$AGENT_WATCHDOG_PID" ]; then
    OLD_WPID="$(cat "$AGENT_WATCHDOG_PID" 2>/dev/null)"
    if [ "$OLD_WPID" != "$$" ] && [ "$OLD_WPID" != "$PPID" ] && is_pid_matching "$OLD_WPID" 'android_agent.*service\.sh'; then
      return 0
    fi
    rm -f "$AGENT_WATCHDOG_PID"
  fi

  if [ -f "$AGENT_PID" ]; then
    OLD_DPID="$(cat "$AGENT_PID" 2>/dev/null)"
    if is_pid_matching "$OLD_DPID" 'android_agent.*agentd|agentd.*android_agent'; then
      kill "$OLD_DPID" 2>/dev/null || true
      sleep 1
    fi
    rm -f "$AGENT_PID"
  fi

  (
    exec </dev/null >/dev/null 2>&1
    echo $$ > /sys/fs/cgroup/cgroup.procs 2>/dev/null || echo $$ > /acct/cgroup.procs 2>/dev/null || true

    while [ "$(getprop sys.boot_completed)" != "1" ]; do
      sleep 2
    done
    sleep 2

    BACKOFF=3
    STDERR_LOG="$DATA_DIR/agentd.stderr.log"

    while true; do
      if [ -f "$MODDIR/disable" ] || [ -f "$MODDIR/remove" ] || [ -f "$DATA_DIR/stop" ] || [ -f "$DATA_DIR/stop_agentd" ]; then
        if [ -f "$AGENT_PID" ]; then
          DPID="$(cat "$AGENT_PID" 2>/dev/null)"
          if is_pid_matching "$DPID" 'android_agent.*agentd|agentd.*android_agent'; then
            kill "$DPID" 2>/dev/null || true
          fi
        fi
        rm -f "$AGENT_WATCHDOG_PID" "$AGENT_PID"
        exit 0
      fi

      if [ -f "$AGENT_LOG" ]; then
        LOG_SZ="$(wc -c < "$AGENT_LOG" 2>/dev/null || echo 0)"
        if [ "${LOG_SZ:-0}" -gt 2097152 ]; then
          mv -f "$AGENT_LOG" "${AGENT_LOG}.1" 2>/dev/null || true
        fi
      fi
      if [ -f "$STDERR_LOG" ]; then
        ERR_SZ="$(wc -c < "$STDERR_LOG" 2>/dev/null || echo 0)"
        if [ "${ERR_SZ:-0}" -gt 65536 ]; then
          mv -f "$STDERR_LOG" "${STDERR_LOG}.1" 2>/dev/null || true
        fi
      fi

      [ -x "$AGENT_BIN" ] || chmod 755 "$AGENT_BIN" 2>/dev/null || true

      START_TS="$(date +%s 2>/dev/null || echo 0)"
      echo "$(date '+%Y-%m-%d %H:%M:%S') [watchdog] starting agentd (backoff=${BACKOFF}s)" >> "$AGENT_LOG"
      "$AGENT_BIN" -config "$AGENT_CONF" -log-file "$AGENT_LOG" >/dev/null 2>>"$STDERR_LOG" &
      CHILD=$!
      echo "$CHILD" > "$AGENT_PID"
      wait "$CHILD"
      RC=$?
      END_TS="$(date +%s 2>/dev/null || echo 0)"
      RAN_SEC=$((END_TS - START_TS))
      echo "$(date '+%Y-%m-%d %H:%M:%S') [watchdog] agentd exited with code $RC after ${RAN_SEC}s" >> "$AGENT_LOG"
      rm -f "$AGENT_PID"

      if [ -f "$MODDIR/disable" ] || [ -f "$MODDIR/remove" ] || [ -f "$DATA_DIR/stop" ] || [ -f "$DATA_DIR/stop_agentd" ]; then
        rm -f "$AGENT_WATCHDOG_PID"
        exit 0
      fi

      if [ "$RAN_SEC" -ge 15 ]; then
        BACKOFF=3
      else
        case "$BACKOFF" in
          3) BACKOFF=6 ;;
          6) BACKOFF=15 ;;
          15) BACKOFF=30 ;;
          *) BACKOFF=60 ;;
        esac
      fi
      sleep "$BACKOFF"
    done
  ) </dev/null >/dev/null 2>&1 &
  echo $! > "$AGENT_WATCHDOG_PID"
}

start_sshd_watchdog() {
  [ -f "$SSHD_BIN" ] || return 0

  if [ -f "$SSHD_WATCHDOG_PID" ]; then
    OLD_WPID="$(cat "$SSHD_WATCHDOG_PID" 2>/dev/null)"
    if [ "$OLD_WPID" != "$$" ] && [ "$OLD_WPID" != "$PPID" ] && is_pid_matching "$OLD_WPID" 'android_agent.*service\.sh'; then
      return 0
    fi
    rm -f "$SSHD_WATCHDOG_PID"
  fi

  if [ -f "$SSHD_PID" ]; then
    OLD_DPID="$(cat "$SSHD_PID" 2>/dev/null)"
    if is_pid_matching "$OLD_DPID" 'android_agent.*ksu-sshd|ksu-sshd.*android_agent'; then
      kill "$OLD_DPID" 2>/dev/null || true
      sleep 1
    fi
    rm -f "$SSHD_PID"
  fi

  (
    exec </dev/null >/dev/null 2>&1
    echo $$ > /sys/fs/cgroup/cgroup.procs 2>/dev/null || echo $$ > /acct/cgroup.procs 2>/dev/null || true

    while [ "$(getprop sys.boot_completed)" != "1" ]; do
      sleep 2
    done
    sleep 2

    BACKOFF=3
    while true; do
      if [ -f "$MODDIR/disable" ] || [ -f "$MODDIR/remove" ] || [ -f "$DATA_DIR/stop" ] || [ -f "$DATA_DIR/stop_sshd" ]; then
        if [ -f "$SSHD_PID" ]; then
          DPID="$(cat "$SSHD_PID" 2>/dev/null)"
          if is_pid_matching "$DPID" 'android_agent.*ksu-sshd|ksu-sshd.*android_agent'; then
            kill "$DPID" 2>/dev/null || true
          fi
        fi
        rm -f "$SSHD_WATCHDOG_PID" "$SSHD_PID"
        exit 0
      fi

      if [ -f "$SSHD_LOG" ]; then
        LOG_SZ="$(wc -c < "$SSHD_LOG" 2>/dev/null || echo 0)"
        if [ "${LOG_SZ:-0}" -gt 524288 ]; then
          tail -n 200 "$SSHD_LOG" > "${SSHD_LOG}.tmp" 2>/dev/null && mv -f "${SSHD_LOG}.tmp" "$SSHD_LOG" || true
        fi
      fi

      [ -x "$SSHD_BIN" ] || chmod 755 "$SSHD_BIN" 2>/dev/null || true

      # Reload optional sshd.conf on each restart
      CUR_LISTEN="$LISTEN_ADDR"
      CUR_ALLOW="$ALLOW_CIDRS"
      if [ -f "$SSH_DIR/sshd.conf" ]; then
        . "$SSH_DIR/sshd.conf"
        CUR_LISTEN="$LISTEN_ADDR"
        CUR_ALLOW="$ALLOW_CIDRS"
      fi

      START_TS="$(date +%s 2>/dev/null || echo 0)"
      echo "$(date '+%Y-%m-%d %H:%M:%S') [watchdog] starting ksu-sshd ($CUR_LISTEN)" >> "$SSHD_LOG"
      "$SSHD_BIN" -listen "$CUR_LISTEN" -data-dir "$SSH_DIR" -allow "$CUR_ALLOW" -shell /system/bin/sh >> "$SSHD_LOG" 2>&1 &
      CHILD=$!
      echo "$CHILD" > "$SSHD_PID"
      wait "$CHILD"
      RC=$?
      END_TS="$(date +%s 2>/dev/null || echo 0)"
      RAN_SEC=$((END_TS - START_TS))
      echo "$(date '+%Y-%m-%d %H:%M:%S') [watchdog] ksu-sshd exited code=$RC after ${RAN_SEC}s" >> "$SSHD_LOG"
      rm -f "$SSHD_PID"

      if [ -f "$MODDIR/disable" ] || [ -f "$MODDIR/remove" ] || [ -f "$DATA_DIR/stop" ] || [ -f "$DATA_DIR/stop_sshd" ]; then
        rm -f "$SSHD_WATCHDOG_PID"
        exit 0
      fi

      if [ "$RAN_SEC" -ge 15 ]; then
        BACKOFF=3
      else
        case "$BACKOFF" in
          3) BACKOFF=6 ;;
          6) BACKOFF=15 ;;
          *) BACKOFF=30 ;;
        esac
      fi
      sleep "$BACKOFF"
    done
  ) </dev/null >/dev/null 2>&1 &
  echo $! > "$SSHD_WATCHDOG_PID"
}

case "$TARGET" in
  agentd)
    start_agentd_watchdog
    ;;
  sshd)
    start_sshd_watchdog
    ;;
  *)
    start_agentd_watchdog
    start_sshd_watchdog
    ;;
esac

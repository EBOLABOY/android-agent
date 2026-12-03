#!/system/bin/sh
# KernelSU installer hook: preserve existing config.json & SSH keys across upgrades
DATA_DIR="/data/adb/android_agent"
SSH_DIR="$DATA_DIR/ssh"
LEGACY_SSH_DIR="/data/adb/ksu_sshd"

mkdir -p "$DATA_DIR" "$SSH_DIR" "$DATA_DIR/run"
chmod 700 "$DATA_DIR" "$SSH_DIR" "$DATA_DIR/run"

# One-time migration from legacy ksu_sshd module if keys exist and target is empty
if [ -d "$LEGACY_SSH_DIR" ]; then
  for f in ssh_host_ed25519_key authorized_keys sshd.conf; do
    if [ -f "$LEGACY_SSH_DIR/$f" ] && [ ! -f "$SSH_DIR/$f" ]; then
      cp -f "$LEGACY_SSH_DIR/$f" "$SSH_DIR/$f"
      chown 0:0 "$SSH_DIR/$f" 2>/dev/null || true
      chmod 600 "$SSH_DIR/$f"
    fi
  done
fi

set_perm "$MODPATH/bin/agentd" 0 0 0755
set_perm "$MODPATH/bin/ksu-sshd" 0 0 0755
[ -f "$MODPATH/bin/ecapture" ] && set_perm "$MODPATH/bin/ecapture" 0 0 0755
set_perm "$MODPATH/service.sh" 0 0 0755
set_perm "$MODPATH/action.sh" 0 0 0755
set_perm "$MODPATH/uninstall.sh" 0 0 0755

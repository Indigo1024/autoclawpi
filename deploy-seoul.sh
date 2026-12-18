#!/bin/bash
# autoclawpi 部署脚本（把编译好的二进制装到 /usr/local/bin 并注册 systemd 服务）
set -euo pipefail

SRC="${SRC:-/root/inbox/autoclawpi}"
DEST=/usr/local/bin/autoclawpi
DATA=/root/.autoclawpi
PORT=8899
HOST=127.0.0.1
API_KEY="${API_KEY:-}"
WEB_PWD="${WEB_PWD:-}"

if [ ! -f "$SRC" ]; then
  echo "✗ 找不到 $SRC，请先把编译好的二进制放到该位置（或用 SRC=... 指定）"
  exit 1
fi

install -m755 "$SRC" "$DEST"
mkdir -p "$DATA"

# 生成配置（若不存在）
CFG="$DATA/config.json"
if [ ! -f "$CFG" ]; then
  cat > "$CFG" <<EOF
{
  "host": "$HOST",
  "port": $PORT,
  "inference_base": "https://autoglm-api.autoglm.ai/autoclaw-proxy/proxy/autoclaw",
  "userapi_base": "https://autoglm-api.autoglm.ai",
  "checkin_enabled": true,
  "checkin_domestic": false,
  "rate_limit_per_sec": 0.667,
  "rate_limit_burst": 3
}
EOF
  chmod 600 "$CFG"
  echo "✓ 配置已生成: $CFG"
else
  echo "• 配置已存在: $CFG（保留）"
fi

# 启动参数
ARGS=(serve --host "$HOST" --port "$PORT")
if [ -n "$API_KEY" ]; then ARGS+=(--api-key "$API_KEY"); fi
if [ -n "$WEB_PWD" ]; then ARGS+=(--web-password "$WEB_PWD"); fi

# 用 systemd 管理（若存在）
if command -v systemctl >/dev/null 2>&1 && [ -d /etc/systemd/system ]; then
  cat > /etc/systemd/system/autoclawpi.service <<EOF
[Unit]
Description=autoclawpi (international AutoClaw proxy + panel)
After=network.target

[Service]
WorkingDirectory=$DATA
ExecStart=$DEST ${ARGS[*]}
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable --now autoclawpi
  echo "✓ systemd 已启动 autoclawpi"
  systemctl status autoclawpi --no-pager | head -12
else
  # 回退：nohup
  setsid nohup "$DEST" "${ARGS[@]}" >/var/log/autoclawpi.log 2>&1 &
  echo "✓ nohup 已启动，PID=$!，日志 /var/log/autoclawpi.log"
fi

echo "— 监听检查 —"
ss -tln | grep ":$PORT " || echo "⚠ 端口 $PORT 未监听，请检查日志"

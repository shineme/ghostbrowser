#!/usr/bin/env bash
# GhostBrowser 服务器模式一键安装（Debian 11+/Ubuntu 20.04+，x86_64 或 arm64）
#
#   sudo bash install.sh ./ghostbrowser-linux-amd64 --password '你的访问密码' \
#        [--cf-token 'cloudflared service install eyJ…'] [--cf-host ghost.example.com] [--port 25330]
#
# 装好后：systemctl status ghostbrowser   日志：journalctl -u ghostbrowser -f
set -euo pipefail

BIN="${1:-}"; shift || true
if [[ -z "$BIN" || ! -f "$BIN" ]]; then
  echo "用法：sudo bash install.sh <ghostbrowser-linux 程序> --password <密码> [--cf-token …] [--cf-host …] [--port …]"; exit 1
fi
[[ $EUID -eq 0 ]] || { echo "请用 root 或 sudo 运行"; exit 1; }

ARGS=(); PORT=25330
while [[ $# -gt 0 ]]; do
  case "$1" in
    --port) PORT="$2"; ARGS+=("$1" "$2"); shift 2 ;;
    --password|--cf-token|--cf-host|--scope|--chromium) ARGS+=("$1" "$2"); shift 2 ;;
    *) echo "不认识的参数：$1"; exit 1 ;;
  esac
done

echo "==> 安装依赖（Xvfb、中文字体、Chromium）"
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
apt-get install -y -qq xvfb fonts-noto-cjk fonts-noto-color-emoji ca-certificates curl xz-utils bzip2 >/dev/null
# Firefox 内核（一键安装的官方 Linux 版）需要的运行库
apt-get install -y -qq libgtk-3-0t64 libasound2t64 libx11-xcb1 libxtst6 libdbus-glib-1-2 >/dev/null 2>&1 \
  || apt-get install -y -qq libgtk-3-0 libasound2 libx11-xcb1 libxtst6 libdbus-glib-1-2 >/dev/null 2>&1 || true
if ! command -v google-chrome >/dev/null && ! command -v chromium >/dev/null && ! command -v chromium-browser >/dev/null; then
  if [[ "$(dpkg --print-architecture)" == "amd64" ]] && curl -fsSL -m 60 -o /tmp/chrome.deb https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb; then
    apt-get install -y -qq /tmp/chrome.deb >/dev/null && rm -f /tmp/chrome.deb
  else
    apt-get install -y -qq chromium >/dev/null || apt-get install -y -qq chromium-browser >/dev/null
  fi
fi

echo "==> 安装程序到 /usr/local/bin/ghostbrowser"
install -m 0755 "$BIN" /usr/local/bin/ghostbrowser
id ghost >/dev/null 2>&1 || useradd --system --create-home --home-dir /var/lib/ghostbrowser --shell /usr/sbin/nologin ghost
mkdir -p /var/lib/ghostbrowser && chown ghost:ghost /var/lib/ghostbrowser

# 参数写进 /etc/ghostbrowser.conf（只有 root 和 ghost 能读，里面有密码和令牌）
{
  printf 'GB_ARGS=('
  for a in "${ARGS[@]}"; do printf '%q ' "$a"; done
  printf ')\n'
} > /etc/ghostbrowser.conf
chmod 600 /etc/ghostbrowser.conf

cat > /usr/local/bin/ghostbrowser-run <<'RUN'
#!/usr/bin/env bash
source /etc/ghostbrowser.conf
exec /usr/local/bin/ghostbrowser --server --data /var/lib/ghostbrowser "${GB_ARGS[@]}"
RUN
chmod 0755 /usr/local/bin/ghostbrowser-run

# 找一个没被占用的显示号（别的程序常用 :99）
DISP=121
while [[ -e /tmp/.X11-unix/X$DISP || -e /tmp/.X$DISP-lock ]]; do DISP=$((DISP+1)); done
if systemctl is-active --quiet ghostbrowser-xvfb 2>/dev/null; then
  DISP=$(sed -n 's/^ExecStart=.*Xvfb :\([0-9]*\).*/\1/p' /etc/systemd/system/ghostbrowser-xvfb.service)
fi

cat > /etc/systemd/system/ghostbrowser-xvfb.service <<UNIT
[Unit]
Description=GhostBrowser virtual display (Xvfb :$DISP)
After=network.target

[Service]
User=ghost
ExecStart=/usr/bin/Xvfb :$DISP -screen 0 2560x1440x24 -nolisten tcp
Restart=always

[Install]
WantedBy=multi-user.target
UNIT

cat > /etc/systemd/system/ghostbrowser.service <<UNIT
[Unit]
Description=GhostBrowser server mode
After=network-online.target ghostbrowser-xvfb.service
Wants=network-online.target
Requires=ghostbrowser-xvfb.service

[Service]
User=ghost
Environment=DISPLAY=:$DISP
Environment=HOME=/var/lib/ghostbrowser
ExecStart=/usr/local/bin/ghostbrowser-run
Restart=always
RestartSec=3
TimeoutStopSec=120
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
UNIT
# ghost 用户需要读配置：给它组读权限
chgrp ghost /etc/ghostbrowser.conf && chmod 640 /etc/ghostbrowser.conf

systemctl daemon-reload
systemctl enable ghostbrowser-xvfb.service ghostbrowser.service
systemctl restart ghostbrowser-xvfb.service ghostbrowser.service
sleep 3
systemctl --no-pager --lines=12 status ghostbrowser.service || true
echo
echo "完成。浏览器打开 http://<服务器IP>:${PORT}/app（用了隧道就打开你的域名 /app），输入访问密码。"
echo "改参数：编辑 /etc/ghostbrowser.conf 后 systemctl restart ghostbrowser"

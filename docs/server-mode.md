# 服务器模式（Linux VPS）

GhostBrowser 可以不开窗口跑在 Linux 服务器上，所有管理（环境、代理、自动化、设置）都用浏览器打开远程访问的「环境管理」网页 `/app`，手机也能用。

## 一键安装（Debian 11+/Ubuntu 20.04+）

```bash
tar xzf ghostbrowser-0.12.0-linux-amd64.tar.gz && cd ghostbrowser-0.12.0-linux-amd64
sudo bash install.sh ./ghostbrowser --password '你的访问密码'
# 用 Cloudflare 固定域名（推荐，不用开端口）：
sudo bash install.sh ./ghostbrowser --password '你的访问密码' \
     --cf-token 'cloudflared service install eyJ…' --cf-host ghost.example.com
```

脚本会安装 Xvfb（虚拟显示器）、中文字体和 Chrome/Chromium，建 `ghost` 系统用户，注册两个开机自启服务：`ghostbrowser-xvfb` 和 `ghostbrowser`。

- 状态：`systemctl status ghostbrowser`　日志：`journalctl -u ghostbrowser -f`
- 改参数：编辑 `/etc/ghostbrowser.conf`，然后 `systemctl restart ghostbrowser`
- 数据目录：`/var/lib/ghostbrowser`

## 手动运行

```bash
ghostbrowser --server --password 你的密码 [--port 25330] [--scope any|lan|local] \
             [--data 目录] [--chromium /usr/bin/chromium] [--cf-token …] [--cf-host …]
```

- 没有 `DISPLAY` 时内核自动用 `--headless=new` 运行；有 Xvfb 时正常有界面运行（指纹更自然）。
- 以 root 运行时自动加 `--no-sandbox`。
- 不带隧道时默认任何地址都能访问登录页，访问密码是唯一的门；带 `--cf-token` 时默认只允许本机（即只走隧道）。

## 和 Windows 版的区别

- NexCore 和 Undetectable 内核只有 Windows 版，服务器上所有 Chromium 类环境都用开源内核（系统 Chrome/Chromium）启动，指纹由 GhostBrowser 注入；保存在环境里的内核选择不变，同步回 Windows 时照旧。
- 没有托盘、自动更新、默认浏览器接管；选择本机文件的按钮在远程网页里不可用。

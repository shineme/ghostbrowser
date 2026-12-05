# NexBrowser 内核（nexcore）

GhostBrowser v0.10.0 起，Windows / macOS 的台式机和笔记本环境可以选择第四种内核：NexBrowser 定制 Chromium。来源：shineme/qwen3.8browser（NexGo）的内核调用层与画像数据。

## 工作方式
- 指纹全部通过内核的 26 个 `--fingerprint-*` 命令行开关实现（`internal/nexcore/switches.go` 的 `VerifiedSwitches`），不注入页面脚本，也不做 CDP 指纹模拟。调试端口只给 RPA、同步器、Cookie 导入使用。
- UA 默认由内核按 `--fingerprint-brand-version` / `--fingerprint-platform(-version)` 生成，与 sec-ch-ua、userAgentData 同源；环境里可切到「自定义」改传 `--user-agent`。
- `--fingerprint-noise` 固定为 true（false 会让不同种子得到相同 canvas）。种子 = 环境种子混入环境 ID 后映射到 10000–99999。
- 时区自动换成内核 ICU 的旧名（Asia/Kolkata → Asia/Calcutta 等）。
- GPU 串默认去掉驱动号（`…, D3D11)`）；设置里「GPU 串带驱动号」可打开。
- WebRTC「代理 IP」= `--fingerprint-webrtc-ip=<出口 IP>`；出口未知时退回只走代理的 UDP 策略。
- 带账密代理走现有的本地中转（relay），订阅节点走 mihomo。

## 内核目录
- 设置 → NexBrowser 内核。留空时自动用 `%APPDATA%\NexBrowser\nex-runtime`（已装 NexBrowser 直接复用），否则 `%APPDATA%\GhostBrowser\nex-runtime`。
- 布局：`core-libs/<major>`（chrome 通道）、`nexcore-libs/<major>`（nexcore 通道）。
- 一键下载读 `POST https://api.nexbrowser.net/client_update` 的 `cores[]`，双镜像探活、7z 解压、整目录替换，失败回滚。`musted=ON` 的最高版本是强制最低线。
- 版本从 chrome.exe 旁的 `<version>.manifest` / 版本目录读取。

## 不支持（UI 标「NexCore 不支持」）
逐项噪声模式、字体列表、媒体设备数量、经纬度、Do Not Track、端口扫描保护、禁止加载视频、运行中换 IP 自动改时区。

## 测试
`go test -run Nex .`、`go test ./internal/nexcore/`。

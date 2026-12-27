# 手动升级

[自动升级](../README.md#自动升级)适用于 v1.1.2 及以后的发行版。遇到以下情况时按本文手动升级：

- 旧版没有 `--upgrade` 命令（可用 `./szu-net -h` 查看手头版本支持的选项）
- `./szu-net --version` 显示 `dev`
- 发行包缺少 `szu-net-checksums.txt`，无法校验自动升级的发行物

## 步骤

1. 记下原来的检查间隔：执行 `./szu-net -s` 查看，或直接看配置文件里的 `login.interval`。
2. 开启了自启动的，先用原程序和原配置关闭：`./szu-net --autostart disable`。自定义配置要带上原来的 `-c 文件路径`。
3. 停止监测：`./szu-net -t 0`，避免替换时程序仍被占用。
4. 在 [Releases](https://github.com/Yunmengqinghe/szu-net/releases) 下载对应平台的 ZIP 并解压，备份旧程序后覆盖原安装目录中的程序文件。
   - Linux、OpenWrt、macOS 保持可执行权限：`chmod +x ./szu-net`
   - Windows 先退出旧程序再替换；旧文件仍被占用时注销或重启后再复制
5. 确认版本：`./szu-net --version`。
6. 用 `-t` 恢复原来的检查间隔，例如 `./szu-net -t 15m`。自定义配置同样要带 `-c`。
7. 需要时重新开启自启动：`./szu-net --autostart enable`。
8. 执行 `./szu-net -s` 核对在线状态和监测状态。

Windows 下把 `./szu-net` 换成 `.\szu-net.exe`。

## 配置兼容

- 旧配置里的 `login.retry_timeout` 已不再使用。
- 如果原来的检查间隔大于 0 且小于 5 分钟，升级前先将配置中的 `login.interval` 调到 `5m` 或更长。
- 新版首次启动时按配置版本自动迁移并写回，`config_version` 独立于程序版本。可用 `./szu-net --check-config` 只读检查，具体规则见 [UC-29](architecture.md#uc-29-配置版本管理与自动迁移)。
- 升级不会主动退出校园网账号；需要退出时再执行 `./szu-net -l`。

[返回 README 自动升级](../README.md#自动升级) · [卸载](../README.md#卸载) · [架构与功能用例](architecture.md)

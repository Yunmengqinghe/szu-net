# szu-net

深圳大学教学区校园网命令行工具。只需下载对应平台的构建包，用 `-u` 和 `-p` 登录一次，账号密码就会自动保存，之后一条命令即可登录。

## 快速开始

### 1. 下载构建包

在本仓库的 **Releases** 页面下载对应系统的 ZIP 压缩包，解压到主目录（Linux、OpenWrt 为 `~`，Windows 为 `%USERPROFILE%`）即可（包内文件都在顶层，没有多余父目录，含可执行文件、`config.example.yaml` 和本说明）。

| 系统                 | 下载文件                    | 可执行文件    |
| -------------------- | --------------------------- | ------------- |
| Linux x86_64         | `szu-net-linux-amd64.zip`   | `szu-net`     |
| OpenWrt ARM64 路由器 | `szu-net-openwrt-arm64.zip` | `szu-net`     |
| macOS Apple 芯片     | `szu-net-darwin-arm64.zip`  | `szu-net`     |
| Windows x64          | `szu-net-windows-amd64.zip` | `szu-net.exe` |

### 2. 登录一次，自动保存账号

**Linux / macOS / OpenWrt**

登录成功后账号密码会保存到 `~/.szu_net/config.yaml`，以后直接运行 `./szu-net` 就能登录。

```sh
chmod +x ./szu-net
./szu-net -u 你的卡号 -p 你的密码
```

**Windows PowerShell**

登录成功后账号密码会保存到 `%USERPROFILE%\.szu_net\config.yaml`，以后直接运行 `.\szu-net.exe` 就能登录。

```powershell
.\szu-net.exe -u 你的卡号 -p 你的密码
```

## 推荐：用 crontab 定时登录

如果设备（尤其是 OpenWrt 路由器）长期在线，建议交给系统计划任务定时登录，无需让程序常驻。

把解压得到的 `szu-net` 放到主目录 `~`（OpenWrt 下为 `/root`），然后执行：

```sh
crontab -e
```

在打开的编辑器中添加一行：

```cron
*/10 * * * * ~/szu-net
```

保存退出后启用并重启 cron 服务：

```sh
/etc/init.d/cron enable
/etc/init.d/cron restart
```

## 附加功能

除 `-u`、`-p` 完成首次登录外，其余均为可选功能。以下示例 Windows 用户将 `./szu-net` 换成 `.\szu-net.exe`。

| 用途                                                          | 命令                         |
| ------------------------------------------------------------- | ---------------------------- |
| 定时检查，掉线后自动重连（程序常驻，适合 systemd、screen 等） | `./szu-net -t 5m`            |
| 临时只登录一次，不读取配置中的间隔                            | `./szu-net -t 0m`            |
| 指定配置文件路径                                              | `./szu-net -c ./config.yaml` |
| 注销当前登录                                                  | `./szu-net -l`               |
| 单次请求超时                                                  | `./szu-net -T 10s`           |
| 单轮最大重试时长                                              | `./szu-net -r 5m`            |
| 查看全部参数                                                  | `./szu-net -h`               |

按 **Ctrl+C** 停止常驻检查，当前连接会保留。注销前请先停止定时检查，避免重新登录。

### 配置文件

首次登录自动生成的配置只保存账号密码，等价于单次登录。需要更多选项时，可复制 `config.example.yaml` 为 `config.yaml` 后编辑：

```yaml
username: "123456"        # 校园卡账号，默认六位，保留引号
password: "your_password" # 密码，保留引号
login:
  interval: 5m            # 定时检查间隔，如 5m；删除该项则默认单次登录
  timeout: 10s            # 单次请求超时，默认 10s
  retry_timeout: 5m       # 从首次可重试失败起的最长重试时间，0 表示禁用重试
log:
  level: info             # debug、info、warn、error
  max_days: 7             # 日志保留天数
```

使用 `-t` 等参数时，命令行值会覆盖配置文件中的对应项。配置文件里密码是明文存的，注意别分享出去。

## 从源码构建

安装 Go 1.25 或更高版本，在仓库根目录运行 `go build -o dist/szu-net .`。架构说明见 `docx/architecture.md`。

## 来源与许可

本项目基于 [nnothing1/szu-srun-login](https://github.com/nnothing1/szu-srun-login)（AGPL-3.0）修改，原项目的登录编码参考了 [BitSrunLoginGo](https://github.com/Mmx233/BitSrunLoginGo)（AGPL-3.0）。

2026-12-24 更名为 szu-net，重构命令行工具，增加配置文件、在线状态检查、掉线重连和注销功能。修改版继续采用 [GNU AGPL v3](LICENSE)。

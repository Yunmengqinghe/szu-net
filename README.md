# szu-net

深圳大学教学区校园网登录工具，支持掉线重连和开机自启动。

## 下载

从 [Releases](https://github.com/Yunmengqinghe/szu-net/releases) 下载对应平台的压缩包，包内仅含可执行文件。解压后在该目录打开终端。每个版本也提供源码包 `Source code (zip)` 和 `Source code (tar.gz)`。

| 系统                 | 下载文件                    | 可执行文件    |
| -------------------- | --------------------------- | ------------- |
| Linux x86_64         | `szu-net-linux-amd64.zip`   | `szu-net`     |
| OpenWrt ARM64 路由器 | `szu-net-openwrt-arm64.zip` | `szu-net`     |
| macOS Apple 芯片     | `szu-net-macos-arm64.zip`   | `szu-net`     |
| Windows x64          | `szu-net-windows-amd64.zip` | `szu-net.exe` |

## 快速开始

先连上深圳大学教学区校园网。解压后在程序所在目录打开终端，将示例中的卡号和密码替换为自己的凭据。

**Linux、macOS 和 OpenWrt**

```sh
chmod +x ./szu-net
./szu-net -u 你的卡号 -p 你的密码
```

**Windows PowerShell**

```powershell
.\szu-net.exe -u 你的卡号 -p 你的密码
```

首次登录成功后，程序显示账号信息并退出，校园网连接会保留。以后直接运行 `./szu-net` 即可。下文命令在 Windows 上将 `./szu-net` 换成 `.\szu-net.exe`。

> 账号密码保存在本机的明文配置文件中，命令也可能留在终端历史里。请勿分享含凭据的配置或截图。普通密码可直接输入。在 OpenWrt 的 Shell 中，密码含空格或 `$` 时可用单引号包住。若密码是 `ab'cd`，可写成 `-p "ab'cd"`。

### 常用操作

| 想做什么 | 命令 | 执行结果 |
| --- | --- | --- |
| 只查状态 | `./szu-net -s` | 查询门户和外网，不登录、不注销 |
| 每 5 分钟检查一次 | `./szu-net -t 5m` | 保存间隔并启动后台监测，可以关闭终端 |
| 停止监测，继续上网 | `./szu-net -t default` | 间隔恢复为 0，等同于 `-t 0` |
| 退出校园网 | `./szu-net -l` | 停止当前监测并注销，保留配置和自启动设置 |
| 更新密码 | `./szu-net -p 新密码` | 用已保存的账号尝试登录，成功后保存新密码 |
| 清除本地凭据 | `./szu-net --clear-credentials` | 清空账号密码，停止监测，保留当前连接和其他设置 |
| 查看帮助 | `./szu-net -h` | 显示全部参数及示例，无需联网 |

## 查看状态

运行 `./szu-net -s` 可以区分「校园网已认证」和「当前能访问外网」。以下为示例输出。

```text
------------------------------------
               已在线
------------------------------------
用户账号    : 123456
IP 地址     : 192.0.2.1
已用流量    : 12.34 GB
已用时长    : 36小时8分12秒
账户余额    : ¥ 0.00
产品名称    : 校园网
外网连接    : 可用
------------------------------------
监测状态    : 运行中
检查间隔    : 15 分钟
开机自启    : 已开启
------------------------------------
```

门户未提供的字段会隐藏。单次登录只补查门户详情，想确认外网能否访问时再用 `-s`。终端用绿色、红色、黄色分别表示在线、离线和未知。设置环境变量 `NO_COLOR` 或将输出重定向到文件可关闭颜色。

## 后台监测与自动重连

首次登录时也可以直接开启监测。

```sh
./szu-net -u 你的卡号 -p 你的密码 -t 15m
```

`-t` 设置的间隔会保存，最短为 5 分钟，支持 `5m`、`1h`、`1h30m` 等写法。保存了正间隔后，直接运行 `./szu-net` 也会进入后台。同一配置只运行一个监测进程，再次设置间隔会通知已有进程重新加载。

| 检查结果 | 程序如何处理 |
| --- | --- |
| 已在线，外网可用 | 保持连接，等待下个周期 |
| 已在线，所有检测网站都不可达 | 核对账号和 IP，注销并确认离线后重新登录 |
| 已离线 | 直接登录，成功后等到下个周期再检查外网 |
| 门户状态未知 | 暂不登录或注销，等待后重新查询 |

遇到临时故障，程序依次等待 20 秒、40 秒、80 秒……最长等待时间取检查间隔的 90% 和 5 分钟中的较小值。自动注销失败后会重新判断，只有仍在线且外网仍不可达时才再次注销。门户明确拒绝认证时停止监测，避免反复提交错误凭据。

### 开机自启动

先成功登录一次，并将可执行文件放在固定位置。

```sh
./szu-net --autostart enable    # 注册并立即运行
./szu-net --autostart status    # 查看系统服务状态
./szu-net --autostart disable   # 关闭自启动，保留当前监测
```

启用时沿用已保存的监测间隔。如果没有设置间隔或间隔为 0，程序会设为 **15 分钟**。

| 平台 | 启动时机 | 系统服务 |
| --- | --- | --- |
| OpenWrt | 设备开机 | procd |
| Linux | 用户登录 | systemd 用户服务 |
| macOS | 用户登录 | LaunchAgent |
| Windows | 用户登录 | 任务计划程序 |

**停止监测和关闭自启动是两个操作。** 只执行 `-t default`，下次系统启动服务时仍会登录一次。要停止监测并取消以后自动登录，先执行 `--autostart disable`，再执行 `-t default`。如果还要断开当前连接，再执行 `-l`。

### 自定义外网检测

默认每轮先访问百度，失败再访问国内必应。任一网站通过 IPv4 或 IPv6 访问成功就结束。每站独立超时 2 秒，两个网站都超时约需 4 秒。

```sh
# 只检测国内必应
./szu-net --network-urls https://cn.bing.com

# 按指定顺序检测，每站最多 3 秒，连续失败 2 轮才判定不可达
./szu-net --network-urls https://www.baidu.com,https://cn.bing.com --network-timeout 3s --network-attempts 2

# 恢复全部外网检测默认值
./szu-net --network-urls default --network-timeout default --network-attempts default
```

可以指定一个或多个 HTTPS 地址，用英文逗号分隔。多轮检测之间等待 5 秒。若网络高峰期偶尔误重连，可适当延长单站超时或增加检测轮数。

## 配置与参数

首次普通运行即使没有输入账号密码，也会生成[默认配置](config.example.yaml)。所有常用设置都能通过命令行修改。

| 参数 | 配置字段 | 默认值或可选值 |
| --- | --- | --- |
| `-u`、`--username` | `username` | 初始为空 |
| `-p`、`--password` | `password` | 初始为空 |
| `-t`、`--interval` | `login.interval` | `0`，默认单次登录 |
| `-T`、`--timeout` | `login.timeout` | `10s`，单次校园网门户请求超时 |
| `--network-urls` | `network.urls` | 百度、国内必应 |
| `--network-timeout` | `network.timeout` | `2s`，每个外网网站单独计时 |
| `--network-attempts` | `network.attempts` | 默认 `1`，可选 1 到 10 轮 |
| `--log-level` | `log.level` | 默认 `info`，可选 `debug`、`info`、`warn`、`error` |
| `--log-max-days` | `log.max_days` | OpenWrt 为 3 天，其他平台为 7 天 |

命令行只覆盖指定字段。监测、网络和日志选项传入 `default` 会写回对应的默认值，例如 `./szu-net -T default` 将门户超时恢复为 10 秒。**普通设置命令保存后也会按当前配置运行**，没有监测进程时可能发起登录。

### 配置文件和日志

| 系统 | 配置文件 | 日志目录 |
| --- | --- | --- |
| Linux、macOS、OpenWrt | `~/.szu_net/config.yaml` | `~/.szu_net/logs/` |
| Windows | `%USERPROFILE%\.szu_net\config.yaml` | `%USERPROFILE%\.szu_net\logs\` |

使用 `-c` 或 `--config` 指定已有文件。查询、停止或注销时也要指定同一文件，例如 `./szu-net -c ./router.yaml -s`。日志仍写入用户目录，按日期保存为 `YYYY-MM-DD.log`，每天最多 2 MiB。

```sh
./szu-net --log-level debug --log-max-days 14
./szu-net --log-level default --log-max-days default
```

### 常见问题

**更新密码时提示已在线怎么办？** 门户只返回已在线时，程序无法确认新密码是否正确。先执行 `./szu-net -l`，再执行 `./szu-net -p 新密码`。修改凭据会先停止当前监测，验证失败时保留旧凭据，监测不会自动恢复。

**为什么注销后重启又登录了？** `-l`（`--logout`）只注销当前终端。用 `--autostart status` 查看是否启用了自启动，用 `-s`（`--status`）查看当前监测状态。

**从旧版本升级需要改配置吗？** 已保存的正间隔如果小于 5 分钟，可执行 `./szu-net -t 5m` 更新。旧的 `login.retry_timeout` 会被忽略，退避由程序自动计算。更多选项见 `-h`（`--help`）。

## 从源码构建

使用 Go 1.25 或更高版本，在仓库根目录执行。

```sh
go build -o dist/szu-net .
go test ./...
```

架构、运行流程和完整功能用例见[设计文档](docx/architecture.md)。

## 来源与许可

本项目基于 [nnothing1/szu-srun-login](https://github.com/nnothing1/szu-srun-login) 修改（2026-12-24），遵循 [AGPL-3.0](LICENSE) 协议。

# szu-net

深圳大学教学区校园网登录工具，支持掉线重连和开机自启动。

## 下载

从 [Releases](https://github.com/Yunmengqinghe/szu-net/releases) 下载对应平台的压缩包，解压后在该目录打开终端。每个版本也提供源码包 `Source code (zip)` 和 `Source code (tar.gz)`。

| 系统                 | 下载文件                    | 可执行文件    |
| -------------------- | --------------------------- | ------------- |
| Linux x86_64         | `szu-net-linux-amd64.zip`   | `szu-net`     |
| OpenWrt ARM64 路由器 | `szu-net-openwrt-arm64.zip` | `szu-net`     |
| macOS Apple 芯片     | `szu-net-macos-arm64.zip`   | `szu-net`     |
| Windows x64          | `szu-net-windows-amd64.zip` | `szu-net.exe` |

## 登录

Linux、macOS 和 OpenWrt

```sh
chmod +x ./szu-net
./szu-net -u 你的卡号 -p 你的密码
```

Windows PowerShell

```powershell
.\szu-net.exe -u 你的卡号 -p 你的密码
```

首次登录成功后，直接运行 `./szu-net` 即可。Windows 下换成 `.\szu-net.exe`。账号密码明文保存在用户主目录的 `.szu_net/config.yaml`，请勿分享。

默认每 10 分钟检查一次。掉线时自动登录。如果校园网显示在线，程序会依次访问百度、国内必应和淘宝。任一网站可用就停止检测，全部失败才注销重连。

## 常用命令

| 用途 | 命令 |
| --- | --- |
| 每 5 分钟检查一次 | `./szu-net -t 5m` |
| 关闭定时检查，只登录一次 | `./szu-net -t 0` |
| 恢复默认间隔 | `./szu-net -t 10m` |
| 更新密码 | `./szu-net -p 新密码` |
| 清除本地账号密码 | `./szu-net --clear-credentials` |
| 注销校园网 | `./szu-net -l` |
| 查看全部参数 | `./szu-net -h` |

设置会自动保存，运行中的程序会重新加载。按 **Ctrl+C** 可停止前台监测，当前连接会保留。注销前请先停止监测。

## 后台运行

将程序放在固定位置，首次登录成功后按 Ctrl+C，再执行第一条命令。

```sh
./szu-net --autostart enable   # 立即后台运行并开启自启动
./szu-net --autostart status   # 查看状态
./szu-net --autostart disable  # 停止后台服务并关闭自启动
```

OpenWrt 随设备开机启动，Linux、macOS 和 Windows 默认随用户登录启动。已设置 `-t 0` 时，自启动也只登录一次。

## 自定义外网检测

```sh
./szu-net --network-urls 'https://www.baidu.com,https://cn.bing.com'
./szu-net --network-urls default  # 恢复默认网站
```

可以设置一个或多个 HTTPS 地址。默认只测 1 轮，整轮共用 5 秒。其他设置见 [配置示例](config.example.yaml)。

## 从源码构建

使用 Go 1.25 或更高版本，在仓库根目录运行 `go build -o dist/szu-net .`。另见[设计与用例](docx/architecture.md)。

## 来源与许可

本项目基于 [nnothing1/szu-srun-login](https://github.com/nnothing1/szu-srun-login) 修改（2026-12-24），遵循 [AGPL-3.0](LICENSE) 协议。

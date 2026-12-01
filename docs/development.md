# 开发指南

以下命令在仓库根目录运行。使用与安装见 [README](../README.md) 和 [使用指南](usage.md)。

## 构建与发布

开发者从源码构建需要 Go 1.26、`make` 和 C 编译器。macOS 可运行 `xcode-select --install` 安装命令行工具；Ubuntu 可安装 `build-essential`，精简的 Linux 环境还需提供 `tzdata` 才能使用 IANA 时区。以下命令会为 SQLite 启用 CGO：

```sh
make build    # 在仓库根目录生成 ./agent-wake
make install  # 直接编译并安装，无需先运行 make build
make release  # 为本机系统与架构构建预编译包
```

`make install` 将二进制安装到 `GOBIN`，未设置时使用 `$(go env GOPATH)/bin`（通常为 `~/go/bin`）。将安装目录加入 `PATH` 后，使用指南中的 `./agent-wake` 可改为 `agent-wake`。安装不会注册或启动服务。

在 macOS 或 Linux 开发和验证 system 应用事件时，运行 `make build`，同目录会生成 `agent-wake-system-listener`。从该目录运行 `./agent-wake`，并用 `system capabilities` 查看监听状态。Linux 可执行文件路径应填写 `readlink -f` 得到的实际路径。旧内核可能拒绝普通用户订阅；若管理员确认需要 `CAP_NET_ADMIN`，应只给管理员所有、普通用户不可写的采集器二进制，服务和 Agent 保持普通用户身份。

本地运行 `make release` 后，`release/` 中的本平台包会被替换，其他平台包保留，并重新生成 `checksums.txt`、清理旧式带版本号的包名。CGO 构建需要目标平台的原生环境。

发布四个平台包时，先推送源码，再手动运行 [Build release packages 工作流](../.github/workflows/build-release.yml)。工作流在各平台原生构建、解包运行 CLI 并核对版本，将四个包与校验清单打入 `agent-wake-release` 构建产物。构建成功后用已授权的 GitHub CLI（`gh`）下载：

```sh
make download-release
# RUN_ID 为某次成功的 Actions 运行链接末尾的数字
sh scripts/download-release.sh "$RUN_ID"
```

[下载脚本](../scripts/download-release.sh)默认选择 `master` 上最近一次成功的 `build-release.yml` 运行，下载 `agent-wake-release`，核对四个平台包、SHA-256 和包内文件后更新 `release/`。下载最多尝试三次；下载或校验失败时保留现有文件，更新时保留目录中的其他文件。

检查后将 [`release/`](../release/) 下的四个平台包和校验清单一起提交、推送到 `master`，Skill 即可下载。

## 开发验证

测试使用 Mockey，需要关闭内联及优化：

```sh
go test -gcflags="all=-l -N" ./...
```

验证真实 TRAE CLI 时，先确认同一用户已登录，并把 `TRAE_BIN` 设为 `traecli` 的绝对路径。测试使用隔离的前台服务和非 Git 目录，验证定时任务完成且重启后仍能查询结果：

```sh
make build
AGENT_WAKE_BIN="$PWD/agent-wake" AGENT_WAKE_TRAE_BIN="$TRAE_BIN" \
  go test -count=1 -gcflags="all=-l -N" -run '^TestRun$/^RealOnceSchedule$' ./cmd/agent-wake
```

在隔离的 Linux 用户会话中，可运行 systemd 集成测试。它会注册临时实例，验证后停止并移除：

```sh
make build
AGENT_WAKE_SYSTEMD_BIN="$PWD/agent-wake" \
  go test -count=1 -gcflags="all=-l -N" -run '^TestSystemdService$' ./cmd/agent-wake
```

当前 macOS / Go 1.26.0 环境运行竞态测试时，需保留 Go 运行时的默认编译参数，避免运行时在测试开始前发生 SIGSEGV：

```sh
go test -count=1 -race -gcflags="all=-l -N" \
  -gcflags="runtime/...=" -gcflags="internal/runtime/...=" ./...
```

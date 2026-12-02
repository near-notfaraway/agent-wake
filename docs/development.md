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

本地运行 `make release` 后，本平台包和 `checksums.txt` 写入 `dist/`。每个包包含 `agent-wake` 和对应的独立监听器。CGO 构建需要目标平台的原生环境；macOS 还需要 Swift 编译器。`dist/` 不纳入 Git。

发布时，为待发布提交创建并推送与 `agent-wake --version` 一致的 `v<版本号>` tag。[Build release packages 工作流](../.github/workflows/build-release.yml) 在四个平台原生构建、解包并运行 CLI，核对版本与 tag 后，将四个平台包和 `checksums.txt` 发布到 [GitHub Releases](https://github.com/near-notfaraway/agent-wake/releases)。构建或校验失败时不会发布；发布成功后，Skill 的 CLI 下载地址指向该 Release。

只想验构建时，可在 Actions 中手动运行该工作流，从运行详情下载 `agent-wake-release` 构建产物；手动运行不会发布 Release。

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

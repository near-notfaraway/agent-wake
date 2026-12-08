# 开发指南

在仓库根目录运行以下命令。安装和日常操作见 [README](../README.md) 和 [使用指南](usage.md)。

## 构建与发布

从源码构建需要 Go 1.26、`make` 和 C 编译器。macOS 可用 `xcode-select --install` 安装命令行工具，Ubuntu 可安装 `build-essential`。精简的 Linux 环境还需安装 `tzdata` 才能使用 IANA 时区。以下命令会为 SQLite 启用 CGO：

```sh
make build    # 在仓库根目录生成 ./agent-wake
make install  # 直接编译并安装，无需先运行 make build
make release  # 为本机系统与架构构建预编译包
```

`make install` 将二进制安装到 `GOBIN`，未设置时使用 `$(go env GOPATH)/bin`（通常为 `~/go/bin`）。将安装目录加入 `PATH` 后，使用指南中的 `./agent-wake` 可改为 `agent-wake`。安装不会注册或启动服务。

在 macOS 或 Linux 上开发或验证系统事件时，运行 `make build` 会在同一目录生成 `agent-wake-system-listener`。从该目录运行 `./agent-wake`，用 `system capabilities` 查看监听状态。Linux 应用事件填写实际可执行文件路径，可用 `readlink -f` 获取。旧内核可能拒绝普通用户订阅应用事件。如果管理员确认需要 `CAP_NET_ADMIN`，只给归管理员所有、普通用户不可写的采集器二进制授权。解锁、唤醒和网络恢复事件不需要该权限，平台条件见[使用指南](usage.md)。服务和 Agent 仍以普通用户身份运行。

在本机运行 `make release`，会把对应平台的安装包和 `checksums.txt` 写入 `dist/`。每个包都包含 `agent-wake` 和该平台的独立监听器。CGO 构建需要目标平台的原生环境，macOS 还需要 Swift 编译器。`dist/` 不纳入 Git。

发布时，为待发布提交创建并推送与 `agent-wake --version` 一致的 `v<版本号>` tag。[Build release packages 工作流](../.github/workflows/build-release.yml) 在四个平台原生构建、解包并运行 CLI，核对版本与 tag 后，将四个平台包和 `checksums.txt` 发布到 [GitHub Releases](https://github.com/near-notfaraway/agent-wake/releases)。构建或校验失败时不会发布；发布成功后，Skill 的 CLI 下载地址指向该 Release。

只验证构建时，可在 Actions 中手动运行工作流，再从运行详情下载构建产物 `agent-wake-release`。手动运行不会发布 Release。

## 开发验证

测试使用 Mockey，需要关闭内联及优化：

```sh
go test -gcflags="all=-l -N" ./...
```

四种 Agent 适配器共用最终 JSON 输出要求和结果校验。CLI 正常结束但结果校验不合格时返回 `failed`，保留适配器原因，不传递不合格的摘要或产物。CLI 终态无法确认时仍返回 `unknown`，登录或权限问题沿用 `needs_user`。

持久化队列负责重试，等待重试期间不入通知队列。重试耗尽后按事件的通知状态筛选发送，缺少有效摘要时补上状态、尝试次数和原因。

先确认运行测试的用户已登录 TRAE，再把 `TRAE_BIN` 设为 `traecli` 的绝对路径。下面的测试在非 Git 目录中通过隔离的前台服务运行真实 TRAE CLI，确认定时任务能完成，且重启服务后仍能查到结果：

```sh
make build
AGENT_WAKE_BIN="$PWD/agent-wake" AGENT_WAKE_TRAE_BIN="$TRAE_BIN" \
  go test -count=1 -gcflags="all=-l -N" -run '^TestRun$/^RealOnceSchedule$' ./cmd/agent-wake
```

下面的前台测试在隔离实例中占满执行槽，检查排队原因和旧任务是否被替代。随后重启服务，用真实 TRAE CLI 运行保留的最新任务。TRAE 沿用当前用户的配置和登录状态：

```sh
AGENT_WAKE_BIN="$PWD/agent-wake" AGENT_WAKE_QUEUE_TRAE_BIN="$TRAE_BIN" \
  go test -count=1 -gcflags="all=-l -N" -run '^TestRun$/^QueuePolicy$' ./cmd/agent-wake
```

在隔离的 Linux 用户会话中运行以下命令，可验证 systemd 集成。测试会注册临时实例，并在验证后停止和移除它：

```sh
make build
AGENT_WAKE_SYSTEMD_BIN="$PWD/agent-wake" \
  go test -count=1 -gcflags="all=-l -N" -run '^TestSystemdService$' ./cmd/agent-wake
```

在 macOS 上使用 Go 1.26.0 运行竞态测试时，保留 Go 运行时的默认编译参数，避免运行时在测试开始前触发 SIGSEGV：

```sh
go test -count=1 -race -gcflags="all=-l -N" \
  -gcflags="runtime/...=" -gcflags="internal/runtime/...=" ./...
```

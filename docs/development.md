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

`make release` 直接在 `release/` 生成固定名称的本平台包，并重新计算所有平台包的 `checksums.txt`。成功构建后替换本平台旧包，其他平台包保留，并清理旧式带版本号的包名。CGO 构建必须使用目标平台的原生环境，不能只设置 `GOOS`、`GOARCH` 做无 CGO 的交叉编译。

本机可直接运行 `make release`；要生成全部四个平台包，推送源码后手动运行 [Build release packages 工作流](../.github/workflows/build-release.yml)。它分别执行代码验证和原生构建，解包后运行 CLI，并核对返回版本符合预期，再生成包含四个包与统一校验清单的 `agent-wake-release` 构建产物。

构建成功后，使用已授权的 GitHub CLI（`gh`）运行：

```sh
make download-release
# RUN_ID 为某次成功的 Actions 运行链接末尾的数字
sh scripts/download-release.sh "$RUN_ID"
```

[下载脚本](../scripts/download-release.sh)默认选择 `master` 上最近一次成功的 `build-release.yml` 运行，下载 `agent-wake-release`，核对四个平台包、SHA-256 和包内文件后更新 `release/`。下载最多尝试三次；下载或校验失败时保留现有文件，更新时保留目录中的其他文件。

[`release/`](../release/) 纳入 Git，只保留各平台当前的 `agent-wake_<系统>_<架构>.tar.gz` 和统一的 `checksums.txt`。检查后将包和校验清单一起提交、推送到 `master`，Skill 即可下载；脚本和工作流都不自动提交或创建 GitHub Release。

## 开发验证

测试使用 Mockey，需要关闭内联及优化：

```sh
go test -gcflags="all=-l -N" ./...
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

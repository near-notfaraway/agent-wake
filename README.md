# agent-wake

`agent-wake` 在本地按时间、文件变化、Webhook、条件或脚本启动 TRAE、Codex、Claude Code 或 Doubao CLI，保存执行结果，并可通知或安排后续跟进。

## 通过 Skill 使用

从 [GitHub 仓库](https://github.com/near-notfaraway/agent-wake) 安装 [`agent-wake` Skill](skills/agent-wake/SKILL.md)，任选一种方式：

**用 `npx skills` 安装。** 需要 Node.js 22.20+，按提示选择你使用的 Agent：

```sh
npx skills add https://github.com/near-notfaraway/agent-wake --skill agent-wake -g
```

**让 Agent 安装。** 在对话里说：

> 请从 https://github.com/near-notfaraway/agent-wake 全局安装 `agent-wake` Skill。

**手动安装。** 克隆仓库或从 GitHub 下载 ZIP，把整个 `skills/agent-wake/` 目录复制到客户端识别的 Skill 目录。例如，在 TRAE 项目中复制到 `.trae/skills/agent-wake/`。

初始化时，如果没有可用的 `agent-wake` CLI，Skill 会直接从仓库 [`release/`](release/) 下载对应平台的当前预编译包并校验后安装，无需克隆源码或安装 Go、make、C 编译器。Agent CLI 仍需由同一用户安装并登录。

安装后可以这样说：

1. “用 `agent-wake` Skill 初始化服务，使用我已登录的 Codex。”已有服务时，提供它的数据目录。
2. “创建「资料整理」事件，每周一上午 10 点（北京时间）总结 `/实际的/资料目录` 里的资料。”
3. “查一下「资料整理」最近一次的执行结果。”需要改配置时，可以说“把「资料整理」改到上午 11 点。”

## 预编译安装

`release/` 纳入 Git，只保留各平台当前的 `agent-wake_<系统>_<架构>.tar.gz` 和统一的 `checksums.txt`。安装脚本直接从 `master` 分支下载对应文件，不经过 GitHub Releases，也不在 Skill 中固定版本。可以让 Skill 初始化，也可以直接运行安装脚本：

```sh
# SKILL_DIR 是已安装的 Skill 目录，必须是绝对路径
AW=$(sh "$SKILL_DIR/scripts/install.sh")
"$AW" --help
```

默认安装到 `~/.local/share/agent-wake/packages/<包的SHA-256>/agent-wake`。若设置了绝对路径的 `XDG_DATA_HOME`，则使用其下的 `agent-wake/`。脚本只向 stdout 输出可执行文件的绝对路径，不要求修改 `PATH`；最近安装路径另存于 `agent-wake/current`。每次安装先读取最新校验清单，同一构建直接复用，不重复下载；新构建按包的 SHA-256 单独保存，不会覆盖旧二进制。

在线安装需要 `curl`、`tar`、`sha256sum` 或 `shasum`。构建流程支持 macOS/Linux 的 amd64、arm64，实际可安装平台以 `release/checksums.txt` 为准。GitHub 构建的 macOS 包面向 macOS 15 及以上，Linux 包面向 glibc 2.35 及以上，不适用于 Alpine 的 musl 环境；精简 Linux 还需安装 `tzdata`。预编译包只包含 `agent-wake`，不包含 Agent CLI、凭据或任务数据。

离线安装或构建包尚未推送时，`RELEASE_DIR` 指向包含本机对应 `.tar.gz` 和 `checksums.txt` 的本地 `release/` 目录：

```sh
AW=$(sh "$SKILL_DIR/scripts/install.sh" --release-dir "$RELEASE_DIR")
```

可通过 `AGENT_WAKE_RELEASE_URL` 指定提供同名文件的 HTTPS 镜像目录。安装新版本不会替换运行中的服务。升级时先核对数据库兼容性与当前启动参数，再停止旧服务、用新二进制和同一数据目录启动并回查。当前项目不提供跨 schema 迁移；不兼容时不能直接切换或删除原数据。

## 构建与发布

开发者从源码构建需要 Go 1.26、`make` 和 C 编译器。macOS 可运行 `xcode-select --install` 安装命令行工具；Ubuntu 可安装 `build-essential`，精简的 Linux 环境还需提供 `tzdata` 才能使用 IANA 时区。以下命令会为 SQLite 启用 CGO：

```sh
make build    # 在仓库根目录生成 ./agent-wake
make install  # 直接编译并安装，无需先运行 make build
make release  # 为本机系统与架构构建预编译包
```

`make install` 将二进制安装到 `GOBIN`，未设置时使用 `$(go env GOPATH)/bin`（通常为 `~/go/bin`）。将安装目录加入 `PATH` 后，下文命令中的 `./agent-wake` 可改为 `agent-wake`。安装不会注册或启动服务。

`make release` 直接在 `release/` 生成固定名称的本平台包，并重新计算所有平台包的 `checksums.txt`。成功构建后替换本平台旧包，其他平台包保留，并清理旧式带版本号的包名。CGO 构建必须使用目标平台的原生环境，不能只设置 `GOOS`、`GOARCH` 做无 CGO 的交叉编译。

本机可直接运行 `make release`；要生成全部四个平台包，推送源码后手动运行 [Build release packages 工作流](.github/workflows/build-release.yml)。它分别执行验证、原生构建和安装检查，再生成包含四个包与统一校验清单的 `agent-wake-release` 构建产物。下载并解压到仓库 `release/`，检查后将包和校验清单一起提交、推送到 `master`，Skill 即可下载。工作流不自动提交或创建 GitHub Release。

## 启动服务

直接运行 `./agent-wake` 或加 `--help` 可查看命令列表。用 `./agent-wake help event` 查看分类帮助，用 `./agent-wake service start --help` 查看具体参数。帮助无需指定数据目录或启动服务；加 `--json` 时，帮助文本在 `data.usage`。

请为 `DATA_DIR` 指定一个较短的专用绝对路径：Unix socket 的完整路径不能超过 103 字节。若目录已存在，所有者必须是当前用户，权限必须为 `0700`。

```sh
./agent-wake --data-dir "$DATA_DIR" service start \
  --trae-bin "$TRAE_BIN"
```

如果 TRAE 已能在终端正常执行，使用同一个可执行文件，并省略 `--trae-home` 和额外的 `--trae-arg`，沿用已有配置、登录状态、权限和会话保存设置。只有需要独立的 TRAE 配置目录时才设置 `--trae-home`；排查后台调用时，应保持终端与服务的目录、参数和执行期限一致。

`service start` 和 `service foreground` 至少指定一个 Agent，可组合使用。原来只配置 TRAE 的启动方式不变。各 `--*-bin` 必须指向绝对路径下的可执行文件，可选目录也必须使用绝对路径：

| 事件的 `agent` | 服务参数 | 子进程专用的可选目录 |
|---|---|---|
| `trae` | `--trae-bin` | `--trae-home` 设置 `TRAE_HOME`；仍可重复传入 `--trae-arg=<arg>` |
| `codex` | `--codex-bin` | `--codex-home` 设置 `CODEX_HOME` |
| `claude` | `--claude-bin` | `--claude-config-dir` 设置 `CLAUDE_CONFIG_DIR` |
| `doubao` | `--doubao-bin` | 沿用运行用户的 Doubao CLI 配置 |

目录选项只传给对应的子进程；省略时沿用该 CLI 的环境。Codex 的模型、沙箱和其他设置在 `CODEX_HOME/config.toml` 中管理；Claude Code 的设置在 `CLAUDE_CONFIG_DIR/settings.json` 中管理，macOS 登录可能使用与配置目录关联的钥匙串条目。目录选项不会清除进程继承的凭证、项目设置或托管策略。只在信任的本地目录运行；Codex 仍执行原生工作目录信任检查。Codex 和 Claude Code 不提供透传参数，非交互和结构化输出参数由适配器固定，不替 CLI 批准权限或登录。

Doubao CLI 先由同一用户在终端执行 `doubao login`，再将 `command -v doubao` 返回的绝对路径传给 `--doubao-bin`。每次执行独立调用 `doubao --output-format json -p -`，使用 CLI 自身的权限设置；无法核实执行结果时记为 `unknown`。安装入口若依赖 `node`，后台服务的 `PATH` 也必须能找到它；也可以将 `--doubao-bin` 指向一个可执行脚本，由脚本设置 `PATH`，再用 `exec /绝对路径/doubao "$@"` 启动 CLI。可用平台以 Doubao CLI 安装器为准，2.38.2 的安装器拒绝 `linux-arm64`。

`service start` 在 macOS 注册当前用户的 LaunchAgent，在 Linux 注册并启用当前用户的 systemd 服务。查询状态用 `service status`，停用并移除注册用 `service stop`。三个命令应使用相同的 `--data-dir`。macOS 如果指定了 `--launch-agent-dir`，也要保持一致。修改启动参数前先停止，再用新参数启动。

Linux 需要运行中的 systemd 用户管理器，unit 文件保存在 `~/.config/systemd/user`（设置 `XDG_CONFIG_HOME` 时使用其下的 `systemd/user`）。服务使用用户管理器的环境；请先确认同一用户能运行对应的 Agent CLI。如果需要在开机后未登录时运行或登出后继续运行，由管理员为该用户配置 `loginctl enable-linger`。可用 `journalctl --user -u <target>` 查看日志，`target` 由 `service status` 返回。

没有 systemd 用户管理器或需要在终端调试时，将 `service start` 换成 `service foreground`，用 `Ctrl+C` 或 `SIGTERM` 停止。CLI 通过私有 Unix socket 与服务通信。

如需 Webhook，在启动时添加 `--webhook-port=<端口>`。默认不监听 TCP；启用后只监听 `127.0.0.1`，管理命令仍不能通过 TCP 访问。

## 登记与管理任务

在另一个终端使用同一个 `DATA_DIR`：

```sh
./agent-wake --data-dir "$DATA_DIR" event create --file event.json --json
./agent-wake --data-dir "$DATA_DIR" event get "$EVENT_ID" --json
./agent-wake --data-dir "$DATA_DIR" event list --json
./agent-wake --data-dir "$DATA_DIR" event update "$EVENT_ID" --file patch.json --json
./agent-wake --data-dir "$DATA_DIR" event pause "$EVENT_ID" --json
./agent-wake --data-dir "$DATA_DIR" event resume "$EVENT_ID" --json
./agent-wake --data-dir "$DATA_DIR" event cancel "$EVENT_ID" --json
./agent-wake --data-dir "$DATA_DIR" execution list --event-id "$EVENT_ID" --json
./agent-wake --data-dir "$DATA_DIR" execution get "$EXECUTION_ID" --json
./agent-wake --data-dir "$DATA_DIR" execution continue "$EXECUTION_ID" --json
./agent-wake --data-dir "$DATA_DIR" execution stop "$EXECUTION_ID" --json
```

`--file -` 表示从标准输入读取 JSON；省略 `--event-id` 会列出所有执行。使用 `--json` 时，成功响应包含 `data`，失败响应包含 `error.code` 和 `error.message`，且命令返回非零退出码。SQLite 由服务写入。

例如，将下列内容保存为 `event.json`，把执行时间设为将来，把工作目录换成已存在的绝对路径：

```json
{
  "name": "整理目录资料",
  "mode": "once",
  "agent": "trae",
  "instructions": "总结这个目录里的资料。",
  "work_dir": "/Users/example/notes",
  "trigger": {"type": "schedule", "at": "2030-12-01T09:00:00+08:00"}
}
```

`mode` 可选 `once`（一次性）或 `repeat`（可重复触发）。同一来源标识已有活跃执行时不会重复登记。`repeat` 可在创建时设置 `dedupe_after_finish: true`，让去重覆盖已结束的执行；默认只查活跃执行。`mode` 和 `dedupe_after_finish` 创建后不可改。

`agent` 必填，取 `trae`、`codex`、`claude` 或 `doubao`。修改 `agent` 只影响后续登记；已登记的执行，包括重试和人工接续，仍用原快照中的 Agent。服务没有配置对应的 CLI 时，执行停在 `needs_user`，不会调用其他 Agent。配置并重启服务后，可用 `execution continue` 继续原执行。

`attempt_timeout_seconds` 默认是 1800 秒；`retry_count` 默认允许额外重试 3 次；`retry_interval_seconds` 默认是 300 秒。不支持的字段和 `null` 会被拒绝。

## 触发规则

| 类型 | `trigger` 示例 | 行为 |
|---|---|---|
| 定时 `schedule` | `{"type":"schedule","cron":"30 9 * * 1-5","timezone":"Asia/Shanghai"}` | `repeat` 用五字段 `cron`，`once` 用 `at`。时区默认为本机时区。 |
| 文件 `file` | `{"type":"file","directory":"/Users/example/inbox","glob":"*.txt"}` | 首次扫描只建立基线。只检查目录内匹配的普通文件，不递归、不读符号链接。新增或修改的文件大小和修改时间稳定 2 秒后，记录相对路径和内容的 SHA-256。 |
| Webhook `webhook` | `{"type":"webhook","token":"replace-with-a-random-secret"}` | 向 `http://127.0.0.1:<端口>/v1/hooks/<事件ID>` 发送 `POST`，设置 `Authorization: Bearer <令牌>`。服务仅保存令牌摘要，不在查询、执行快照或通知中返回令牌。 |
| 条件 `condition` | `{"type":"condition","command":"/usr/bin/test","args":["-f","ready.txt"]}` | 退出码 0 表示成立，1 表示不成立，其他退出码及超时记为错误并保留上次有效状态。首次成立或从不成立变为成立时登记。 |
| 脚本 `script` | `{"type":"script","command":"/Users/example/bin/check-ready"}` | 退出码 0 且 stdout 为空时不触发，否则须只输出一个与 Webhook 正文同格式的 JSON 对象。非零、超时或输出非法只记触发错误。 |

`at` 接受 RFC 3339 时间或没有偏移量的本地日期时间，可用 `trigger.timezone` 指定 IANA 时区。夏令时回拨导致一次性本地时间有两个解释时，须写明偏移量；跳时中不存在的一次性本地时间会被拒绝。周期日程跳过不存在的时间，回拨时的两次时间按各自 UTC 时刻登记。

Webhook 和脚本只接受 `{"source_id":"ready-1","context":{"label":"ready"}}`：`source_id` 是非空标识，`context` 是可选的 JSON 对象，总大小不超过 64 KiB。不能通过输入设置命令、Agent 参数或任务指令。Webhook 新登记返回 `202`，去重返回 `200`，均携带 `data.execution_id`。请求无效、令牌不符、事件不存在、超限分别返回 `400`、`401`、`404`、`413`；暂停或配置版本冲突返回 `409`，无法提交时返回 `503`。

条件和脚本在事件的 `work_dir` 下直接运行本地配置的绝对路径，不经 shell 拼接。服务启动或规则生效后开始检查，之后默认每 300 秒检查一次，每次最多 30 秒；可设置 `interval_seconds` 和 `timeout_seconds`。条件与脚本检查共用 4 个并发槽，槽满时等待后续轮询，检查完成后再计算下次检查时间。只配置你信任的程序。触发上下文会作为数据传给 Agent，但提示文字不能代替 Agent 自身的权限约束。

修改条件事件的工作目录、触发类型、命令或参数后会重新建立条件基线；只改指令或轮询间隔时保留基线。

## 通知与跟进

缺省不发通知。事件可配置 `"notification":{"command":"/Users/example/bin/notify","args":[]}`，更新时用 `"notification":false` 关闭后续执行的通知。通知默认在完成、重试耗尽（含结果不明）或需要用户处理时发送。可用 `when` 列出所需的结果状态：`completed`、`failed`、`unknown`、`needs_user`，或尝试被取消时的 `canceled`。

通知命令从 stdin 读取 JSON，其中包含 `notification_id`、`event_id`、`execution_id`、`status`、`summary`、`artifacts`。退出码 0 表示成功，非零和超时只重试通知，默认每 5 分钟重试一次，最多 3 次重试；默认超时 30 秒，可用 `timeout_seconds` 修改。执行详情包含通知状态、尝试次数及下次时间。发送和保存发送结果之间异常退出时可能重发，接收方应按相同的 `notification_id` 去重。

创建跟进事件时设置 `parent_execution_id`，服务复制原事件 ID、原执行 ID 和已有的摘要或产物引用。跟进执行把这份快照传给 Agent；后续修改、暂停或取消跟进，不会改变原执行。跟进规则与父任务独立。

## 排队、停止与恢复

所有 Agent 共用两个执行槽；槽满时，到期任务仍会登记并排队。服务停机、系统睡眠或事件暂停时错过的日程只记历史，不补跑。一次性任务会标记为 `missed`，周期任务等待下一次正常时刻。已登记的执行和重试不受此限制。执行详情包含登记时的配置、触发上下文、每次尝试和结果。

Linux 以恢复后的第一次稳定采样作为睡眠结束边界，紧贴唤醒时刻的任务也可能被记为错过。如果内核既没有在时钟中累计挂起时间，也没有提供可读的成功挂起计数，服务无法识别这次睡眠。

修改、暂停或取消事件只影响后续触发。要停止已经登记的执行，使用 `execution stop`。如果任务正在运行，服务会等直接子进程退出，再记录取消并释放执行槽。停止执行或关闭服务都不会撤销已经产生的外部影响。

退出码 0 或进度消息都不能单独证明任务完成。服务会检查 CLI 的终态，再读取结构化任务结果。无法确认结果时记为 `unknown`；可识别的登录或权限问题进入 `needs_user`；超时按失败处理。

服务异常退出后，只有确认旧进程已退出，才会再次尝试。无法确认时，执行显示为 `unknown`，带有 `exit_unverified` 标记，并占用一个执行槽。如果你已独立核实旧子进程退出，可以用 `execution continue <id> --confirm-exited` 重新尝试，或用 `execution stop <id> --confirm-exited` 结束记录；两个命令都不会向旧进程发信号。macOS 和 Linux 都能通过开机标识确认旧进程是否属于上一次开机，再按原重试策略自动恢复。任一开机标识不可读时，仍需人工确认。

项目尚处于早期使用阶段，不提供数据库迁移。新库直接创建当前完整表结构（SQLite schema 4），同版本数据库可直接重用。遇到不支持的旧库时，先停止服务，移走或删除专用目录中的 `wake.db`，再启动服务重建；原有事件和执行历史不会保留，需要重新登记。

## 开发验证

测试使用 Mockey，需要关闭内联及优化：

```sh
go test -gcflags="all=-l -N" ./...
```

在隔离的 Linux 用户会话中，可运行 systemd 集成测试。它会注册临时实例，验证后停止并移除：

```sh
make build
AGENT_WAKE_SYSTEMD_BIN="$PWD/agent-wake" \
  go test -count=1 -gcflags="all=-l -N" -run '^TestSystemdLifecycle$' ./cmd/agent-wake
```

当前 macOS / Go 1.26.0 环境运行竞态测试时，需保留 Go 运行时的默认编译参数，避免运行时在测试开始前发生 SIGSEGV：

```sh
go test -count=1 -race -gcflags="all=-l -N" \
  -gcflags="runtime/...=" -gcflags="internal/runtime/...=" ./...
```

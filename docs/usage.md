# 使用指南

日常操作可以交给 Skill，入门示例见 [README](../README.md)。要手动安装、管理服务或了解任务如何运行，可参考本指南。

## 安装 Skill

通过 Agent 或 `npx skills` 安装的步骤见 [README](../README.md)。手动安装时，从仓库获取完整的 [`skills/agent-wake/`](https://github.com/near-notfaraway/agent-wake/tree/master/skills/agent-wake) 目录，保留原有结构，再把 `agent-wake/` 放到客户端识别的位置，例如 TRAE 项目内的 `.trae/skills/agent-wake/`。

## 预编译安装

安装脚本从最新 GitHub Release 下载 `checksums.txt` 和本机对应的 `agent-wake_<系统>_<架构>.tar.gz`。可以让 Skill 初始化，也可以直接运行安装脚本：

```sh
# SKILL_DIR 是已安装的 Skill 目录，必须是绝对路径
AW=$(sh "$SKILL_DIR/scripts/install.sh")
"$AW" --help
```

CLI 和监听器默认装在同一个目录：`~/.local/share/agent-wake/packages/bundle-<包的SHA-256>/`。如果 `XDG_DATA_HOME` 指向绝对路径，脚本会改用其下的 `agent-wake/`。脚本会创建或更新符号链接 `~/.local/bin/agent-wake`，标准输出只打印 CLI 的绝对路径，并把最近一次安装的路径记在 `agent-wake/current`。安装时先读取最新校验清单：相同构建直接复用，新构建按包的 SHA-256 另存一份，不覆盖旧二进制。

若 `~/.local/bin` 尚未在 `PATH` 中，执行以下命令，并将第一行加入所用 shell 的启动文件（例如 zsh 的 `~/.zshrc` 或 bash 的 `~/.bashrc`），让新终端也能直接使用：

```sh
export PATH="$HOME/.local/bin:$PATH"
command -v agent-wake
agent-wake --help
```

在线安装需要 `curl`、`tar`，以及 `sha256sum` 或 `shasum`。构建流程支持 macOS/Linux 的 amd64、arm64，实际可安装平台以 Release 的 `checksums.txt` 为准。GitHub 构建的 macOS 包面向 macOS 15 及以上，Linux 包面向 glibc 2.35 及以上，不适用于 Alpine 的 musl 环境；精简 Linux 还需安装 `tzdata`。预编译包包含 `agent-wake` 和对应平台的 `agent-wake-system-listener`，不包含 Agent CLI、凭据或任务数据。

离线安装或构建包尚未发布时，`RELEASE_DIR` 指向包含本机对应 `.tar.gz` 和 `checksums.txt` 的本地目录（例如 `make release` 生成的 `dist/`）：

```sh
AW=$(sh "$SKILL_DIR/scripts/install.sh" --release-dir "$RELEASE_DIR")
```

可通过 `AGENT_WAKE_RELEASE_URL` 指定提供同名文件的 HTTPS 镜像目录，或指定某个版本的 GitHub Release 下载目录（`https://github.com/near-notfaraway/agent-wake/releases/download/<tag>`）。

如果指定的旧 Release 只包含 CLI，新版安装脚本会拒绝该包并保留现有安装。请选择同时包含 CLI 和监听器的 Release。

## 升级

对 Agent 说「升级 agent-wake」，会一起更新 Skill 和程序。等没有任务运行时，Skill 再切换目标服务，保留原启动配置、事件和执行历史。只更新其中一项时，可以说「只更新 agent-wake Skill」或「只升级 agent-wake 程序」。

如果已安装的 Skill 还不认识这条指令，可以说：

> 请从 https://github.com/near-notfaraway/agent-wake 获取最新的 `skills/agent-wake/` 目录，更新我已安装的 Skill，再读取新版 `SKILL.md`，按其中的流程从 GitHub Releases 升级程序和当前服务。

用 `npx skills` 全局安装的用户也可以先运行 `npx skills update agent-wake -g`，再说「只升级 agent-wake 程序」。

手动升级时，先按「预编译安装」下载并校验新二进制。脚本会更新命令入口，已经运行的服务仍用原二进制。记下原可执行文件路径和启动参数，等任务结束后停止服务并备份数据目录。用新二进制、原参数和同一数据目录启动，再核对实际运行路径，并确认事件和执行历史仍可查询。完整步骤见 [Skill 升级流程](../skills/agent-wake/SKILL.md#升级)。

## 启动服务

以下示例使用源码构建后的 `./agent-wake`；通过预编译脚本安装时，替换为 `"$AW"`。源码构建方法见 [开发指南](development.md)。

直接运行 `./agent-wake` 或加 `--help` 可查看命令列表。用 `./agent-wake help event` 查看分类帮助，用 `./agent-wake service start --help` 查看具体参数。`./agent-wake --version` 查询 CLI 版本。帮助和版本查询无需指定数据目录或启动服务；加 `--json` 时，帮助文本在 `data.usage`，版本在 `data.version`。

给 `DATA_DIR` 指定一个较短的专用绝对路径，确保 Unix socket 的完整路径不超过 103 字节。已有目录必须归当前用户所有，权限为 `0700`。

```sh
./agent-wake --data-dir "$DATA_DIR" service start \
  --trae-bin "$TRAE_BIN"
```

四种 Agent 默认都沿用服务运行用户的 CLI 配置、登录状态和权限。先用该用户在终端确认 CLI 能运行，再启动服务；需要另用配置目录时才传对应选项。后台服务有自己的进程环境，不会自动继承终端临时设置的环境变量。后台调用出问题时，核对运行用户、工作目录、环境和参数。

TRAE 和 Codex 执行器默认跳过 Git 仓库检查。Claude Code 和 Doubao 不要求工作目录是 Git 仓库。四种 Agent 都使用事件的 `work_dir`。

`service start` 和 `service foreground` 至少指定一个 Agent，可组合使用。各 `--*-bin` 必须指向绝对路径下的可执行文件，可选目录也必须使用绝对路径：

| 事件的 `agent` | 服务参数 | 子进程专用的可选目录 |
|---|---|---|
| `trae` | `--trae-bin` | `--trae-home` 设置 `TRAE_HOME` |
| `codex` | `--codex-bin` | `--codex-home` 设置 `CODEX_HOME` |
| `claude` | `--claude-bin` | `--claude-config-dir` 设置 `CLAUDE_CONFIG_DIR` |
| `doubao` | `--doubao-bin` | 无配置目录覆盖选项 |

目录选项只传给对应的子进程；省略时沿用该 CLI 的环境。Codex 的默认模型、沙箱和其他设置在 `CODEX_HOME/config.toml` 中管理；Claude Code 的设置在 `CLAUDE_CONFIG_DIR/settings.json` 中管理，macOS 登录可能使用与配置目录关联的钥匙串条目。目录选项不会清除进程继承的凭证、项目设置或托管策略。只在信任的本地目录运行；非交互和结构化输出参数由适配器固定，CLI 仍管理自身的权限和登录。

Agent CLI 的平台支持与 agent-wake 的预编译平台分别以各自安装说明为准。使用 Doubao 时，由服务运行用户执行 `doubao login`，再把 `command -v doubao` 返回的绝对路径传给 `--doubao-bin`。如果安装入口依赖 `node`，后台服务的 `PATH` 也必须能找到它；也可把 `--doubao-bin` 指向一个设置 `PATH` 后执行 `exec /绝对路径/doubao "$@"` 的脚本。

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

创建事件所需的 JSON、触发类型、默认值和更新规则见[事件配置](../skills/agent-wake/references/event-config.md)。如果服务没有配置事件指定的 Agent CLI，该次执行会进入 `needs_user`。配置 CLI 并重启服务后，可用 `execution continue` 继续原执行。

## 监听应用、解锁、唤醒与网络恢复

`system` 事件使用预编译包随附的独立进程 `agent-wake-system-listener`，无需自行编译。服务在有启用的系统事件规则时按需启动监听器，监听器与 CLI 保持在同一目录。

用同一个数据目录查询监听能力：

```sh
./agent-wake --data-dir "$DATA_DIR" system capabilities --json
```

先用 `system capabilities` 确认监听器可用，再按[事件配置](../skills/agent-wake/references/event-config.md)创建规则。macOS 填 Bundle ID，Linux 填实际可执行文件路径（可用 `readlink -f` 查询）。旧 Linux 内核可能要求管理员给独立监听器授予 `CAP_NET_ADMIN`，安装脚本不会自行授权。如需授权，由管理员维护受保护的监听器副本；升级后需确认新监听器也已获得所需权限，主服务始终以普通用户运行。

创建后，用返回的事件 ID 查询 `trigger_status`；显示 `listening` 才表示已开始监听：

```sh
./agent-wake --data-dir "$DATA_DIR" event get "$EVENT_ID" --json
```

服务停机期间启动又退出的应用无法补登记。

屏幕解锁使用 `{"type":"system","event":"session.unlock"}`，不填 `bundle_id` 或 `executable`。默认每次解锁触发；设置 `"dedupe":"day"` 后，每个配置时区的自然日只触发一次。重复事件还需在创建时设置 `"dedupe_after_finish":true`。亮屏、切换到活动会话和发出解锁请求都不算解锁，服务停机期间发生的解锁也不会补登记。

macOS 服务须运行在当前用户的图形会话中，通过系统分布式解锁通知监听。Linux 支持向 systemd-logind 更新 `LockedHint` 的 GNOME、KDE 桌面，订阅当前用户本地图形会话从锁定到解锁的状态变化，无需进程监听所用的 `CAP_NET_ADMIN`。SSH、纯终端以及不向 logind 报告锁定状态的桌面不产生此事件。`system capabilities` 列出实现的事件类型；实际能否采集仍需创建规则并检查监听状态及解锁后的执行记录。

系统唤醒使用 `{"type":"system","event":"system.wake"}`，不填应用标识。macOS 监听 `NSWorkspace.didWakeNotification`；Linux 监听 logind 的 `PrepareForSleep` 睡眠周期结束信号，无需桌面环境，也无需 `CAP_NET_ADMIN`。Linux 通过 logind 发起的挂起或休眠恢复可产生此事件；直接绕过 logind 的睡眠操作不在监听范围内。只打开屏幕、解锁或重新连接 SSH 不产生唤醒事件。

唤醒事件同样支持 `occurrence` 和 `day` 去重，不补登记服务停机期间的唤醒。睡眠后唤醒并解锁会分别产生 `system.wake` 和 `session.unlock`，可按需要只配置其中一种。内部睡眠监测继续处理错过的日程，与这两类用户事件各自独立。

网络恢复使用 `{"type":"system","event":"network.online"}`，不填应用标识。监听系统网络路径从不可用到可用的变化，启动时已经在线不会触发，持续在线时切换网卡也不会重复触发。支持 `occurrence` 和 `day` 去重，不补历史事件，也不接受 `on_start: "today"`。

macOS 使用 `NWPathMonitor` 的网络路径状态；Linux 订阅内核 rtnetlink 的网卡、地址和路由通知，以主路由表中存在 IPv4 或 IPv6 默认路由、对应网卡已启用且链路可用，并具有同族非链路本地地址为在线条件。Linux 无需桌面、NetworkManager 或额外权限；仅在自定义策略路由表中配置默认路由的网络不在该判定范围内。网络路径可用不代表某个网站可访问，DNS、门户认证或外部服务故障不单独产生此事件。唤醒后如果网络先不可用再恢复，会分别登记唤醒和网络恢复。

## 查询通知状态

要在任务结束后收到通知，可以让 Agent 按[飞书](../skills/agent-wake/references/feishu-notification.md)、[企业微信](../skills/agent-wake/references/wecom-notification.md)、[SMTP 邮件](../skills/agent-wake/references/smtp-notification.md)或 [macOS 通知栏](../skills/agent-wake/references/macos-notification.md)配方配置发送命令。先在对应的后台环境试发，确认后再保存事件配置。

通知失败时，先用 `execution get` 查看通知状态、尝试次数和下次重试时间。通知重试不会重新执行 Agent。通知字段和试发步骤见[事件配置](../skills/agent-wake/references/event-config.md)。

## 进阶示例

### 同一告警只登记一次

> 创建重复触发的「异常分析」：每分钟运行 `/实际路径/check-alerts`，用 Claude Code 在 `/实际项目目录` 分析告警上下文给出的日志。同一告警 ID 即使在原执行结束后重复上报，也不另建执行。

无告警时脚本不输出；有告警时输出稳定的 `source_id` 和日志上下文，事件创建时启用 `dedupe_after_finish`。

### 用另一个 Agent 复核结果

先查询「变更评审」最近一次成功完成的执行，拿到执行 ID、摘要和报告路径。再对 Skill 说：

> 基于这个执行创建一次性的「评审复核」：五分钟后用 Claude Code 在同一个项目目录复核报告，把原执行 ID 设为 `parent_execution_id`，将复核结论保存为新报告。

先为服务配置 Claude Code。复核是另一个有独立触发规则的事件，需要手动创建；原任务完成时不会自动启动复核。

## 排队、停止与恢复

所有 Agent 共用两个执行槽。槽满时，服务仍会登记到期任务，让它们排队等待。停机、系统睡眠或事件暂停期间错过的日程只记历史，不补跑：一次性任务标为 `missed`，周期任务等到下一次正常触发。这条规则不影响已登记的执行和重试。执行详情记录了登记时的配置、触发上下文、每次尝试和结果。

同一事件按登记顺序逐个执行。如果前一项在等重试、等用户处理，或其旧进程是否退出还未确认，后面的执行也要等。用 `execution list` 和 `execution get` 查询时，处于 `queued`、`retry_wait` 的执行会返回 `queue`：

- `waiting_seconds`：从登记或上次尝试结束到查询时的等待秒数，不包含先前尝试的运行时间。
- `reason`：`ready` 表示可以调度，`slots_full` 表示执行槽已满，`retry_delay` 表示还没到重试时间。`event_queued`、`event_running`、`event_retry_wait`、`event_needs_user`、`event_exit_unverified` 表示在等同一事件中更早的执行。
- `blocked_by_execution_id`：仅在等待同一事件的前序执行时返回，值为该前序执行的 ID。

默认 `queue_policy: "all"` 会保留每次独立触发。周期报告、状态刷新等重复事件如果只关心最新状态，可在创建或更新时设置 `queue_policy: "latest"`。每次收到未被去重的新触发，服务会把同一事件中从未开始的旧 `queued` 执行标为 `superseded`，再登记新执行。最新以登记顺序为准，与载荷中的业务时间无关。被替代的记录仍可查，但不会执行或发送执行结果通知。

latest 会保留已经尝试过的执行，包括运行中、等待重试、等待用户处理或尚未确认旧进程退出的执行。切到 latest 时不会立即清理队列，等下次有新触发才会替代符合条件的旧任务。告警、文件或 Webhook 请求需要逐条处理时，保持 all。

Linux 以恢复后的第一次稳定采样作为睡眠结束边界，紧贴唤醒时刻的任务也可能被记为错过。如果内核既没有在时钟中累计挂起时间，也没有提供可读的成功挂起计数，服务无法识别这次睡眠。

修改、暂停或取消事件只影响后续触发。要停止已经登记的执行，使用 `execution stop`。如果任务正在运行，服务会等直接子进程退出，再记录取消并释放执行槽。停止执行或关闭服务都不会撤销已经产生的外部影响。

退出码 0 或进度消息都不能单独证明任务完成。适配器会在任务指令后附加最终 JSON 输出要求，并检查 CLI 终态和结构化结果。CLI 正常结束但结果不符合约定时记为 `failed`，不采用其中的摘要或产物；无法确认 CLI 终态时记为 `unknown`。可识别的登录或权限问题进入 `needs_user`；超时按失败处理。

`failed` 和 `unknown` 按事件的重试配置再次执行，重试耗尽后才按 `notification.when` 发送通知。没有有效摘要时，通知会包含最终状态、尝试次数和原因。

服务异常退出后，只有确认旧进程已退出，才会再次尝试。无法确认时，执行显示为 `unknown`，带有 `exit_unverified` 标记，并占用一个执行槽。如果你已独立核实旧子进程退出，可以用 `execution continue <id> --confirm-exited` 重新尝试，或用 `execution stop <id> --confirm-exited` 结束记录；两个命令都不会向旧进程发信号。macOS 和 Linux 都能通过开机标识确认旧进程是否属于上一次开机，再按原重试策略自动恢复。任一开机标识不可读时，仍需人工确认。

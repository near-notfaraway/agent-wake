# agent-wake

**用一个本地服务把事件触发、Agent 执行和结果通知连起来。** 每条规则可以指定何时触发、用哪个 Agent、何时通知；排队、去重、超时和重试由 agent-wake 统一处理。

- **多种方式触发。** 支持一次性和周期日程、文件变化、Webhook、条件检查、脚本输出，以及 macOS 和 Linux 上的应用启动、退出、屏幕解锁、系统唤醒和网络恢复（`system`）。系统事件由随包安装的独立监听器接收原生事件，不靠轮询。Linux 解锁适用于 GNOME/KDE，唤醒和网络恢复无需桌面，具体条件见[使用指南](docs/usage.md)。
- **按事件选 Agent。** 同一服务可以运行 TRAE、Codex、Claude Code 和 Doubao CLI。触发规则与执行器分开，切换 Agent 不用改触发脚本。需要另一个 Agent 复核时，可以创建跟进事件，带上原执行的摘要和产物引用。
- **执行和通知分别处理失败。** 多个触发到来时统一排队；重复上报可去重，任务失败按配置重试。如果报告已经生成、只有通知失败，就只重试通知。每次尝试、结果和通知状态都能查到。

## 什么时候选 agent-wake

| 你的需求 | 建议 |
| --- | --- |
| 只想让同一个 Agent 每天做一件事，它自带定时就能满足 | 用 Agent 自带定时。 |
| 只需按时间跑一条命令，退出码和日志就够了 | 用 cron 或系统定时器。 |
| 有多种事件要交给 Agent，或需要统一处理任务重试和结果通知 | 用 agent-wake。已有检查或告警脚本可以继续用，触发后由服务负责执行和通知。 |

对 Agent 来说，装好 [Skill](skills/agent-wake/SKILL.md) 后，用户可以直接要求创建、暂停或查询任务。Skill 会优先复用已有服务，用同一套命令管理事件和查询结果。

## 开始使用

先在本机安装并登录你要使用的 Agent CLI，再让 Agent 从仓库安装 Skill：

> 请从 https://github.com/near-notfaraway/agent-wake 只下载 `skills/agent-wake/` 目录，并将这个 Skill 全局安装到当前客户端。

也可以用 `npx skills` 安装，需要 Node.js 22.20+：

```sh
npx skills add https://github.com/near-notfaraway/agent-wake --skill agent-wake -g
```

初始化时，Skill 会从 [GitHub Releases](https://github.com/near-notfaraway/agent-wake/releases/latest) 下载并校验本机对应的预编译程序，无需编译源码。平台要求见[使用指南](docs/usage.md)。

已经安装的用户可以直接说「升级 agent-wake」。Skill 会更新自身和配套程序，并在任务空闲时沿用原配置切换服务。旧版 Skill 没有升级入口时，见[升级说明](docs/usage.md#升级)。

### 跑通第一个任务

依次对 Agent 说下面三句话。示例用 Codex；也可以换成你已安装并登录的 Agent。已有服务时，告诉 Skill 它的数据目录即可。

1. 「用 Codex 初始化 agent-wake 服务，告诉我数据目录。」
2. 「创建一次性的『目录速览』事件：三分钟后用 Codex 总结 `/实际目录` 里的文件，只返回摘要，不修改文件。」把 `/实际目录` 换成已有的绝对路径。
3. 到点后说：「查『目录速览』最近一次执行，告诉我状态和摘要。」

任务到点时请保持服务运行、电脑唤醒。停机或睡眠时错过的日程不会补跑。

## 使用示例

### 变更进入目录后，自动评审并通知

> 创建重复触发的「变更评审」事件：监听 `/实际项目目录/inbox` 中新增或更新的 `.patch` 文件，用 Codex 在 `/实际项目目录` 中结合源码审查变更，将报告写到 `reviews/`，返回摘要和报告路径。单次执行最多 20 分钟，失败后每隔 5 分钟重试，最多额外重试 2 次；完成、重试耗尽、结果不明或需要我处理时，调用 `/实际路径/notify` 通知我。

服务在文件变更稳定后登记执行。多个文件到达时进入共用队列，每次执行都能查到尝试记录、结果和通知状态；通知发送失败只重试通知。通知命令需先按 [通知发送验证](skills/agent-wake/references/event-config.md) 验证成功，再写入事件配置。

## 更多说明

- [使用指南](docs/usage.md)：安装、服务管理、进阶示例与执行排查。
- [事件配置](skills/agent-wake/references/event-config.md)：事件字段、触发规则和通知配置。
- [开发指南](docs/development.md)：源码构建、测试和发布包下载。

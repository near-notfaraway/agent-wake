# 事件配置

创建时必填 `name`、`mode`、`agent`、`instructions`、`work_dir`、`trigger`。`mode` 是 `once` 或 `repeat`；`agent` 是服务已配置的 `trae`、`codex`、`claude` 或 `doubao`。`work_dir` 是已有的绝对目录，`instructions` 写任务目标和预期产物。触发条件成立后服务会执行任务；条件或脚本可能在配置生效后立即检查。

用 JSON 编码器处理含用户文本的值，再从 stdin 提交。下面是命令形状和一次性定时示例；替换工作目录、任务内容、Agent 和时间后再运行：

```sh
"$AW" --data-dir "$DATA_DIR" event create --file - --json <<'JSON'
{
  "name": "整理目录资料",
  "mode": "once",
  "agent": "codex",
  "instructions": "总结本目录的资料，给出摘要和产物路径。",
  "work_dir": "/Users/example/notes",
  "trigger": {"type": "schedule", "at": "2030-12-01T09:00:00+08:00"}
}
JSON
```

| 触发类型 | `trigger` 示例或参数 |
| --- | --- |
| `schedule` | `once` 用 `{"type":"schedule","at":"2030-12-01T09:00:00+08:00"}`；`repeat` 用 `{"type":"schedule","cron":"30 9 * * 1-5","timezone":"Asia/Shanghai"}`（五字段 cron）。 |
| `file` | `{"type":"file","directory":"/Users/example/inbox","glob":"*.txt"}`。先建立基线，再观察目录内匹配的普通文件新增或变化，不递归。 |
| `webhook` | 配置 `type` 和保密的 `token`，服务需启用 `--webhook-port`。调用方用 Bearer token 向 `http://127.0.0.1:<端口>/v1/hooks/<事件ID>` 发 POST。令牌只在创建或轮换时作为输入，不放入命令参数或普通结果摘要。 |
| `condition` | `{"type":"condition","command":"/usr/bin/test","args":["-f","ready.txt"]}`。首次成立或从不成立变为成立时触发，退出码 0 为成立、1 为不成立。 |
| `script` | `{"type":"script","command":"/Users/example/bin/check-ready"}`。退出码 0 且标准输出为空时不触发；有输出时必须是一个合法的触发 JSON 对象。 |

Webhook 和脚本载荷格式为 `{"source_id":"ready-1","context":{"label":"ready"}}`。`source_id` 必填，`context` 可省略；载荷不能指定 Agent 指令或执行命令。条件和脚本使用可信可执行文件的绝对路径，在 `work_dir` 中直接运行；`args` 是独立参数。可设置 `interval_seconds` 和 `timeout_seconds`，默认分别为 300 和 30。

可选字段包括 `attempt_timeout_seconds`（默认 1800）、`retry_count`（额外重试次数，默认 3）、`retry_interval_seconds`（默认 300）、`dedupe_after_finish`（仅 `repeat` 可启用），以及 `notification` 和用于跟进事件的 `parent_execution_id`。通知可用 `{"command":"/Users/example/bin/notify","args":[]}`，可加 `when` 选择状态。配置不接受未知字段或 `null`。

更新用补丁 JSON。`mode`、`dedupe_after_finish` 和 `parent_execution_id` 只能在创建时设置。保持原触发类型时只传变化的字段；更换触发类型时传新类型所需的全部参数。关闭通知用 `{"notification":false}`。下例只调整周期事件的触发时间：

```sh
"$AW" --data-dir "$DATA_DIR" event update "$EVENT_ID" --file - --json <<'JSON'
{"trigger":{"cron":"0 10 * * 1-5","timezone":"Asia/Shanghai"}}
JSON
```

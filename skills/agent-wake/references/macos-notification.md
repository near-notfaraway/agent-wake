# macOS 通知栏配方

适用于“任务完成后在 Mac 上提醒我”“失败时弹个桌面通知”。通过事件的 `notification.command` 调用系统自带的 `/usr/bin/osascript`。仅用于 macOS 上目标桌面用户的图形登录会话；无需额外安装通知工具或打包 App。

1. **按需开启权限。** 先确认目标服务由当前桌面用户运行。新用户需要设置时，用下方命令打开「通知」设置，引导用户在「脚本编辑器」下打开「允许通知」并选择「横幅」。`agent-wake` 只是通知标题。若列表中没有「脚本编辑器」，用 `open -a "Script Editor"` 打开 App，在其中运行 `display notification "通知测试" with title "agent-wake"`，如出现授权提示，请用户点「允许」。如果仍没有条目或权限无法打开，保留草稿。
2. **准备后台命令。** 将下方模板保存到服务用户可读的固定路径，例如 `$HOME/.local/share/agent-wake/notifications/macos.sh`。先确认 `/usr/bin/jq` 可执行；若本机已有的 `jq` 在别处，替换为实际绝对路径。脚本不依赖登录终端的 `PATH`。
3. **后台试发后保存。** 用目标服务的托管环境，或同一用户 `gui/<uid>` 域中的临时 LaunchAgent，运行最终脚本。临时 LaunchAgent 的 `ProgramArguments`、`WorkingDirectory` 要与实际配置一致，通过 `StandardInPath` 传入试发 JSON，结束后卸载并清理。复用已有命令时，核对原验证是否覆盖当前用户、托管环境和命令；有变化时重新试发。获用户确认看到所要求的横幅或通知中心消息后，再保存事件配置并用 `event get` 核对。终端能弹、命令退出码为 0 或 agent-wake 将通知标为 `sent`，都不能单独证明桌面已显示。无法确认时保留原配置。

打开系统通知设置（首次按需执行）：

```sh
/usr/bin/open 'x-apple.systempreferences:com.apple.Notifications-Settings.extension'
```

## 命令模板

标题固定为 `agent-wake`，正文包含状态、执行 ID 和摘要。摘要作为参数传给 AppleScript。

```sh
#!/bin/sh
set -eu

text=$(/usr/bin/jq -er '"状态：\(.status)\n执行：\(.execution_id)\n\(.summary // "")"')
/usr/bin/osascript - "$text" <<'APPLESCRIPT'
on run argv
    display notification (item 1 of argv) with title "agent-wake"
end run
APPLESCRIPT
```

`osascript` 没有通知去重机制。脚本报错会触发 agent-wake 的通知重试；如果系统已收到通知而服务还没保存结果，重试可能再次弹出。遇到命令成功但看不到横幅时，检查「脚本编辑器」通知样式和专注模式，再试发。

## 试发与事件配置

让后台脚本从标准输入读取这类试发数据，不触发正式任务：

```json
{"notification_id":"test-macos-unique-id","event_id":"test-event","execution_id":"test-execution","status":"completed","summary":"agent-wake 桌面通知试发","artifacts":[]}
```

以下示例只在任务完成时通知。按用户要求调整 `when`，未指定时省略该字段，沿用[默认发送时机](event-config.md#通知与跟进)。

```json
{
  "notification": {
    "command": "/bin/sh",
    "args": ["/absolute/path/to/macos.sh"],
    "when": ["completed"]
  }
}
```

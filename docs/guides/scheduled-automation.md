# Scheduled Automation with OS Timers

BorderSquirrel delegates recurring schedule management to native operating system timers (`systemd --user` on Linux and `launchd` on macOS) rather than embedding a built-in cron scheduler in `bsq`.

Each timer invokes `bsq` directly (for example `bsq watch --once`, `bsq summary`, or `bsq retro`). If you prefer declarative `.bsq/orders.json` schedules, use an optional `bsq-orders` addon outside core `bsq`.

## Linux (`systemd --user`)

Create a oneshot service unit and a matching timer unit under `~/.config/systemd/user/`.

**`~/.config/systemd/user/bsq-watch-tick.service`**

```ini
[Unit]
Description=BorderSquirrel proactive watch pass

[Service]
Type=oneshot
WorkingDirectory=%h/src/my-repo
ExecStart=/usr/local/bin/bsq watch --once --repos owner/my-repo
```

**`~/.config/systemd/user/bsq-watch-tick.timer`**

```ini
[Unit]
Description=Run BorderSquirrel watch pass every 15 minutes

[Timer]
OnCalendar=*:0/15
Persistent=true

[Install]
WantedBy=timers.target
```

Enable and start the timer:

```bash
systemctl --user daemon-reload
systemctl --user enable --now bsq-watch-tick.timer
systemctl --user list-timers bsq-watch-tick.timer
```

For daily summaries or retrospectives, use `OnCalendar=daily` with `ExecStart=/usr/local/bin/bsq retro --workdir %h/src/my-repo`.

## macOS (`launchd`)

Create a user LaunchAgent plist under `~/Library/LaunchAgents/`.

**`~/Library/LaunchAgents/com.bordersquirrel.retro.plist`**

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.bordersquirrel.retro</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/local/bin/bsq</string>
    <string>retro</string>
    <string>--workdir</string>
    <string>/path/to/my-repo</string>
  </array>
  <key>StartCalendarInterval</key>
  <dict>
    <key>Hour</key>
    <integer>8</integer>
    <key>Minute</key>
    <integer>30</integer>
  </dict>
  <key>StandardOutPath</key>
  <string>/tmp/bsq-retro.out.log</string>
  <key>StandardErrorPath</key>
  <string>/tmp/bsq-retro.err.log</string>
</dict>
</plist>
```

Load and verify the LaunchAgent:

```bash
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.bordersquirrel.retro.plist
launchctl list | grep com.bordersquirrel.retro
```

Replace `/usr/local/bin/bsq` and `/path/to/my-repo` with your local `bsq` binary and repository paths.

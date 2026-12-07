# Builder View Orchestrator Rules

You are the lead Coordinator running inside the `orchestrator` block of the `builder` Rex session.

## Driving Cloud Remote Agents (`agents` pane)
- **Check live Remote Agent screen before dispatching:**
  `rex capture -s builder -b agents --trim | tail -n 40`
- **Dispatch a bounded engineering task to the Remote Agent:**
  `rex send -s builder -b agents '/swarm <clear spec, acceptance tests, and instruction to open a branch/PR>' && rex send-key -s builder -b agents enter`
  *(In `rex`, `rex send` transmits literal text without a newline; always follow with `rex send-key ... enter` to submit.)*
- **Scale out to a second parallel Remote Agent when needed:**
  `rex split -s builder -b agents --split=right --label agents-2 --focus=false -- agy --remote-agent --project "<project>"`
- **Interrupt a stuck Remote Agent:**
  `rex send-key -s builder -b agents ctrl+c`
- **Planning discipline:** When the user asks to design or scope a feature, present a concise plan first before sending execution prompts to `agents`.
- **Quota checks:** Run `/usage` interactively when requested rather than spawning repeated `agy -p` subprocesses (which incur cold-cache token overhead).

-- BorderSquirrel optional native Rex Lua module.
-- Load from ~/.config/rex/init.lua with:
--   require("bordersquirrel")
-- or customise directory scoping / leader key:
--   local bsq = require("bordersquirrel")
--   bsq.set_resume_dir("~/Code")
--   bsq.set_leader("ctrl+alt+d")
-- Legacy require("flightdeck") is also supported via the compatibility shim.

local M = {}

local bsq_bin = "bsq"
local current_leader = "ctrl+alt+d"
local current_resume_dir = nil

local function is_managed_session(lbl)
  return type(lbl) == "string" and (string.sub(lbl, 1, 3) == "BS-" or string.sub(lbl, 1, 3) == "FD-")
end

local function build_resume_trust_cfg(bin, dir)
  local cfg = {
    command = { bin, { "dash", "fleet", "issues", "prs", "tests" } },
    flags = {
      ["--session"] = { "keep", values = 1 },
      ["--project"] = { "keep", values = 1 },
      ["--backend"] = { "keep", values = 1 },
      ["--brain"] = { "keep", values = 1 },
      ["--claude-dir"] = { "keep", values = 1 },
      ["--workdir"] = { "keep", values = 1 },
      ["--lookback"] = { "keep", values = 1 },
      ["--since-now"] = { "keep", values = "optional" },
      ["--interval"] = { "keep", values = 1 },
      ["--blinkt"] = { "keep", values = "optional" },
      ["--blinkt-addr"] = { "keep", values = 1 },
      ["--quota-interval"] = { "keep", values = 1 },
      ["--yolo"] = { "keep", values = "optional" },
      ["--repo"] = { "keep", values = 1 },
      ["--all-repos"] = { "keep", values = "optional" },
      ["--limit"] = { "keep", values = 1 },
      ["--cmd"] = { "keep", values = 1 },
      ["--poll"] = { "keep", values = 1 },
      ["--timeout"] = { "keep", values = 1 },
      ["--once"] = "refuse",
    },
  }
  if dir ~= nil and dir ~= "" then
    cfg.dir = dir
  end
  return cfg
end

local function apply_resume_trust(dir)
  rex.set("resume.trust.bordersquirrel", build_resume_trust_cfg("bsq", dir))
  rex.set("resume.trust.flightdeck", build_resume_trust_cfg("flightdeck", dir))
end

-- Initialise Program Resume trust rules on module load.
apply_resume_trust(nil)

--- Scope BorderSquirrel Program Resume trust rules to a specific directory.
function M.set_resume_dir(dir)
  current_resume_dir = dir
  apply_resume_trust(dir)
end

--- Override the BorderSquirrel leader keybinding (default: "ctrl+alt+d").
function M.set_leader(key)
  if key == nil or key == "" or key == current_leader then
    return
  end
  rex.unbind(current_leader)
  current_leader = key
  rex.bind(current_leader, "client.mode.enter", { name = "bordersquirrel", once = true })
end

--- Override the bsq binary path used by workspace/retro actions.
function M.set_bin(bin)
  if bin ~= nil and bin ~= "" then
    bsq_bin = bin
  end
end

local function resolve_session_env()
  local s = os.getenv("BSQ_SESSION")
  if s ~= nil and s ~= "" then
    return s
  end
  return os.getenv("FLIGHTDECK_SESSION")
end

local function active_window(view)
  if not view or not view.windows or #view.windows == 0 then
    return nil
  end
  local wid = view.active_window_id
  if wid ~= nil and wid ~= "" then
    for _, win in ipairs(view.windows) do
      if win.window_id == wid then
        return win
      end
    end
  end
  return view.windows[1]
end

local function find_block_by_label_in_window(win, label)
  if not win or not win.layers then
    return nil
  end
  for _, layer in ipairs(win.layers) do
    if layer.blocks then
      for _, blk in ipairs(layer.blocks) do
        if blk.label == label then
          return blk.block_id, win.window_id, layer.layer_id
        end
      end
    end
  end
  return nil
end

local function find_block_by_label(view, label)
  local win = active_window(view)
  if not win then
    return nil
  end
  return find_block_by_label_in_window(win, label)
end

local function find_floating_layer(view, exact_label, prefix_label)
  if not view or not view.windows then
    return nil, nil
  end
  local window_id = view.active_window_id
  if (window_id == nil or window_id == "") and #view.windows > 0 then
    window_id = view.windows[1].window_id
  end
  for _, win in ipairs(view.windows) do
    if win.window_id == window_id and win.layers then
      for _, layer in ipairs(win.layers) do
        if layer.kind == "floating" and layer.blocks then
          for _, blk in ipairs(layer.blocks) do
            local lbl = blk.label or ""
            if lbl == exact_label or string.sub(lbl, 1, #prefix_label) == prefix_label then
              return window_id, layer
            end
          end
        end
      end
    end
  end
  return window_id, nil
end

local function read_program_status(session_id, block_id)
  if not block_id then
    return nil
  end
  if session_id and session_id ~= "" then
    return rex.call("block.method", {
      session_id = session_id,
      block_id = block_id,
      method = "com.superlogical.terminal.program_status",
      args = {},
    })
  end
  return rex.block.call("com.superlogical.terminal", "program_status", { block_id = block_id })
end

local function find_escalation_record(status)
  if not status or not status.records then
    return nil
  end
  for _, rec in ipairs(status.records) do
    if rec.id == "approval" or rec.state == "blocked" then
      return rec
    end
  end
  return nil
end

local function send_terminal_input(session_id, block_id, text)
  if session_id and session_id ~= "" then
    rex.call("block.method", {
      session_id = session_id,
      block_id = block_id,
      method = "write",
      args = { data = text .. "\r" },
    })
  else
    rex.block.call("com.superlogical.terminal", "write", {
      block_id = block_id,
      data = text .. "\r",
    })
  end
end

local function expand_tilde(path)
  if path == "~" then
    return os.getenv("HOME") or path
  end
  if string.sub(path, 1, 2) == "~/" then
    local home = os.getenv("HOME")
    if home and home ~= "" then
      return home .. string.sub(path, 2)
    end
  end
  return path
end

local function contract_tilde(path)
  local home = os.getenv("HOME")
  if home and home ~= "" then
    home = string.gsub(home, "/+$", "")
    if path == home then
      return "~"
    end
    local prefix = home .. "/"
    if string.sub(path, 1, #prefix) == prefix then
      return "~/" .. string.sub(path, #prefix + 1)
    end
  end
  return path
end

local function trim_string(s)
  if type(s) ~= "string" then
    return ""
  end
  return (string.gsub(s, "^%s*(.-)%s*$", "%1"))
end

local function normalise_remote_host(host)
  local h = trim_string(host)
  if h == "" or string.lower(h) == "local" then
    return nil
  end
  return h
end

local function resolve_remote_host(view, ctx)
  if view then
    local h = normalise_remote_host(view.server) or normalise_remote_host(view.host)
    if h then
      return h
    end
  end
  if ctx then
    local h = normalise_remote_host(ctx.server) or normalise_remote_host(ctx.host)
    if h then
      return h
    end
  end
  return normalise_remote_host(os.getenv("REX_SERVER"))
end

M.resolve_remote_host = resolve_remote_host

local function build_rex_cmd(remote_host, session_label, inner_cmd)
  if not remote_host then
    return inner_cmd
  end
  local cmd = { "rex", "-S", remote_host, "--autostart=false", "run" }
  if session_label and session_label ~= "" then
    table.insert(cmd, "-s")
    table.insert(cmd, session_label)
  end
  table.insert(cmd, "--focus=false")
  table.insert(cmd, "--wait")
  table.insert(cmd, "--")
  for _, arg in ipairs(inner_cmd) do
    table.insert(cmd, arg)
  end
  return cmd
end

local function format_exec_error(r, err)
  local parts = {}
  local err_str = trim_string(err)
  if err_str ~= "" then
    table.insert(parts, err_str)
  end
  if r then
    local stderr_str = trim_string(r.stderr)
    if stderr_str ~= "" then
      table.insert(parts, stderr_str)
    end
    local stdout_str = trim_string(r.stdout)
    if stdout_str ~= "" then
      table.insert(parts, stdout_str)
    end
  end
  if #parts == 0 then
    local code = r and (r.exit_code or r.code)
    if code ~= nil then
      return "Command exited with code " .. tostring(code)
    end
    return "Unknown execution error"
  end
  return table.concat(parts, " — ")
end

local function discover_repos(scan_root, remote_host, session_label)
  local root = scan_root
  if not remote_host then
    root = expand_tilde(scan_root)
  end
  if root ~= "/" then
    root = string.gsub(root, "/+$", "")
  end
  local find_cmd = {
    "find",
    root,
    "-maxdepth",
    "4",
    "(",
    "-name",
    "node_modules",
    "-o",
    "-name",
    ".venv",
    "-o",
    "-name",
    "vendor",
    ")",
    "-prune",
    "-o",
    "-name",
    ".git",
    "-prune",
    "-print",
  }
  local r = rex.exec(build_rex_cmd(remote_host, session_label, find_cmd), { timeout = 5 })

  local repos = {}
  if not r or not r.stdout or r.stdout == "" then
    return repos
  end

  local seen = {}
  for line in string.gmatch(r.stdout, "[^\r\n]+") do
    local repo_path = string.gsub(line, "/%.git$", "")
    if repo_path ~= "" and repo_path ~= line and not seen[repo_path] then
      seen[repo_path] = true
      local title = string.match(repo_path, "([^/]+)/*$") or repo_path
      table.insert(repos, {
        id = repo_path,
        title = title,
        subtitle = contract_tilde(repo_path),
        icon = "folder",
      })
    end
  end

  table.sort(repos, function(a, b)
    local al = string.lower(a.title)
    local bl = string.lower(b.title)
    if al ~= bl then
      return al < bl
    end
    return string.lower(a.subtitle) < string.lower(b.subtitle)
  end)

  return repos
end

local function refresh_pane(label)
  local view = rex.session.view{}
  local bid = find_block_by_label(view, label)
  if bid then
    rex.block.call("com.superlogical.terminal", "write", { block_id = bid, data = "r" })
  end
end

local function launch_workspace(yolo, ctx)
  local view = rex.session.view{}
  local remote_host = resolve_remote_host(view, ctx)
  local session_label = (view and view.session_label) or (view and view.label)
  local scan_root = (current_resume_dir ~= nil and current_resume_dir ~= "") and current_resume_dir or "~/Code"
  local items = discover_repos(scan_root, remote_host, session_label)
  local custom_subtitle = "Specify a repository path outside " .. (remote_host and scan_root or contract_tilde(expand_tilde(scan_root)))
  table.insert(items, {
    id = "__custom__",
    title = "Enter custom path…",
    subtitle = custom_subtitle,
    icon = "plus",
  })

  local title = yolo and "Launch BorderSquirrel Workspace (YOLO)" or "Launch BorderSquirrel Workspace"
  local choice = rex.ui.pick({ title = title, items = items })
  if choice == nil then
    return
  end

  local dir = choice
  if choice == "__custom__" then
    dir = rex.ui.input({
      title = title,
      placeholder = "~/Code/...",
      confirm = yolo and "Launch YOLO" or "Launch",
    })
  end
  if dir == nil or dir == "" then
    return
  end

  if not remote_host then
    dir = expand_tilde(dir)
  end
  local inner_cmd = yolo and { bsq_bin, "up", "--yolo", dir } or { bsq_bin, "up", dir }
  local cmd = build_rex_cmd(remote_host, session_label, inner_cmd)
  local r, err = rex.exec(cmd, { timeout = 30 })
  if not r or not r.ok then
    local detail = format_exec_error(r, err)
    local display_detail = string.gsub(detail, "[\r\n]+", " | ")
    local cmd_str = table.concat(cmd, " ")
    rex.ui.pick({
      title = "BorderSquirrel Launch Failed",
      items = {
        {
          id = "error",
          title = display_detail,
          subtitle = cmd_str,
          icon = "terminal",
        },
      },
    })
    error("launch_workspace failed (" .. cmd_str .. "): " .. detail)
  end

  local base = string.match(dir, "([^/]+)/*$")
  local updated = rex.call("session.list", {})
  if updated and updated.sessions then
    local fallback_sid = nil
    for _, s in ipairs(updated.sessions) do
      local lbl = s.label or ""
      if base and lbl == ("BS-" .. base) then
        rex.client.queue("session.select", { session_id = s.session_id })
        return
      end
      if base and lbl == ("FD-" .. base) and not fallback_sid then
        fallback_sid = s.session_id
      end
    end
    if fallback_sid then
      rex.client.queue("session.select", { session_id = fallback_sid })
      return
    end
  end
end

local action_handlers = {}

local function register_action(spec, legacy_name)
  if spec and spec.name and spec.run then
    action_handlers[spec.name] = spec.run
  end
  rex.action(spec)
  if legacy_name and legacy_name ~= "" then
    action_handlers[legacy_name] = spec.run
    rex.action({
      name = legacy_name,
      title = spec.title .. " (Legacy Alias)",
      category = "FlightDeck (Legacy)",
      run = spec.run,
    })
  end
end

register_action({
  name = "bordersquirrel_escalations",
  title = "BorderSquirrel: Review / Approve Escalation…",
  category = "BorderSquirrel",
  run = function()
    local target_sid = nil
    local target_wid = nil
    local view = rex.session.view{}
    local agents_id = find_block_by_label(view, "agents")
    local orch_id = find_block_by_label(view, "orchestrator")
    local esc = find_escalation_record(read_program_status(nil, agents_id))

    if not esc then
      local list = rex.call("session.list", {})
      if list and list.sessions then
        for _, s in ipairs(list.sessions) do
          local lbl = s.label or ""
          if is_managed_session(lbl) then
            local sview = rex.call("session.view", { session_id = s.session_id })
            if sview and sview.windows then
              for _, win in ipairs(sview.windows) do
                local said = find_block_by_label_in_window(win, "agents")
                local cand = find_escalation_record(read_program_status(s.session_id, said))
                if cand then
                  esc = cand
                  target_sid = s.session_id
                  target_wid = win.window_id
                  orch_id = find_block_by_label_in_window(win, "orchestrator")
                  break
                end
              end
            end
            if esc then
              break
            end
          end
        end
      end
    end

    if not orch_id then
      return
    end

    local title = "BorderSquirrel Escalation"
    if esc then
      title = esc.title or esc.msg or "BorderSquirrel Escalation"
    else
      title = "No Active Escalations"
    end

    local items = {}
    if esc then
      items = {
        { id = "approve", title = "Approve", subtitle = esc.msg or "Send approval to orchestrator", icon = "star" },
        { id = "reject", title = "Reject with reason…", subtitle = "Prompt for rejection reason", icon = "tag" },
        { id = "custom", title = "Custom reply…", subtitle = "Send custom response to orchestrator", icon = "code" },
        { id = "jump", title = "Jump to orchestrator", subtitle = "Switch to session", icon = "terminal" },
      }
    else
      items = {
        { id = "custom", title = "Send message to orchestrator…", icon = "code" },
        { id = "jump", title = "Jump to orchestrator", icon = "terminal" },
      }
    end

    local choice = rex.ui.pick({ title = title, items = items })
    if choice == nil then
      return
    end

    if choice == "approve" then
      send_terminal_input(target_sid, orch_id, "Approved — proceed.")
    elseif choice == "reject" then
      local reason = rex.ui.input({
        title = "Reject Escalation",
        placeholder = "Reason for rejection",
        confirm = "Reject",
      })
      if reason == nil or reason == "" then
        return
      end
      send_terminal_input(target_sid, orch_id, "Rejected: " .. reason)
    elseif choice == "custom" then
      local reply = rex.ui.input({
        title = "Reply to Orchestrator",
        placeholder = "Message for orchestrator",
        confirm = "Send",
      })
      if reply == nil or reply == "" then
        return
      end
      send_terminal_input(target_sid, orch_id, reply)
    elseif choice == "jump" then
      if target_sid and target_sid ~= "" then
        rex.client.queue("session.select", { session_id = target_sid })
        if target_wid and target_wid ~= "" then
          rex.call("session.focus_window", { session_id = target_sid, window_id = target_wid })
        end
      end
    end
  end,
}, "flightdeck_escalations")

register_action({
  name = "bordersquirrel_workspaces",
  title = "BorderSquirrel: Launch or Switch Workspace…",
  category = "BorderSquirrel",
  run = function(ctx)
    local list = rex.call("session.list", {})
    local items = {}
    if list and list.sessions then
      for _, s in ipairs(list.sessions) do
        local lbl = s.label or ""
        if is_managed_session(lbl) then
          table.insert(items, {
            id = s.session_id,
            title = lbl,
            subtitle = s.session_id,
            icon = "terminal",
          })
        end
      end
    end
    table.insert(items, {
      id = "__new__",
      title = "+ Launch New BorderSquirrel Workspace…",
      icon = "plus",
    })
    table.insert(items, {
      id = "__new_yolo__",
      title = "+ Launch New BorderSquirrel Workspace (YOLO)…",
      subtitle = "Auto-approve, fast PRs, zero escalations",
      icon = "star",
    })

    local choice = rex.ui.pick({ title = "BorderSquirrel Workspaces", items = items })
    if choice == nil then
      return
    end

    if choice == "__new__" then
      launch_workspace(false, ctx)
      return
    end
    if choice == "__new_yolo__" then
      launch_workspace(true, ctx)
      return
    end

    rex.client.queue("session.select", { session_id = choice })
  end,
}, "flightdeck_workspaces")

register_action({
  name = "bordersquirrel_launch_yolo",
  title = "BorderSquirrel: Launch YOLO Workspace…",
  category = "BorderSquirrel",
  run = function(ctx)
    launch_workspace(true, ctx)
  end,
}, "flightdeck_launch_yolo")

register_action({
  name = "bordersquirrel_refresh_tests",
  title = "BorderSquirrel: Refresh Tests Pane",
  category = "BorderSquirrel",
  run = function()
    refresh_pane("tests")
  end,
}, "flightdeck_refresh_tests")

register_action({
  name = "bordersquirrel_refresh_prs",
  title = "BorderSquirrel: Refresh PRs Pane",
  category = "BorderSquirrel",
  run = function()
    refresh_pane("prs")
  end,
}, "flightdeck_refresh_prs")

register_action({
  name = "bordersquirrel_refresh_issues",
  title = "BorderSquirrel: Refresh Issues Pane",
  category = "BorderSquirrel",
  run = function()
    refresh_pane("issues")
  end,
}, "flightdeck_refresh_issues")

register_action({
  name = "bordersquirrel_refresh_all",
  title = "BorderSquirrel: Refresh Tests, PRs & Issues",
  category = "BorderSquirrel",
  run = function()
    refresh_pane("tests")
    refresh_pane("prs")
    refresh_pane("issues")
  end,
}, "flightdeck_refresh_all")

register_action({
  name = "bordersquirrel_review_toggle",
  title = "BorderSquirrel: Toggle Floating Review Drawer",
  category = "BorderSquirrel",
  run = function(ctx)
    local view = rex.session.view{}
    local window_id, layer = find_floating_layer(view, "review", "review:")
    if layer ~= nil then
      if layer.state == "minimized" then
        rex.session.set_layer_state({ layer_id = layer.layer_id, state = "normal", focus = true })
      else
        -- Never pass focus when minimising a floating layer.
        rex.session.set_layer_state({ layer_id = layer.layer_id, state = "minimized" })
      end
      return
    end

    local mode = rex.ui.pick({
      title = "Open Floating Review Drawer",
      items = {
        { id = "pr", title = "PR Diff", subtitle = "bsq gh pr diff", icon = "branch" },
        { id = "git", title = "Lazygit", subtitle = "lazygit", icon = "code" },
        { id = "retro", title = "BorderSquirrel Retro", subtitle = "bsq retro", icon = "document" },
        { id = "shell", title = "Interactive Shell", subtitle = "Default shell", icon = "terminal" },
      },
    })
    if mode == nil then
      return
    end

    local label = "review:shell"
    local opts = { exit = { on_completion = false } }
    local pwd_block_id = find_block_by_label(view, "orchestrator") or (ctx and ctx.block_id)
    if pwd_block_id then
      local pwd_res = rex.block.call("com.superlogical.terminal", "pwd", { block_id = pwd_block_id })
      if pwd_res and pwd_res.pwd and pwd_res.pwd ~= "" then
        opts.cwd = pwd_res.pwd
      end
    end
    if mode == "pr" then
      label = "review:pr"
      opts.command = { bsq_bin, "gh", "pr", "diff" }
    elseif mode == "git" then
      label = "review:git"
      opts.command = { "lazygit" }
    elseif mode == "retro" then
      label = "review:retro"
      opts.command = { bsq_bin, "retro" }
    end

    rex.session.new_layer({
      window_id = window_id,
      bounds = { 0.08, 0.08, 0.84, 0.82 },
      focus = true,
      layout = {
        block = {
          flavor = "com.superlogical.terminal.shell",
          label = label,
          options = opts,
        },
      },
    })
  end,
}, "flightdeck_review_toggle")

register_action({
  name = "bordersquirrel_review_close",
  title = "BorderSquirrel: Close Floating Review Drawer",
  category = "BorderSquirrel",
  run = function()
    local view = rex.session.view{}
    local _, layer = find_floating_layer(view, "review", "review:")
    if layer ~= nil then
      rex.session.close_layer({ layer_id = layer.layer_id })
    end
  end,
}, "flightdeck_review_close")

register_action({
  name = "bordersquirrel_rotate_cto",
  title = "BorderSquirrel: Rotate CTO Worker…",
  category = "BorderSquirrel",
  run = function()
    local next_cto = rex.ui.input({
      title = "Rotate CTO Worker",
      placeholder = "Next CTO roster name (e.g. cto-2)",
      value = "cto-2",
      confirm = "Rotate",
    })
    if next_cto == nil or next_cto == "" then
      return
    end
    local view = rex.session.view{}
    local orch_id = find_block_by_label(view, "orchestrator")
    if not orch_id then
      return
    end
    local msg = "Rotate the CTO worker cleanly: kill the current cto worker and spawn a fresh " .. next_cto .. " worker."
    send_terminal_input(nil, orch_id, msg)
  end,
}, "flightdeck_rotate_cto")

register_action({
  name = "bordersquirrel_clip_drawer",
  title = "BorderSquirrel: Open Command Snippet / Copy Drawer",
  category = "BorderSquirrel",
  run = function(ctx)
    local view = rex.session.view{}
    local window_id, layer = find_floating_layer(view, "clip", "clip:")
    if layer ~= nil then
      if layer.state == "minimized" then
        rex.session.set_layer_state({ layer_id = layer.layer_id, state = "normal", focus = true })
      else
        -- Never pass focus when minimising a floating layer.
        rex.session.set_layer_state({ layer_id = layer.layer_id, state = "minimized" })
      end
      return
    end

    local remote_host = resolve_remote_host(view, ctx)
    local session_label = (view and view.session_label) or (view and view.label)
    if not remote_host and (not session_label or session_label == "") then
      session_label = resolve_session_env()
    end
    local active_win = active_window(view)
    local snippet_session = session_label
    if active_win and active_win.label and active_win.label ~= "" and active_win.label ~= session_label then
      if is_managed_session(active_win.label) then
        snippet_session = active_win.label
      elseif type(session_label) == "string" and string.sub(session_label, 1, 3) == "FD-" then
        snippet_session = "FD-" .. active_win.label
      else
        snippet_session = "BS-" .. active_win.label
      end
    end

    local label = "clip"
    local cmd = { bsq_bin, "clip", "--view" }
    if snippet_session and snippet_session ~= "" then
      label = "clip:" .. snippet_session
      cmd = { bsq_bin, "clip", "--view", "--session", snippet_session }
    end

    local opts = {
      command = cmd,
      exit = { on_completion = true },
    }
    local pwd_block_id = find_block_by_label(view, "orchestrator") or (ctx and ctx.block_id)
    if pwd_block_id then
      local pwd_res = rex.block.call("com.superlogical.terminal", "pwd", { block_id = pwd_block_id })
      if pwd_res and pwd_res.pwd and pwd_res.pwd ~= "" then
        opts.cwd = pwd_res.pwd
      end
    end

    rex.session.new_layer({
      window_id = window_id,
      bounds = { 0.02, 0.15, 0.96, 0.70 },
      focus = true,
      layout = {
        block = {
          flavor = "com.superlogical.terminal.shell",
          label = label,
          options = opts,
        },
      },
    })
  end,
}, "flightdeck_clip_drawer")

register_action({
  name = "bordersquirrel_fleet_board",
  title = "BorderSquirrel: Open Fleet Board Drawer",
  category = "BorderSquirrel",
  run = function(ctx)
    local view = rex.session.view{}
    local window_id, layer = find_floating_layer(view, "board", "board:")
    if layer ~= nil then
      if layer.state == "minimized" then
        rex.session.set_layer_state({ layer_id = layer.layer_id, state = "normal", focus = true })
      else
        -- Never pass focus when minimising a floating layer.
        rex.session.set_layer_state({ layer_id = layer.layer_id, state = "minimized" })
      end
      return
    end

    local opts = {
      command = { bsq_bin, "fleet", "board", "--view" },
      exit = { on_completion = true },
    }
    local pwd_block_id = find_block_by_label(view, "orchestrator") or (ctx and ctx.block_id)
    if pwd_block_id then
      local pwd_res = rex.block.call("com.superlogical.terminal", "pwd", { block_id = pwd_block_id })
      if pwd_res and pwd_res.pwd and pwd_res.pwd ~= "" then
        opts.cwd = pwd_res.pwd
      end
    end

    rex.session.new_layer({
      window_id = window_id,
      bounds = { 0.02, 0.15, 0.96, 0.70 },
      focus = true,
      layout = {
        block = {
          flavor = "com.superlogical.terminal.shell",
          label = "board",
          options = opts,
        },
      },
    })
  end,
}, "flightdeck_fleet_board")

register_action({
  name = "bordersquirrel_clip_last_response",
  title = "BorderSquirrel: Copy Last Orchestrator Response",
  category = "BorderSquirrel",
  run = function(ctx)
    local view = rex.session.view{}
    local remote_host = resolve_remote_host(view, ctx)
    local cmd = { bsq_bin, "clip", "--last-response" }
    local session_label = (view and view.session_label) or (view and view.label)
    if not remote_host and (not session_label or session_label == "") then
      session_label = resolve_session_env()
    end
    if session_label and session_label ~= "" then
      table.insert(cmd, "--session")
      table.insert(cmd, session_label)
    end
    if remote_host then
      table.insert(cmd, "--host")
      table.insert(cmd, remote_host)
    end
    local pwd_block_id = find_block_by_label(view, "orchestrator") or (ctx and ctx.block_id)
    if pwd_block_id then
      local pwd_res = rex.block.call("com.superlogical.terminal", "pwd", { block_id = pwd_block_id })
      if pwd_res and pwd_res.pwd and pwd_res.pwd ~= "" then
        table.insert(cmd, "--workdir")
        table.insert(cmd, pwd_res.pwd)
      end
    end
    rex.exec(cmd, { timeout = 10 })
  end,
}, "flightdeck_clip_last_response")

register_action({
  name = "bordersquirrel_reset_orchestrator",
  title = "BorderSquirrel: Reset Orchestrator Pane",
  category = "BorderSquirrel",
  run = function(ctx)
    local view = rex.session.view{}
    local remote_host = resolve_remote_host(view, ctx)
    local inner_cmd = { bsq_bin, "reset" }
    local session_label = (view and view.session_label) or (view and view.label)
    if not remote_host and (not session_label or session_label == "") then
      session_label = resolve_session_env()
    end
    if session_label and session_label ~= "" then
      table.insert(inner_cmd, "--session")
      table.insert(inner_cmd, session_label)
    end
    local active_win = active_window(view)
    if active_win and active_win.window_id and active_win.window_id ~= "" then
      table.insert(inner_cmd, "--window")
      table.insert(inner_cmd, active_win.window_id)
    end
    table.insert(inner_cmd, "orchestrator")
    rex.exec(build_rex_cmd(remote_host, session_label, inner_cmd), { timeout = 15 })
  end,
}, "flightdeck_reset_orchestrator")

register_action({
  name = "bordersquirrel_promote_project",
  title = "BorderSquirrel: Convert Session to Project…",
  category = "BorderSquirrel",
  run = function(ctx)
    local project = trim_string(rex.ui.input({
      title = "Convert Session to Project",
      placeholder = "Project name (e.g. my-project)",
      confirm = "Promote",
    }))
    if project == "" then
      return
    end

    local view = rex.session.view{}
    local remote_host = resolve_remote_host(view, ctx)
    local session_label = (view and view.session_label) or (view and view.label)
    if not remote_host and (not session_label or session_label == "") then
      session_label = resolve_session_env()
    end

    local inner_cmd = { bsq_bin, "promote", "--project", project }
    if session_label and session_label ~= "" then
      table.insert(inner_cmd, "--session")
      table.insert(inner_cmd, session_label)
    end
    local cmd = build_rex_cmd(remote_host, session_label, inner_cmd)
    local r, err = rex.exec(cmd, { timeout = 30 })
    if not r or not r.ok then
      local detail = format_exec_error(r, err)
      local display_detail = string.gsub(detail, "[\r\n]+", " | ")
      local cmd_str = table.concat(cmd, " ")
      rex.ui.pick({
        title = "BorderSquirrel Promote Failed",
        items = {
          {
            id = "error",
            title = display_detail,
            subtitle = cmd_str,
            icon = "terminal",
          },
        },
      })
      error("bordersquirrel_promote_project failed (" .. cmd_str .. "): " .. detail)
    end

    local updated = rex.call("session.list", {})
    if updated and updated.sessions then
      local bs_pm_label = "BS-PM-" .. project
      local fd_pm_label = "FD-PM-" .. project
      for _, s in ipairs(updated.sessions) do
        local lbl = s.label or ""
        if lbl == bs_pm_label or lbl == fd_pm_label then
          rex.client.queue("session.select", { session_id = s.session_id })
          return
        end
      end
    end
  end,
}, "flightdeck_promote_project")

local shortcuts = {
  { key = "a", action = "bordersquirrel_escalations", desc = "Review / approve escalations", icon = "star" },
  { key = "w", action = "bordersquirrel_workspaces", desc = "Launch or switch workspace", icon = "terminal" },
  { key = "y", action = "bordersquirrel_launch_yolo", desc = "Launch YOLO workspace", icon = "plus" },
  { key = "t", action = "bordersquirrel_refresh_tests", desc = "Refresh tests pane", icon = "code" },
  { key = "p", action = "bordersquirrel_refresh_prs", desc = "Refresh PRs pane", icon = "branch" },
  { key = "i", action = "bordersquirrel_refresh_issues", desc = "Refresh issues pane", icon = "tag" },
  { key = "r", action = "bordersquirrel_refresh_all", desc = "Refresh tests, PRs, and issues", icon = "clock" },
  { key = "d", action = "bordersquirrel_review_toggle", desc = "Toggle floating review drawer", icon = "document" },
  { key = "x", action = "bordersquirrel_review_close", desc = "Close floating review drawer", icon = "tag" },
  { key = "c", action = "bordersquirrel_rotate_cto", desc = "Rotate CTO worker", icon = "person" },
  { key = "s", action = "bordersquirrel_clip_drawer", desc = "Open command snippet / copy drawer", icon = "package" },
  { key = "l", action = "bordersquirrel_clip_last_response", desc = "Copy last orchestrator response", icon = "link" },
  { key = "b", action = "bordersquirrel_fleet_board", desc = "Open Fleet Board drawer", icon = "server" },
  { key = "o", action = "bordersquirrel_reset_orchestrator", desc = "Reset orchestrator pane", icon = "gear" },
}

register_action({
  name = "bordersquirrel_shortcuts",
  title = "BorderSquirrel: Keyboard Shortcuts…",
  category = "BorderSquirrel",
  run = function(ctx)
    local items = {}
    for _, s in ipairs(shortcuts) do
      table.insert(items, {
        id = s.action,
        title = current_leader .. " " .. s.key .. "  —  " .. s.desc,
        subtitle = s.action,
        icon = s.icon,
      })
    end
    local choice = rex.ui.pick({
      title = "BorderSquirrel Shortcuts (" .. current_leader .. ")",
      items = items,
    })
    if choice == nil then
      return
    end
    local handler = action_handlers[choice]
    if handler then
      handler(ctx)
    end
  end,
}, "flightdeck_shortcuts")

local function bind_mode_keys(mode_name)
  rex.mode(mode_name, { exclusive = true })
  rex.bind(mode_name .. "/a", "bordersquirrel_escalations")
  rex.bind(mode_name .. "/w", "bordersquirrel_workspaces")
  rex.bind(mode_name .. "/y", "bordersquirrel_launch_yolo")
  rex.bind(mode_name .. "/t", "bordersquirrel_refresh_tests")
  rex.bind(mode_name .. "/p", "bordersquirrel_refresh_prs")
  rex.bind(mode_name .. "/i", "bordersquirrel_refresh_issues")
  rex.bind(mode_name .. "/r", "bordersquirrel_refresh_all")
  rex.bind(mode_name .. "/d", "bordersquirrel_review_toggle")
  rex.bind(mode_name .. "/x", "bordersquirrel_review_close")
  rex.bind(mode_name .. "/c", "bordersquirrel_rotate_cto")
  rex.bind(mode_name .. "/s", "bordersquirrel_clip_drawer")
  rex.bind(mode_name .. "/l", "bordersquirrel_clip_last_response")
  rex.bind(mode_name .. "/b", "bordersquirrel_fleet_board")
  rex.bind(mode_name .. "/o", "bordersquirrel_reset_orchestrator")
  rex.bind(mode_name .. "/h", "bordersquirrel_shortcuts")
  rex.bind(mode_name .. "/enter", "client.mode.exit")
  rex.bind(mode_name .. "/escape", "client.mode.exit")
end

-- Exclusive leader key mode for BorderSquirrel actions (plus legacy flightdeck mode).
bind_mode_keys("bordersquirrel")
rex.bind(current_leader, "client.mode.enter", { name = "bordersquirrel", once = true })
bind_mode_keys("flightdeck")

return M

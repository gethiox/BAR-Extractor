-- barex replay video capture (LuaUI widget). barex prepends the config:
--   BAREXV = {
--     dir = "screenshots/barex_x",  -- output folder (inside the write dir)
--     from = 36900, to = 37050,     -- game frames to capture (inclusive)
--     steps = 2,                    -- images per game frame (2 = 60 fps)
--     warm = 90,                    -- frames simulated (not saved) before 'from'
--     preset = "ultra",             -- BAR graphics preset to apply (nil: keep)
--     commands = false,             -- draw command lines, clicks and player cursors
--     cam = { mode = "path", f0 = 36900, step = 0.5, keys = { {px,py,pz,dx,dy,dz,fov}, ... } }
--         | { mode = "player", player = 3, delay = 10 }
--         | nil (keep the default spectator camera)
--   }
function widget:GetInfo()
  return { name = "barex video", desc = "frame-locked replay capture for barex", layer = 2000000, enabled = true, handler = true }
end

local cfg = BAREXV
local spGetGameFrame = Spring.GetGameFrame
local spSendCommands = Spring.SendCommands
local spSetCameraState = Spring.SetCameraState
local glSaveImage = gl.SaveImage

local state = "init"
local expect = -1   -- game frame we wait for
local sub = 0       -- sub-frame index (0 .. steps-1)
local outIndex = 0
local initFrame
local log = function(s) Spring.Echo("BAREXV: " .. s) end
local losOff

local ultra = {
  bloomdeferred = true, bloomdeferred_quality = 3, ssao = true, ssao_quality = 3,
  mapedgeextension = true, lighteffects = true, lighteffects_additionalflashes = true,
  lighteffects_screenspaceshadows = 4, lighteffects_nanoparticlelights = true,
  distortioneffects = true, particles = 60000, decalsgl4 = true, decals = true,
  shadowslider = 6, grass = true, cusgl4 = true, water = 2, advmapshading = true,
}

local function applyPreset()
  if not cfg.preset and not cfg.options then return end
  local opts = WG.options
  if not (opts and opts.applyOptionValue) then
    log("options API missing, keeping current graphics settings")
    return
  end
  if cfg.preset then
    local values = ultra
    local ok, presets = pcall(VFS.Include, "luaui/Include/options/presets.lua")
    if ok and type(presets) == "table" and type(presets[cfg.preset]) == "table" then
      values = presets[cfg.preset]
    end
    local n = 0
    for id, v in pairs(values) do
      if pcall(opts.applyOptionValue, id, v) then n = n + 1 end
    end
    log("applied " .. n .. " '" .. cfg.preset .. "' graphics options")
  end
  for id, v in pairs(cfg.options or {}) do
    local ok, err = pcall(opts.applyOptionValue, id, v)
    log(ok and ("option " .. id .. " = " .. tostring(v)) or ("option " .. id .. " failed: " .. tostring(err)))
  end
end

-- ---------------------------------------------------------------- camera

local camPath = cfg.cam and cfg.cam.mode == "path" and cfg.cam or nil
local camPlayer = cfg.cam and cfg.cam.mode == "player" and cfg.cam or nil
local bcast = {} -- {frame, state} received from the followed player

local function lerp(a, b, t) return a + (b - a) * t end

local function pathCamera(t)
  -- t: game time in frames (fractional)
  local keys = camPath.keys
  local i = (t - camPath.f0) / camPath.step + 1
  local i0 = math.max(1, math.min(#keys, math.floor(i)))
  local i1 = math.min(#keys, i0 + 1)
  local u = math.max(0, math.min(1, i - i0))
  local a, b = keys[i0], keys[i1]
  local px, py, pz = lerp(a[1], b[1], u), lerp(a[2], b[2], u), lerp(a[3], b[3], u)
  local dx, dy, dz = lerp(a[4], b[4], u), lerp(a[5], b[5], u), lerp(a[6], b[6], u)
  local l = math.sqrt(dx * dx + dy * dy + dz * dz)
  dx, dy, dz = dx / l, dy / l, dz / l
  local rx = math.acos(math.max(-1, math.min(1, dy)))
  local ry = math.atan2(dx, -dz)
  spSetCameraState({ name = "fps", mode = 0, px = px, py = py, pz = pz, rx = rx, ry = ry, rz = 0,
    dx = dx, dy = dy, dz = dz, fov = lerp(a[7], b[7], u), oldHeight = py }, 0)
end

function widget:CameraBroadcastEvent(playerID, cs)
  if camPlayer and playerID == camPlayer.player and cs then
    if #bcast == 0 then log("receiving the player's camera") end
    bcast[#bcast + 1] = { f = spGetGameFrame(), s = cs }
    if #bcast > 64 then table.remove(bcast, 1) end
  end
end

local function angLerp(a, b, t)
  local d = b - a
  while d > math.pi do d = d - 2 * math.pi end
  while d < -math.pi do d = d + 2 * math.pi end
  return a + d * t
end

local function playerCamera(t)
  if #bcast == 0 then return end
  -- render slightly in the past so we can interpolate between broadcasts
  local tt = t - (camPlayer.delay or 10)
  local a, b = bcast[1], bcast[1]
  for i = 1, #bcast do
    if bcast[i].f <= tt then a = bcast[i] end
    if bcast[i].f > tt then b = bcast[i]; break end
    b = bcast[i]
  end
  local u = 0
  if b.f > a.f then u = math.max(0, math.min(1, (tt - a.f) / (b.f - a.f))) end
  -- ease the jump between broadcasts
  u = u * u * (3 - 2 * u)
  local s = {}
  for k, v in pairs(a.s) do
    local w = b.s[k]
    if type(v) == "number" and type(w) == "number" and a.s.mode == b.s.mode then
      if k == "rx" or k == "ry" or k == "rz" then s[k] = angLerp(v, w, u) else s[k] = lerp(v, w, u) end
    else
      s[k] = v
    end
  end
  spSetCameraState(s, 0)
end

local function placeCamera(t)
  if camPath then pathCamera(t) elseif camPlayer then playerCamera(t) end
end

-- ---------------------------------------------------------------- commands overlay
-- BAR's own command FX / ally cursor widgets animate on wall-clock time,
-- which breaks when every image takes seconds to render, so commands and
-- cursors are drawn here on game time instead (screen space, after the
-- post-processing so they stay crisp).

local CMDFADE = 40      -- frames a command line stays visible
local CLICKFADE = 16    -- frames of the click ring
local CURSORDELAY = 5   -- frames cursors are drawn in the past (to interpolate)
local CURSORIDLE = 150  -- frames without movement before a cursor fades out
local cmds, clicks = {}, {}
local cmdCount = 0
local cursors = {}      -- playerID -> list of {f, x, z, click}
local maxUnits = Game.maxUnits or 32000
local teamColor, playerTeam, playerName, playerSpec = {}, {}, {}, {}

local cmdColor = {}
local function setColor(name, r, g, b) if CMD[name] then cmdColor[CMD[name]] = { r, g, b } end end
setColor("MOVE", 0.45, 1.0, 0.45)
setColor("ATTACK", 1.0, 0.25, 0.25)
setColor("FIGHT", 1.0, 0.45, 0.85)
setColor("PATROL", 0.35, 0.55, 1.0)
setColor("GUARD", 0.35, 0.85, 1.0)
setColor("RECLAIM", 0.8, 0.35, 1.0)
setColor("REPAIR", 0.35, 1.0, 1.0)
setColor("RESURRECT", 0.25, 0.6, 1.0)
setColor("CAPTURE", 1.0, 0.85, 0.3)
setColor("MANUALFIRE", 1.0, 0.6, 0.1)
setColor("LOAD_UNITS", 0.6, 0.6, 1.0)
setColor("UNLOAD_UNITS", 0.6, 0.6, 1.0)
setColor("UNLOAD_UNIT", 0.6, 0.6, 1.0)
local buildColor = { 1.0, 0.9, 0.35 }

local function playerInfo(pid)
  if playerTeam[pid] == nil then
    local name, _, spec, team = Spring.GetPlayerInfo(pid, false)
    playerName[pid], playerSpec[pid], playerTeam[pid] = name or "?", spec, team or -1
  end
  return playerTeam[pid]
end

local function color(team)
  local c = teamColor[team]
  if not c then
    local r, g, b = Spring.GetTeamColor(team)
    c = { r or 1, g or 1, b or 1 }
    teamColor[team] = c
  end
  return c
end

function widget:UnitCommand(unitID, unitDefID, teamID, cmdID, params, opts, tag, playerID)
  if not cfg.commands or not params then return end
  if state ~= "capture" and state ~= "pausing" then return end -- (fast-forwarding)
  if cmdID == CMD.INSERT and params[2] then
    cmdID = params[2]
    local p = {}
    for i = 4, #params do p[#p + 1] = params[i] end
    params = p
  end
  local col = cmdID < 0 and buildColor or cmdColor[cmdID]
  if not col then return end
  local f = spGetGameFrame()
  local e = { f = f, unit = unitID, col = col }
  if #params == 1 then
    local id = params[1]
    if id < maxUnits then e.tunit = id else e.tfeature = id - maxUnits end
  elseif #params >= 3 then
    e.x, e.y, e.z = params[1], params[2], params[3]
    if cmdID > 0 and #params == 4 then e.r = params[4] end
  else
    return
  end
  cmds[#cmds + 1] = e
  cmdCount = cmdCount + 1
  -- one click ring per player click (many units share it)
  if e.x then
    local key = string.format("%d:%d:%d", f, math.floor(e.x), math.floor(e.z))
    if not clicks[key] then
      clicks[key] = { f = f, x = e.x, y = e.y, z = e.z, col = col, r = e.r }
    end
  end
end

function widget:MouseCursorEvent(playerID, x1, z1, x2, z2, click)
  if not cfg.commands or type(x1) ~= "number" or type(z1) ~= "number" then return end
  playerInfo(playerID)
  if playerSpec[playerID] then return end
  local l = cursors[playerID]
  if not l then l = {}; cursors[playerID] = l end
  local f = spGetGameFrame()
  local last = l[#l]
  if last and last.f == f then table.remove(l) end
  l[#l + 1] = { f = f, x = x1, z = z1, click = click }
  if #l > 32 then table.remove(l, 1) end
end

local w2s = Spring.WorldToScreenCoords
-- interpolated draw positions (match the sub-frame images), sim positions as fallback
local unitPos = Spring.GetUnitViewPosition or Spring.GetUnitPosition
local function proj(x, y, z)
  local sx, sy, sz = w2s(x, y, z)
  if not sz or sz > 1 then return nil end -- behind the camera
  return sx, sy
end

local function line(ax, ay, az, bx, by, bz, r, g, b, a, width)
  local x1, y1 = proj(ax, ay, az)
  local x2, y2 = proj(bx, by, bz)
  if not (x1 and x2) then return end
  gl.LineWidth(width)
  gl.Color(r, g, b, a)
  gl.BeginEnd(GL.LINES, function() gl.Vertex(x1, y1); gl.Vertex(x2, y2) end)
end

local function ring(x, y, z, rad, r, g, b, a, width)
  local pts = {}
  for i = 0, 32 do
    local ang = i / 32 * 2 * math.pi
    local px, pz = x + math.cos(ang) * rad, z + math.sin(ang) * rad
    local sx, sy = proj(px, Spring.GetGroundHeight(px, pz) + 2, pz)
    if not sx then return end
    pts[#pts + 1] = { sx, sy }
  end
  gl.LineWidth(width)
  gl.Color(r, g, b, a)
  gl.BeginEnd(GL.LINE_STRIP, function() for i = 1, #pts do gl.Vertex(pts[i][1], pts[i][2]) end end)
end

local function drawCommands(t)
  local vsy = select(2, Spring.GetViewGeometry())
  local wscale = vsy / 1080
  -- command lines: unit -> target, fading out
  local keep = {}
  for i = 1, #cmds do
    local e = cmds[i]
    local age = t - e.f
    if age < CMDFADE then
      keep[#keep + 1] = e
      if age >= 0 then
        local ux, uy, uz = unitPos(e.unit)
        local tx, ty, tz = e.x, e.y, e.z
        if e.tunit then tx, ty, tz = unitPos(e.tunit) end
        if e.tfeature then tx, ty, tz = Spring.GetFeaturePosition(e.tfeature) end
        if ux and tx then
          local a = 0.75 * (1 - age / CMDFADE) ^ 1.5
          local c = e.col
          line(ux, uy + 4, uz, tx, ty + 4, tz, c[1], c[2], c[3], a, 1.6 * wscale)
          if e.r and e.r > 0 then ring(tx, ty, tz, e.r, c[1], c[2], c[3], a * 0.8, 1.6 * wscale) end
        end
      end
    end
  end
  cmds = keep
  -- click rings
  for k, c in pairs(clicks) do
    local age = t - c.f
    if age >= CLICKFADE then
      clicks[k] = nil
    elseif age >= 0 then
      local u = age / CLICKFADE
      ring(c.x, c.y, c.z, 6 + 22 * u, c.col[1], c.col[2], c.col[3], 0.9 * (1 - u), 2.5 * wscale)
    end
  end
  -- player cursors
  local tt = t - CURSORDELAY
  for pid, l in pairs(cursors) do
    local a, b = nil, nil
    for i = 1, #l do
      if l[i].f <= tt then a = l[i] else b = l[i]; break end
    end
    if a then
      local x, z = a.x, a.z
      if b and b.f > a.f then
        local u = (tt - a.f) / (b.f - a.f)
        u = u * u * (3 - 2 * u)
        x, z = x + (b.x - x) * u, z + (b.z - z) * u
      end
      -- fade out cursors that stopped moving
      local still = tt - a.f
      local alpha = 1
      if not b and still > CURSORIDLE then alpha = math.max(0, 1 - (still - CURSORIDLE) / 30) end
      if alpha > 0 then
        local sx, sy = proj(x, Spring.GetGroundHeight(x, z), z)
        if sx then
          local c = color(playerTeam[pid])
          local s = 15 * wscale
          -- arrow cursor (tip at the position), dark outline then team colour
          local function arrow(k, o)
            gl.BeginEnd(GL.TRIANGLES, function()
              gl.Vertex(sx - o * 0.5, sy + o); gl.Vertex(sx - o * 0.5, sy - 1.5 * k - o * 1.6); gl.Vertex(sx + 0.42 * k, sy - 1.12 * k - o * 0.6)
              gl.Vertex(sx - o * 0.5, sy + o); gl.Vertex(sx + 0.42 * k, sy - 1.12 * k - o * 0.6); gl.Vertex(sx + 1.05 * k + o * 1.6, sy - 1.05 * k - o * 0.5)
            end)
          end
          gl.Color(0, 0, 0, 0.6 * alpha)
          arrow(s, 2.2 * wscale)
          gl.Color(c[1], c[2], c[3], alpha)
          arrow(s, 0)
          local name = playerName[pid]
          if name and alpha > 0.5 then
            local function byte(v) return string.char(math.max(1, math.min(255, math.floor(v * 255)))) end
            gl.Text("\255" .. byte(c[1]) .. byte(c[2]) .. byte(c[3]) .. name, sx + 0.9 * s, sy - 1.9 * s, 16 * wscale, "o")
          end
        end
      end
    end
  end
  gl.LineWidth(1)
  gl.Color(1, 1, 1, 1)
end

-- ---------------------------------------------------------------- capture

-- a spectator watches with full view: make sure the LOS/radar overlay is off
losOff = function()
  if Spring.GetMapDrawMode() == "los" then
    spSendCommands("togglelos")
    log("turned the LOS view off")
  end
end

local function startCapture()
  losOff()
  spSendCommands("pause 1")
  Spring.SetVideoCapturingMode(true)
  Spring.SetVideoCapturingTimeOffset(0)
  state = "pausing"
  if camPlayer and #bcast == 0 then log("warning: no camera updates from that player yet (the view stays put until one arrives)") end
end

local function finish()
  Spring.SetVideoCapturingMode(false)
  state = "done"
  log(string.format("done: %d images", outIndex))
  if cfg.commands then log(string.format("%d commands seen", cmdCount)) end
  if cfg.quit then spSendCommands("quitforce") end
end

function widget:GameFrame(f)
  if state == "init" then
    initFrame = f
    state = "settle"
  end
  if state == "settle" and f >= initFrame + 3 then
    applyPreset()
    spSendCommands("hideinterface 1")
    losOff()
    -- a hardware cursor is not part of the rendered frame; park it in the
    -- middle so edge scrolling never moves the camera
    spSendCommands("hardwarecursor 1")
    local vsx, vsy = Spring.GetViewGeometry()
    Spring.WarpMouse(math.floor(vsx / 2), math.floor(vsy / 2))
    local target = math.max(f + 1, cfg.from - cfg.warm)
    if target > f + 30 then
      spSendCommands("skip f" .. target)
      log("skipping to frame " .. target)
    end
    state = "skipping"
  end
  if state == "skipping" and f >= cfg.from - cfg.warm - 1 then
    startCapture()
  end
end

function widget:Update()
  if state ~= "capture" and state ~= "pausing" then return end
  placeCamera(expect + sub / cfg.steps)
end

local draws, lastClock = 0, os.clock()
local pauseFrame, pauseSeen = -1, 0
function widget:DrawScreenPost()
  draws = draws + 1
  if cfg.debug and (state == "pausing" or state == "capture") then
    local _, _, pz = Spring.GetGameSpeed()
    log(string.format("draw %d state %s frame %d paused %s (%.1fs cpu)", draws, state, spGetGameFrame(), tostring(pz), os.clock() - lastClock))
    lastClock = os.clock()
  end
  if state == "pausing" then
    -- frames keep coming until the pause makes the round trip (a paused
    -- demo does not report gs.paused, so wait until frames stop)
    local f = spGetGameFrame()
    if f ~= pauseFrame then pauseFrame, pauseSeen = f, 0 else pauseSeen = pauseSeen + 1 end
    if pauseSeen >= 3 then
      expect = spGetGameFrame()
      sub = 0
      state = "capture"
      log("capturing from frame " .. expect)
    end
    return
  end
  if state ~= "capture" then return end
  local f = spGetGameFrame()
  if f > expect and f < cfg.from then expect = f end -- (only before the window)
  if f ~= expect then return end -- the stepped frame has not arrived yet
  if f >= cfg.from then
    if cfg.commands then drawCommands(expect + sub / cfg.steps) end
    local vsx, vsy = Spring.GetViewGeometry()
    glSaveImage(0, 0, vsx, vsy, string.format("%s/f%06d.png", cfg.dir, outIndex), { alpha = false, yflip = true })
    outIndex = outIndex + 1
    if outIndex % 30 == 0 then log(string.format("image %d (frame %d)", outIndex, f)) end
  end
  if f >= cfg.to and sub == cfg.steps - 1 then
    finish()
    return
  end
  sub = sub + 1
  if sub < cfg.steps and f >= cfg.from then
    Spring.SetVideoCapturingTimeOffset(sub / cfg.steps)
  else
    sub = 0
    Spring.SetVideoCapturingTimeOffset(0)
    expect = f + 1
    spSendCommands("singlestep")
  end
end

function widget:Shutdown()
  if state == "capture" then Spring.SetVideoCapturingMode(false) end
end

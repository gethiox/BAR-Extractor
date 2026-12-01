-- barex replay recorder (LuaUI widget). Generated config is prepended by barex:
--   BAREX = { out = "...", from = 0, to = 1e9, region = {x1,z1,x2,z2} or nil, margin = 300, quit = true }
function widget:GetInfo()
  return { name = "barex recorder", desc = "records unit/piece/projectile state for barex", layer = -1000000, enabled = true, handler = true }
end

local cfg = BAREX
local spGetAllUnits = Spring.GetAllUnits
local spGetUnitPosition = Spring.GetUnitPosition
local spGetUnitVectors = Spring.GetUnitVectors
local spGetUnitPieceMatrix = Spring.GetUnitPieceMatrix
local spGetUnitDefID = Spring.GetUnitDefID
local spGetUnitTeam = Spring.GetUnitTeam
local spGetUnitIsBeingBuilt = Spring.GetUnitIsBeingBuilt
local spGetUnitWorkerTask = Spring.GetUnitWorkerTask
local spGetUnitIsCloaked = Spring.GetUnitIsCloaked
local spGetUnitShieldState = Spring.GetUnitShieldState
local spGetUnitHealth = Spring.GetUnitHealth
local spGetUnitTransporter = Spring.GetUnitTransporter
local spGetProjectilesInRectangle = Spring.GetProjectilesInRectangle
local spGetProjectilePosition = Spring.GetProjectilePosition
local spGetProjectileVelocity = Spring.GetProjectileVelocity
local spGetProjectileDefID = Spring.GetProjectileDefID
local spGetProjectileType = Spring.GetProjectileType
local spGetProjectileOwnerID = Spring.GetProjectileOwnerID
local spGetProjectileTeamID = Spring.GetProjectileTeamID
local spGetProjectileTarget = Spring.GetProjectileTarget
local spGetFeatureDefID = Spring.GetFeatureDefID
local spGetFeatureTransformMatrix = Spring.GetFeatureTransformMatrix
local spGetFeaturePosition = Spring.GetFeaturePosition
local spGetAllFeatures = Spring.GetAllFeatures
local spGetGroundHeight = Spring.GetGroundHeight
local F32 = VFS.PackF32
local U32 = VFS.PackU32
local U16 = VFS.PackU16
local I32 = VFS.PackS32
local U8 = VFS.PackU8
local byte = string.char

local file
local buf, nbuf = {}, 0
local function put(s) nbuf = nbuf + 1; buf[nbuf] = s end
local function flush()
  if nbuf > 0 then
    file:write(table.concat(buf, "", 1, nbuf))
    for i = 1, nbuf do buf[i] = nil end
    nbuf = 0
  end
end
local function str(s) s = tostring(s or ""); return U16(#s) .. s end

local knownDef = {}       -- unitDefID -> npieces
local defParent = {}      -- unitDefID -> {piece -> parent piece index or 0}
local S16 = VFS.PackS16
local floor = math.floor
local sqrt = math.sqrt
local function q16(v) v = floor(v * 32767 + 0.5); if v > 32767 then return 32767 elseif v < -32767 then return -32767 end return v end
local function t16(v) v = floor(v * 32 + 0.5); if v > 32767 then return 32767 elseif v < -32767 then return -32767 end return v end
local unitDef = {}        -- unitID -> unitDefID (recorded alive)
local lastU = {}          -- unitID -> packed transform
local lastP = {}          -- unitID -> {piece -> packed}
local lastB, lastW, lastC, lastS, lastH, lastT = {}, {}, {}, {}, {}, {}
local projLive = {}       -- projectileID -> last packed pos
local featLive = {}       -- featureID -> frames left to resample
local featLast = {}
local recording = false
local dead = {}           -- unitID -> true after UnitDestroyed (dying units can linger)
local x1, z1, x2, z2

local function inRegion(x, z)
  if not x1 then return true end
  return x >= x1 and x <= x2 and z >= z1 and z <= z2
end

local function defineDef(defID)
  if knownDef[defID] then return end
  local ud = UnitDefs[defID]
  -- piece list via any live unit of the type is needed, so this is filled in lazily in unitPieces()
  knownDef[defID] = -1
end

local function unitPieces(uid, defID)
  local n = knownDef[defID]
  if n and n >= 0 then return n end
  local list = Spring.GetUnitPieceList(uid) or {}
  n = #list
  knownDef[defID] = n
  local parts = { "M", U32(defID), str(UnitDefs[defID].name), U16(n) }
  local idx = {}
  for i = 1, n do idx[list[i]] = i end
  local par = {}
  for i = 1, n do
    local info = Spring.GetUnitPieceInfo(uid, i) or {}
    parts[#parts + 1] = str(list[i])
    parts[#parts + 1] = str(info.parent or "")
    par[i] = idx[info.parent or ""] or 0
  end
  defParent[defID] = par
  put(table.concat(parts))
  return n
end

local function writeTeams()
  for _, t in ipairs(Spring.GetTeamList()) do
    local r, g, b = Spring.GetTeamColor(t)
    local _, leader, isDead, isAI, side, ally = Spring.GetTeamInfo(t, false)
    local name = ""
    if leader and leader >= 0 then name = Spring.GetPlayerInfo(leader, false) or "" end
    if isAI then local _, aname = Spring.GetAIInfo(t); name = aname or name end
    put("T" .. U32(t) .. U32(ally or 0) .. F32(r or 1, g or 1, b or 1) .. str(side) .. str(name))
  end
end

local function unitCreated(uid, defID, team, f)
  unitDef[uid] = defID
  unitPieces(uid, defID)
  put("C" .. U32(uid) .. U32(defID) .. U32(team or 0))
end

local function unitGone(uid, how)
  if unitDef[uid] then
    put("D" .. U32(uid) .. byte(how or 0))
    unitDef[uid] = nil
  end
  lastU[uid] = nil; lastP[uid] = nil; lastB[uid] = nil; lastW[uid] = nil
  lastC[uid] = nil; lastS[uid] = nil; lastH[uid] = nil; lastT[uid] = nil
end

local function recordUnits(f)
  local units = spGetAllUnits()
  local seen = {}
  for i = 1, #units do
    local uid = units[i]
    local x, y, z = spGetUnitPosition(uid)
    if x and not dead[uid] and inRegion(x, z) then
      seen[uid] = true
      local defID = unitDef[uid]
      if not defID then
        defID = spGetUnitDefID(uid)
        unitCreated(uid, defID, spGetUnitTeam(uid), f)
      end
      local fr, up = spGetUnitVectors(uid)
      local lu = lastU[uid]
      if not lu then lu = {}; lastU[uid] = lu end
      local qx, qy, qz = floor(x * 64 + 0.5), floor(y * 64 + 0.5), floor(z * 64 + 0.5)
      local f1, f2, f3, u1, u2, u3 = q16(fr[1]), q16(fr[2]), q16(fr[3]), q16(up[1]), q16(up[2]), q16(up[3])
      if lu[1] ~= qx or lu[2] ~= qy or lu[3] ~= qz or lu[4] ~= f1 or lu[5] ~= f2 or lu[6] ~= f3 or lu[7] ~= u1 or lu[8] ~= u2 or lu[9] ~= u3 then
        lu[1], lu[2], lu[3], lu[4], lu[5], lu[6], lu[7], lu[8], lu[9] = qx, qy, qz, f1, f2, f3, u1, u2, u3
        put("U" .. U32(uid) .. F32(x, y, z) .. S16(f1, f2, f3, u1, u2, u3))
      end
      local n = cfg.light and 0 or knownDef[defID]
      local par = defParent[defID]
      local lp = lastP[uid]
      if not lp then lp = {}; lastP[uid] = lp end
      -- model space matrices of this frame, so children can be made parent-relative
      local MS = {}
      for p = 1, n do
        local a1, a2, a3, _, a5, a6, a7, _, a9, a10, a11, _, a13, a14, a15 = spGetUnitPieceMatrix(uid, p)
        if a1 then
          MS[p] = { a1, a2, a3, a5, a6, a7, a9, a10, a11, a13, a14, a15 }
          -- local = inverse(parent) * model; columns are the piece axes
          local r1, r2, r3, r5, r6, r7, r9, r10, r11, tx, ty, tz = a1, a2, a3, a5, a6, a7, a9, a10, a11, a13, a14, a15
          local pm = MS[par[p]]
          if pm then
            local b1, b2, b3, b5, b6, b7, b9, b10, b11 = pm[1], pm[2], pm[3], pm[4], pm[5], pm[6], pm[7], pm[8], pm[9]
            local dx, dy, dz = a13 - pm[10], a14 - pm[11], a15 - pm[12]
            -- parent columns: X=(b1,b2,b3) Y=(b5,b6,b7) Z=(b9,b10,b11); local = P^T * v
            r1, r2, r3 = b1*a1 + b2*a2 + b3*a3, b5*a1 + b6*a2 + b7*a3, b9*a1 + b10*a2 + b11*a3
            r5, r6, r7 = b1*a5 + b2*a6 + b3*a7, b5*a5 + b6*a6 + b7*a7, b9*a5 + b10*a6 + b11*a7
            r9, r10, r11 = b1*a9 + b2*a10 + b3*a11, b5*a9 + b6*a10 + b7*a11, b9*a9 + b10*a10 + b11*a11
            tx, ty, tz = b1*dx + b2*dy + b3*dz, b5*dx + b6*dy + b7*dz, b9*dx + b10*dy + b11*dz
          end
          -- rotation matrix (column-major: m00=r1 m10=r2 m20=r3, m01=r5 ...) -> quaternion
          local m00, m11, m22 = r1, r6, r11
          local qw, qx_, qy_, qz_
          local tr = m00 + m11 + m22
          if tr > 0 then
            local S = sqrt(tr + 1) * 2
            qw = 0.25 * S; qx_ = (r7 - r10) / S; qy_ = (r9 - r3) / S; qz_ = (r2 - r5) / S
          elseif m00 > m11 and m00 > m22 then
            local S = sqrt(1 + m00 - m11 - m22) * 2
            qw = (r7 - r10) / S; qx_ = 0.25 * S; qy_ = (r5 + r2) / S; qz_ = (r9 + r3) / S
          elseif m11 > m22 then
            local S = sqrt(1 + m11 - m00 - m22) * 2
            qw = (r9 - r3) / S; qx_ = (r5 + r2) / S; qy_ = 0.25 * S; qz_ = (r10 + r7) / S
          else
            local S = sqrt(1 + m22 - m00 - m11) * 2
            qw = (r2 - r5) / S; qx_ = (r9 + r3) / S; qy_ = (r10 + r7) / S; qz_ = 0.25 * S
          end
          if qw < 0 then qw, qx_, qy_, qz_ = -qw, -qx_, -qy_, -qz_ end
          local k = (p - 1) * 7
          local A, B, C, D, E, F, G = q16(qw), q16(qx_), q16(qy_), q16(qz_), t16(tx), t16(ty), t16(tz)
          if lp[k+1] ~= A or lp[k+2] ~= B or lp[k+3] ~= C or lp[k+4] ~= D or lp[k+5] ~= E or lp[k+6] ~= F or lp[k+7] ~= G then
            lp[k+1], lp[k+2], lp[k+3], lp[k+4], lp[k+5], lp[k+6], lp[k+7] = A, B, C, D, E, F, G
            put("P" .. U32(uid) .. U16(p) .. S16(A, B, C, D, E, F, G))
          end
        end
      end
      local bb, prog = spGetUnitIsBeingBuilt(uid)
      prog = bb and prog or 1
      if prog ~= lastB[uid] then put("B" .. U32(uid) .. F32(prog)); lastB[uid] = prog end
      if UnitDefs[defID].isBuilder then
        local cmd, tgt = spGetUnitWorkerTask(uid)
        local w = (cmd or 0) * 4194304 + (tgt or -1)
        if w ~= lastW[uid] then put("W" .. U32(uid) .. I32(cmd or 0) .. I32(tgt or -1)); lastW[uid] = w end
      end
      local cl = spGetUnitIsCloaked(uid) and 1 or 0
      if cl ~= (lastC[uid] or 0) then put("K" .. U32(uid) .. byte(cl)); lastC[uid] = cl end
      local hp, maxhp = spGetUnitHealth(uid)
      if hp and maxhp and maxhp > 0 then
        local h = math.floor(hp / maxhp * 100 + 0.5)
        if h ~= lastH[uid] then put("H" .. U32(uid) .. byte(math.max(0, math.min(255, h)))); lastH[uid] = h end
      end
      local on, power = spGetUnitShieldState(uid)
      if on ~= nil then
        local sh = (on and 1 or 0) * 100000 + math.floor((power or 0) + 0.5)
        if sh ~= lastS[uid] then put("S" .. U32(uid) .. byte(on and 1 or 0) .. F32(power or 0)); lastS[uid] = sh end
      end
      local tr = spGetUnitTransporter(uid) or -1
      if tr ~= (lastT[uid] or -1) then put("L" .. U32(uid) .. I32(tr)); lastT[uid] = tr end
    end
  end
  -- units that left the region
  for uid in pairs(unitDef) do
    if not seen[uid] then unitGone(uid, 2) end
  end
end

local function recordProjectiles(f)
  local px1, pz1, px2, pz2 = x1 or 0, z1 or 0, x2 or Game.mapSizeX, z2 or Game.mapSizeZ
  local ids = spGetProjectilesInRectangle(px1 - 2000, pz1 - 2000, px2 + 2000, pz2 + 2000)
  local now = {}
  local light = cfg.light
  for i = 1, #ids do
    local id = ids[i]
    local x, y, z
    if light and projLive[id] then
      x = true -- already known; scan mode only records births
    else
      x, y, z = spGetProjectilePosition(id)
    end
    if light and x == true then
      now[id] = true
    elseif x then
      now[id] = true
      local vx, vy, vz = spGetProjectileVelocity(id)
      if not projLive[id] then
        local isW, isPiece = spGetProjectileType(id)
        local wd = isW and (spGetProjectileDefID(id) or -1) or -1
        local kind = isW and 1 or (isPiece and 2 or 0)
        put("J" .. U32(id) .. I32(wd) .. byte(kind) .. I32(spGetProjectileOwnerID(id) or -1) .. I32(spGetProjectileTeamID(id) or -1)
          .. F32(x, y, z, vx or 0, vy or 0, vz or 0))
        projLive[id] = true
      elseif not cfg.light then
        put("j" .. U32(id) .. F32(x, y, z, vx or 0, vy or 0, vz or 0))
      end
    end
  end
  for id in pairs(projLive) do
    if not now[id] then put("X" .. U32(id)); projLive[id] = nil end
  end
end

local function featRecord(fid, newOne)
  local defID = spGetFeatureDefID(fid)
  if not defID then return end
  local m = { spGetFeatureTransformMatrix(fid) }
  local px, py, pz = spGetFeaturePosition(fid)
  if not m[1] or not px then return end
  -- rotation from the transform matrix; its translation is the (unused in
  -- headless) draw position, so take the sim position instead
  local s = F32(m[1], m[2], m[3], m[5], m[6], m[7], m[9], m[10], m[11], px, py, pz)
  if newOne then
    put("Q" .. U32(fid) .. str(FeatureDefs[defID].name) .. s)
  elseif s ~= featLast[fid] then
    put("q" .. U32(fid) .. s)
  end
  featLast[fid] = s
end

local function recordFeatures(f)
  for fid, left in pairs(featLive) do
    featRecord(fid, false)
    if left <= 1 then featLive[fid] = nil else featLive[fid] = left - 1 end
  end
end

local function startRecording(f)
  recording = true
  put("F" .. U32(f))
  writeTeams()
  for _, fid in ipairs(spGetAllFeatures()) do
    local x, y, z = spGetFeaturePosition(fid)
    if x and inRegion(x, z) then featRecord(fid, true) end
  end
end

function widget:Initialize()
  if cfg.region then x1, z1, x2, z2 = cfg.region[1] - cfg.margin, cfg.region[2] - cfg.margin, cfg.region[3] + cfg.margin, cfg.region[4] + cfg.margin end
  file = io.open(cfg.out, "wb")
  if not file then Spring.Echo("BAREX: cannot open " .. tostring(cfg.out)); return end
  file:write("BAREXREC" .. U32(3) .. U32(Game.mapSizeX) .. U32(Game.mapSizeZ) .. U32(cfg.from) .. U32(cfg.to))
  file:write("g" .. U32(Game.maxUnits or 32000))
  -- weapon def names, so barex can resolve visuals from the game data
  local parts = { "w", U32(#WeaponDefs + 1) }
  for id = 0, #WeaponDefs do
    local wd = WeaponDefs[id]
    parts[#parts + 1] = I32(id) .. str(wd and wd.name or "")
  end
  file:write(table.concat(parts))
  Spring.Echo("BAREX: recording to " .. cfg.out)
end

function widget:GameFrame(f)
  if f == 1 and cfg.speed then Spring.SendCommands("setspeed " .. cfg.speed) end
  if f < cfg.from then
    if f % 1800 == 0 then Spring.Echo(string.format("BAREX: frame %d units %d", f, #spGetAllUnits())) end
    return
  end
  if f > cfg.to then
    if recording then put("E" .. U32(f)); flush(); file:close(); file = nil; recording = false; Spring.Echo("BAREX: done") end
    if cfg.quit then Spring.SendCommands("quitforce") end
    return
  end
  if not file then return end
  if not recording then startRecording(f) else put("F" .. U32(f)) end
  if not cfg.light or f % 15 == 0 then recordUnits(f) end
  recordProjectiles(f)
  if not cfg.light then recordFeatures(f) end
  collectgarbage("step", 2000)
  if f % 30 == 0 then
    flush()
    if f % 300 == 0 then collectgarbage("collect") end
    if f % 900 == 0 then Spring.Echo(string.format("BAREX: frame %d units %d", f, #spGetAllUnits())) end
  end
end

function widget:UnitCreated(uid)
  dead[uid] = nil
end

function widget:UnitDestroyed(uid, defID, team, attackerID)
  dead[uid] = true
  if recording and unitDef[uid] then
    put("A" .. U32(uid) .. I32(attackerID or -1))
    unitGone(uid, 1)
  end
end

function widget:UnitGiven(uid, defID, newTeam)
  if recording and unitDef[uid] then put("G" .. U32(uid) .. U32(newTeam)) end
end

function widget:FeatureCreated(fid)
  if not recording then return end
  local x, y, z = spGetFeaturePosition(fid)
  if x and inRegion(x, z) then featRecord(fid, true); featLive[fid] = 90 end
end

function widget:FeatureDestroyed(fid)
  if recording and featLast[fid] then put("Z" .. U32(fid)); featLast[fid] = nil; featLive[fid] = nil end
end

function widget:GameOver()
  if recording and file then put("E" .. U32(Spring.GetGameFrame())); flush(); file:close(); file = nil; recording = false end
  if cfg.quit then Spring.SendCommands("quitforce") end
end

function widget:Shutdown()
  if file then put("E" .. U32(Spring.GetGameFrame())); flush(); file:close(); file = nil end
end

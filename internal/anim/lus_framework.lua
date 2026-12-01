-- Headless port of BAR's luarules/gadgets/unit_script.lua (Lua unit script
-- framework, by Tobi Vollebregt) for a single unit. The engine-side
-- primitives (Spring.UnitScript.Turn etc.) are provided by barex in Go.

local co_create = coroutine.create
local co_resume = coroutine.resume
local co_yield = coroutine.yield
local co_running = coroutine.running
local floor = math.floor
local table_remove = table.remove

local UNIT_ID = 1
local US = Spring.UnitScript
local sp_WaitForMove = US.WaitForMove
local sp_WaitForTurn = US.WaitForTurn
local sp_WaitForScale = US.WaitForScale
local sp_SetPieceVisibility = US.SetPieceVisibility

local unit = {
	waitingForMove = {},
	waitingForTurn = {},
	waitingForScale = {},
	threads = {},
}
local sleepers = {}

local function RemoveTableElement(tab, item)
	for i = 1, #tab do
		if tab[i] == item then
			table_remove(tab, i)
			return
		end
	end
end

local function WakeUp(thread, ...)
	thread.container = nil
	local good, err = co_resume(thread.thread, ...)
	if not good then
		barex_log("lus thread error: " .. tostring(err))
	end
end

local function AnimFinished(waitingForAnim, piece, axis)
	local index = axis and (piece * 3 + axis) or piece
	local wthreads = waitingForAnim[index]
	if wthreads then
		waitingForAnim[index] = {}
		while #wthreads > 0 do
			local wthread = wthreads[#wthreads]
			wthreads[#wthreads] = nil
			WakeUp(wthread)
		end
	end
end

local function MoveFinished(piece, axis) return AnimFinished(unit.waitingForMove, piece, axis) end
local function TurnFinished(piece, axis) return AnimFinished(unit.waitingForTurn, piece, axis) end
local function ScaleFinished(piece) return AnimFinished(unit.waitingForScale, piece) end

local function WaitForAnim(waitingForAnim, piece, axis)
	local index = axis and (piece * 3 + axis) or piece
	local wthreads = waitingForAnim[index]
	if not wthreads then
		wthreads = {}
		waitingForAnim[index] = wthreads
	end
	local thread = unit.threads[co_running() or error("not in a thread", 2)]
	wthreads[#wthreads + 1] = thread
	thread.container = wthreads
	co_yield()
end

function US.WaitForMove(piece, axis)
	if sp_WaitForMove(piece, axis) then
		return WaitForAnim(unit.waitingForMove, piece, axis)
	end
end

function US.WaitForTurn(piece, axis)
	if sp_WaitForTurn(piece, axis) then
		return WaitForAnim(unit.waitingForTurn, piece, axis)
	end
end

function US.WaitForScale(piece)
	if sp_WaitForScale(piece) then
		return WaitForAnim(unit.waitingForScale, piece)
	end
end

function US.Sleep(milliseconds)
	local n = floor((milliseconds or 0) * 0.030303031206)
	if n <= 0 then
		n = 1
	end
	n = n + Spring.GetGameFrame()
	local zzz = sleepers[n]
	if not zzz then
		zzz = {}
		sleepers[n] = zzz
	end
	local activeThread = unit.threads[co_running() or error("[Sleep] not in a thread?", 2)]
	zzz[#zzz + 1] = activeThread
	activeThread.container = zzz
	co_yield()
end

function US.StartThread(fun, ...)
	local co = co_create(fun)
	local running = co_running()
	local sigmask = 0
	if running then
		local thd = unit.threads[running]
		if thd then
			sigmask = thd.signal_mask
		end
	end
	local thread = { thread = co, signal_mask = sigmask }
	unit.threads[co] = thread
	return WakeUp(thread, ...)
end

function US.SetSignalMask(mask)
	local activeThread = unit.threads[co_running() or error("[SetSignalMask] not in a thread", 2)]
	activeThread.signal_mask = mask
end

function US.Signal(mask)
	if type(mask) == "number" then
		for _, thread in pairs(unit.threads) do
			local container = thread.container
			if container then
				local signal_mask = thread.signal_mask
				if type(signal_mask) == "number" and math.bit_and(signal_mask, mask) ~= 0 then
					RemoveTableElement(container, thread)
				end
			end
		end
	else
		for _, thread in pairs(unit.threads) do
			local container = thread.container
			if container and thread.signal_mask == mask then
				RemoveTableElement(container, thread)
			end
		end
	end
end

function US.Hide(piece) return sp_SetPieceVisibility(piece, false) end
function US.Show(piece) return sp_SetPieceVisibility(piece, true) end
function US.GetScriptEnv() return unit.env end
function US.GetLongestReloadTime() return barex_longest_reload or 0 end

-- prune dead threads periodically (no weak tables in this Lua)
local function prune()
	for co, _ in pairs(unit.threads) do
		if coroutine.status(co) == "dead" then
			unit.threads[co] = nil
		end
	end
end

function barex_game_frame(n)
	local zzz = sleepers[n]
	if zzz then
		sleepers[n] = nil
		while #zzz > 0 do
			local sleeper = zzz[#zzz]
			zzz[#zzz] = nil
			WakeUp(sleeper)
		end
	end
	if n % 30 == 0 then
		prune()
	end
end

local thread_wrap = {
	"RockUnit", "Falling", "Landed", "BeginTransport", "TransportPickup", "StartUnload",
	"EndTransport", "TransportDrop", "StartBuilding", "StopBuilding", "FireWeapon",
}
local weapon_funcs = {
	"QueryWeapon", "AimFromWeapon", "AimWeapon", "AimShield", "FireWeapon", "Shot",
	"EndBurst", "BlockShot", "TargetWeight",
}
local default_return_values = {
	QueryWeapon = -1, AimFromWeapon = -1, AimWeapon = false, AimShield = false,
	BlockShot = false, TargetWeight = 1,
}

local include_cache = {}

-- barex_create_unit(chunkSource, chunkName, numWeapons)
function barex_create_unit(env, chunk, numWeapons)
	unit.env = env
	setfenv(chunk, env)
	chunk()
	local callins = env.script
	callins.MoveFinished = MoveFinished
	callins.TurnFinished = TurnFinished
	callins.ScaleFinished = ScaleFinished

	if (not callins.AimWeapon and callins.AimWeapon1) or (not callins.AimShield and callins.AimShield1) then
		for j = 1, #weapon_funcs do
			local name = weapon_funcs[j]
			local dispatch = {}
			local n = 0
			for i = 1, numWeapons do
				local fun = callins[name .. i]
				if fun then
					dispatch[i] = fun
					n = n + 1
				end
			end
			if n == numWeapons and n > 0 then
				callins[name] = function(w, ...) return dispatch[w](...) end
			elseif n > 0 then
				local ret = default_return_values[name]
				callins[name] = function(w, ...)
					local fun = dispatch[w]
					if fun then
						return fun(...)
					end
					return ret
				end
			end
		end
	end

	for i = 1, #thread_wrap do
		local name = thread_wrap[i]
		local fun = callins[name]
		if fun then
			callins[name] = function(...) return US.StartThread(fun, ...) end
		end
	end
	local AimWeapon = callins.AimWeapon
	if AimWeapon then
		local function AimWeaponThread(weaponNum, heading, pitch)
			local bAimReady = AimWeapon(weaponNum, heading, pitch) or false
			barex_aim_ready(weaponNum, bAimReady and true or false)
		end
		callins.AimWeapon = function(weaponNum, heading, pitch)
			return US.StartThread(AimWeaponThread, weaponNum, heading, pitch)
		end
	end
	local AimShield = callins.AimShield
	if AimShield then
		callins.AimShield = function(weaponNum)
			return US.StartThread(function(w) AimShield(w) end, weaponNum)
		end
	end
	local Killed = callins.Killed
	if Killed then
		callins.Killed = function(a, b) US.StartThread(Killed, a, b) end
	end
	unit.callins = callins
	return callins
end

function barex_call(name, ...)
	local fn = unit.callins and unit.callins[name]
	if not fn then
		return nil
	end
	if name == "Create" then
		return US.StartThread(fn)
	end
	return fn(...)
end

function barex_has(name)
	return unit.callins ~= nil and unit.callins[name] ~= nil
end

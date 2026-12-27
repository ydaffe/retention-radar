--!strict
-- Example setup. Put this Script and RadarClient in ServerScriptService, and
-- RadarPlatform.client.luau in StarterPlayerScripts. Then:
--   1. Game Settings > Security: allow HTTP requests.
--   2. Creator Dashboard > Secrets: add "radar_ingest_key" with your INGEST_KEY.
--   3. Set SERVICE_URL below, and replace isNewPlayer with your own check.

local HttpService = game:GetService("HttpService")
local Players = game:GetService("Players")
local ReplicatedStorage = game:GetService("ReplicatedStorage")
local RunService = game:GetService("RunService")
local ServerScriptService = game:GetService("ServerScriptService")

local RadarClient = require(ServerScriptService:WaitForChild("RadarClient"))

local SERVICE_URL = "https://radar.example.com"
local PLATFORM_TIMEOUT = 10

-- Return true only when you are sure that this is the player's first visit. If
-- save data failed to load, return false: a loyal player counted as new would
-- distort the numbers more than a new player who is left out.
local function isNewPlayer(player: Player): boolean
	return player:GetAttribute("FirstVisit") == true
end

-- Secrets are not available in a local playtest, and test sessions should not
-- count as players anyway.
if RunService:IsStudio() then
	return
end

local authorization = HttpService:GetSecret("radar_ingest_key"):AddPrefix("Bearer ")

local client = RadarClient.new(HttpService:GenerateGUID(false), tostring(game.PlaceVersion), {
	post = function(body: string): number?
		local ok, response = pcall(HttpService.RequestAsync, HttpService, {
			Url = SERVICE_URL .. "/v1/batches",
			Method = "POST",
			Headers = { ["Content-Type"] = "application/json", Authorization = authorization },
			Body = body,
		} :: any)
		return if ok then response.StatusCode else nil
	end,
	encode = function(value: any): string
		return HttpService:JSONEncode(value)
	end,
	now = function(): number
		return DateTime.now().UnixTimestampMillis
	end,
	wait = function(seconds: number)
		task.wait(seconds)
	end,
	random = math.random,
	warn = function(message: string)
		warn("[Radar] " .. message)
	end,
})

local platforms: { [Player]: string } = {}
local platformEvent = Instance.new("RemoteEvent")
platformEvent.Name = "RadarPlatform"
platformEvent.Parent = ReplicatedStorage
platformEvent.OnServerEvent:Connect(function(player: Player, platform: unknown)
	-- This comes from the player's device. Take it once, and only if it is a
	-- short text; the service turns unknown values into "other".
	if platforms[player] == nil and typeof(platform) == "string" and #platform <= 16 then
		platforms[player] = platform
	end
end)

local function onJoin(player: Player)
	local deadline = os.clock() + PLATFORM_TIMEOUT
	while platforms[player] == nil and player.Parent == Players and os.clock() < deadline do
		task.wait(0.25)
	end
	client:track(player.UserId, "session_start", isNewPlayer(player), platforms[player])
end

Players.PlayerAdded:Connect(onJoin)
for _, player in Players:GetPlayers() do
	task.spawn(onJoin, player)
end
-- The end of a session matters too: someone who plays past midnight UTC was
-- active on both days.
local ended: { [Player]: boolean } = setmetatable({}, { __mode = "k" }) :: any
local function onLeave(player: Player)
	if ended[player] then
		return -- a closing server can report the same player twice
	end
	ended[player] = true
	client:track(player.UserId, "session_end")
	platforms[player] = nil
end
Players.PlayerRemoving:Connect(onLeave)

task.spawn(function()
	client:run()
end)

-- Roblox gives a closing server 30 seconds.
game:BindToClose(function()
	for _, player in Players:GetPlayers() do
		onLeave(player)
	end
	client:close(25)
end)

--!nonstrict
-- Prints every request body that the real client sends while the service is
-- unreliable, one per line. The Go test TestAcceptsWhatTheRobloxClientSends
-- posts them to the real API. The first argument is the time in milliseconds.
local RadarClient = require("../RadarClient")
local encode = require("./json")

local now = tonumber((...))
local calls = 0
local client = RadarClient.new("roblox-server", "42", {
	encode = encode,
	now = function()
		return now
	end,
	wait = function() end,
	random = function()
		return 0
	end,
	warn = function(m)
		error(m)
	end,
	post = function(body)
		print(body)
		calls += 1
		return if calls % 3 == 0 then 200 else nil -- the answer is lost twice in a row
	end,
})
for i = 1, 700 do
	client:track(i, "session_start", i % 2 == 0, "mobile")
end
client:track(1, 'quote " and \\ slash')
while not client:isEmpty() do
	client:sendOnce()
end

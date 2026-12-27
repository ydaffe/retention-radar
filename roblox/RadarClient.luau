--!strict
-- Collects events on a Roblox game server and sends them in numbered batches.
--
-- The rules that make retries safe:
--   1. One batch is in flight at a time, and its number and contents are fixed
--      until the service gives a final answer. The service can then tell a
--      retry from new data by looking at the number alone.
--   2. When the service is down, new events wait in a limited queue. If that
--      fills up, the oldest are dropped, so an outage cannot use up memory.
--
-- This module calls no Roblox API directly. Everything it needs comes in
-- through Deps, so the tests can run it outside Roblox. Radar.server.luau
-- provides the real ones.

export type Deps = {
	post: (body: string) -> number?, -- HTTP status, or nil if there was no answer
	encode: (value: any) -> string,
	now: () -> number, -- Unix time in milliseconds
	wait: (seconds: number) -> (),
	random: () -> number, -- 0 to 1
	warn: (message: string) -> (),
}

type Event = { name: string, player: string, ts: number, new: boolean?, platform: string? }

local MAX_BATCH = 500
local MAX_QUEUE = 5000
local SEND_EVERY = 10
local MAX_BACKOFF = 30

local RadarClient = {}
RadarClient.__index = RadarClient

export type RadarClient = typeof(setmetatable(
	{} :: {
		source: string,
		version: string,
		deps: Deps,
		queue: { Event },
		seq: number,
		inFlight: string?,
		sending: boolean,
		closing: boolean,
		dropped: number,
	},
	RadarClient
))

-- source must be different for every server that ever runs.
function RadarClient.new(source: string, version: string, deps: Deps): RadarClient
	return setmetatable({
		source = source,
		version = version,
		deps = deps,
		queue = {},
		seq = 0,
		inFlight = nil :: string?,
		sending = false,
		closing = false,
		dropped = 0,
	}, RadarClient)
end

function RadarClient.track(self: RadarClient, userId: number, name: string, isNew: boolean?, platform: string?)
	if #self.queue >= MAX_QUEUE then
		-- Dropping a tenth at once avoids shifting the whole queue every time.
		local cut = MAX_QUEUE // 10
		table.move(self.queue, cut + 1, MAX_QUEUE + cut, 1)
		self.dropped += cut
		self.deps.warn(`event queue is full; {self.dropped} events dropped so far`)
	end
	table.insert(self.queue, {
		name = name,
		player = string.format("%.0f", userId), -- never in exponent form
		ts = self.deps.now(),
		new = if isNew then true else nil,
		platform = platform,
	})
end

function RadarClient.isEmpty(self: RadarClient): boolean
	return self.inFlight == nil and #self.queue == 0
end

-- Makes one attempt. Returns true if the batch is settled, or there was nothing
-- to send, and false if it has to be tried again.
function RadarClient.sendOnce(self: RadarClient): boolean
	if self.inFlight == nil then
		local count = math.min(#self.queue, MAX_BATCH)
		if count == 0 then
			return true
		end
		local events = table.move(self.queue, 1, count, 1, {})
		self.queue = table.move(self.queue, count + 1, #self.queue, 1, {})
		self.seq += 1
		self.inFlight = self.deps.encode({
			source = self.source,
			seq = self.seq,
			version = self.version,
			events = events,
		})
	end

	self.sending = true
	local status = self.deps.post(self.inFlight :: string) -- other threads run during this call
	self.sending = false

	if status == nil or status == 408 or status == 429 or status >= 500 then
		return false
	end
	if status ~= 200 then
		-- The same batch would be refused again, so give up on it. Its number
		-- stays used, and the service reports the gap as a missing batch.
		self.deps.warn(`batch {self.seq} was refused with status {status}`)
	end
	self.inFlight = nil
	return true
end

-- Sends until close is called. Run it in its own thread.
function RadarClient.run(self: RadarClient)
	local failures = 0
	while not self.closing do
		if failures > 0 then
			-- Random waits keep servers from all coming back at the same moment.
			local limit = math.min(2 ^ failures, MAX_BACKOFF)
			self.deps.wait(limit * (0.5 + 0.5 * self.deps.random()))
		elseif #self.queue < MAX_BATCH then
			self.deps.wait(SEND_EVERY)
		end
		if self.closing then
			return
		end
		failures = if self:sendOnce() then 0 else failures + 1
	end
end

-- Sends what is left, for at most `seconds`. Returns true if nothing is left.
function RadarClient.close(self: RadarClient, seconds: number): boolean
	self.closing = true
	local deadline = self.deps.now() + seconds * 1000
	while self.deps.now() < deadline do
		if self.sending then
			self.deps.wait(0.1) -- run() is still waiting for an answer
		elseif self:isEmpty() then
			return true
		elseif not self:sendOnce() then
			self.deps.wait(0.5)
		end
	end
	return self:isEmpty()
end

return RadarClient

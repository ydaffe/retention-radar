--!nonstrict
-- Run with: luau roblox/tests/client_test.luau
local RadarClient = require("../RadarClient")

-- A service whose answers are listed in advance; after that it says 200.
-- Batches are kept as tables so that the tests can look inside.
local function setup(answers)
	local t = { clock = 1000, sent = {}, waits = {}, warnings = {}, answers = answers or {} }
	t.deps = {
		encode = function(v)
			return v
		end,
		now = function()
			return t.clock
		end,
		wait = function(s)
			t.clock += s * 1000
			table.insert(t.waits, s)
			if t.onWait then
				t.onWait()
			end
		end,
		random = function()
			return 1
		end,
		warn = function(m)
			table.insert(t.warnings, m)
		end,
		post = function(body)
			table.insert(t.sent, body)
			local a = table.remove(t.answers, 1)
			return if a == "lost" then nil else a or 200
		end,
	}
	t.client = RadarClient.new("srv", "7", t.deps)
	return t
end

local tests = {}

function tests.batches_are_numbered_and_limited()
	local t = setup()
	for i = 1, 1100 do
		t.client:track(i, "x")
	end
	while not t.client:isEmpty() do
		assert(t.client:sendOnce())
	end
	assert(#t.sent == 3)
	assert(#t.sent[1].events == 500 and #t.sent[3].events == 100)
	assert(t.sent[1].seq == 1 and t.sent[3].seq == 3)
	assert(t.sent[3].events[100].player == "1100")
end

function tests.a_retry_is_the_same_batch()
	local t = setup({ "lost", 503, 429 })
	t.client:track(1, "first")
	assert(not t.client:sendOnce())
	t.client:track(2, "second") -- must wait for the next batch
	assert(not t.client:sendOnce())
	assert(not t.client:sendOnce())
	assert(t.client:sendOnce())
	assert(t.sent[1] == t.sent[4] and #t.sent[4].events == 1)
	assert(t.client:sendOnce() and t.sent[5].seq == 2 and t.sent[5].events[1].name == "second")
end

function tests.a_refused_batch_is_given_up()
	local t = setup({ 400 })
	t.client:track(1, "bad")
	t.client:track(2, "bad")
	assert(t.client:sendOnce() and t.client:isEmpty() and #t.warnings == 1)
	t.client:track(3, "good")
	t.client:sendOnce()
	assert(t.sent[2].seq == 2)
end

function tests.a_full_queue_drops_the_oldest()
	local t = setup()
	for i = 1, 5001 do
		t.client:track(i, "x")
	end
	assert(#t.client.queue == 4501 and t.client.dropped == 500)
	assert(t.client.queue[1].player == "501" and t.client.queue[4501].player == "5001")
end

function tests.waits_grow_up_to_a_limit()
	local t = setup({ "lost", "lost", "lost", "lost", "lost", "lost", "lost" })
	t.client:track(1, "x")
	t.onWait = function()
		t.client.closing = #t.sent == 8
	end
	t.client:run()
	local want = { 10, 2, 4, 8, 16, 30, 30, 30 }
	for i, w in want do
		assert(t.waits[i] == w, `wait {i} was {t.waits[i]}, want {w}`)
	end
end

function tests.close_sends_everything_or_stops_in_time()
	local t = setup({ "lost" })
	for i = 1, 600 do
		t.client:track(i, "x")
	end
	assert(t.client:close(25) and #t.sent == 3)

	t = setup(table.create(1000, "lost"))
	t.client:track(1, "x")
	assert(not t.client:close(25))
	assert(t.clock <= 1000 + 25500)
end

-- The server closes while run() is still waiting for an answer.
function tests.close_does_not_overlap_a_request()
	local t = setup()
	local active, most = 0, 0
	t.deps.post = function(body)
		active += 1
		most = math.max(most, active)
		table.insert(t.sent, body)
		coroutine.yield()
		active -= 1
		return 200
	end
	t.deps.wait = function(s)
		t.clock += s * 1000
		coroutine.yield()
	end
	for i = 1, 600 do
		t.client:track(i, "x")
	end
	local run = coroutine.create(function()
		t.client:run()
	end)
	local closed
	local close = coroutine.create(function()
		closed = t.client:close(25)
	end)
	coroutine.resume(run)
	assert(#t.sent == 1)
	coroutine.resume(close)
	for _ = 1, 20 do
		for _, thread in { close, run } do
			if coroutine.status(thread) == "suspended" then
				assert(coroutine.resume(thread))
			end
		end
	end
	assert(closed and most == 1, `closed = {closed}, requests at once = {most}`)
	assert(#t.sent == 2 and t.sent[1].seq == 1 and t.sent[2].seq == 2)
end

function tests.large_ids_are_written_in_full()
	local t = setup()
	t.client:track(9007199254740991, "x")
	assert(t.client.queue[1].player == "9007199254740991")
end

local failed = 0
for name, test in tests do
	local ok, err = pcall(test)
	print(if ok then "ok    " else "FAIL  ", name, if ok then "" else err)
	failed += if ok then 0 else 1
end
if failed > 0 then
	error(`{failed} tests failed`)
end

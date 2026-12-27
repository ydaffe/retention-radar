--!nonstrict
-- Just enough JSON to stand in for HttpService:JSONEncode in tests.
local function encode(v: any): string
	if type(v) == "string" then
		return '"' .. v:gsub('[%c"\\]', function(c)
			return string.format("\\u%04x", string.byte(c))
		end) .. '"'
	elseif type(v) == "number" then
		return string.format("%.0f", v)
	elseif type(v) ~= "table" then
		return tostring(v)
	end
	local parts = {}
	if #v > 0 then
		for _, item in v do
			table.insert(parts, encode(item))
		end
		return "[" .. table.concat(parts, ",") .. "]"
	end
	for k, item in v do
		table.insert(parts, encode(k) .. ":" .. encode(item))
	end
	return "{" .. table.concat(parts, ",") .. "}"
end

return encode

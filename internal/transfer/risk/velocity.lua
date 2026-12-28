-- One user's transfers: a sorted set of "id:amount", scored by when each was created.
-- ARGV: the count window, the amount window, the key's lifetime, 1 to fill a missing key,
-- then a score and a member for each transfer. All times are in milliseconds.
local missing = redis.call('EXISTS', KEYS[1]) == 0
if missing and ARGV[4] ~= '1' then
  return {-1, 0}
end

-- NX: a transfer that is already there keeps its place, and counts once.
for i = 5, #ARGV, 2 do
  redis.call('ZADD', KEYS[1], 'NX', ARGV[i], ARGV[i + 1])
end
-- The lifetime is never extended, so what Redis missed while it was down comes back from Postgres.
if missing then
  redis.call('PEXPIRE', KEYS[1], ARGV[3])
end

local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)
local count = redis.call('ZCOUNT', KEYS[1], '(' .. (now - tonumber(ARGV[1])), '+inf')
local amount = 0
for _, member in ipairs(redis.call('ZRANGEBYSCORE', KEYS[1], '(' .. (now - tonumber(ARGV[2])), '+inf')) do
  amount = amount + tonumber(string.match(member, ':(%d+)$'))
end
return {count, amount}

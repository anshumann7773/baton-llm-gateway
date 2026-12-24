-- All limits live in one script, because Redis runs a script without letting
-- anything else in between. Money is in nanodollars. The clock is Redis's own,
-- so gateways with clocks that disagree still share one truth.

local prefix = KEYS[1]
local action = ARGV[1]
local input = cjson.decode(ARGV[2])

local time = redis.call('TIME')
local now = tonumber(time[1]) + tonumber(time[2]) / 1e6

local expiry = prefix .. 'expiry'
local function hold_key(id) return prefix .. 'hold:' .. id end
local function budget_key(name, period) return prefix .. 'budget:' .. name .. ':' .. period end
local function bucket_key(name, kind) return prefix .. kind .. ':' .. name end
local function whole(x) return string.format('%.0f', x + 0) end -- tostring would give 1e+15

local function spending(key)
  local got = redis.call('HMGET', key, 'spent', 'held')
  return tonumber(got[1] or 0), tonumber(got[2] or 0)
end

-- A bucket holds one minute's worth and refills steadily. Its level can fall
-- below zero when a request turned out larger than guessed.
local function level(name, kind, limit)
  local got = redis.call('HMGET', bucket_key(name, kind), 'level', 'at')
  if not got[1] then return limit end
  return math.min(limit, tonumber(got[1]) + (now - tonumber(got[2])) * limit / 60)
end

local function set_level(name, kind, limit, value)
  local key = bucket_key(name, kind)
  redis.call('HSET', key, 'level', string.format('%.6f', value), 'at', string.format('%.6f', now))
  redis.call('EXPIRE', key, math.ceil(60 * (limit - value) / limit) + 60)
end

local function close(id, cost, tokens)
  local raw = redis.call('GET', hold_key(id))
  if not raw then return 0 end
  local hold = cjson.decode(raw)
  redis.call('DEL', hold_key(id))
  redis.call('ZREM', expiry, id)
  for _, s in ipairs(hold.scopes) do
    local key = budget_key(s.name, s.period)
    redis.call('HINCRBY', key, 'held', whole(0 - hold.amount))
    redis.call('HINCRBY', key, 'spent', whole(cost or hold.amount))
    if tokens and s.tokens > 0 then
      set_level(s.name, 'tokens', s.tokens, level(s.name, 'tokens', s.tokens) + hold.tokens - tokens)
    end
  end
  return 1
end

-- Requests whose gateway died are charged in full: the provider may have
-- answered them, and a budget must never be exceeded.
for _, id in ipairs(redis.call('ZRANGEBYSCORE', expiry, '-inf', now, 'LIMIT', 0, 100)) do
  close(id)
end

if action == 'admit' then
  for _, s in ipairs(input.scopes) do
    if s.budget > 0 then
      local spent, held = spending(budget_key(s.name, s.period))
      if spent + held + input.hold > s.budget then
        return {'budget', s.name, whole(s.budget - spent - held)}
      end
    end
    for _, kind in ipairs({'requests', 'tokens'}) do -- pairs() would have no fixed order
      local need = kind == 'requests' and 1 or input.tokens
      local limit = s[kind]
      if limit > 0 then
        local missing = math.min(need, limit) - level(s.name, kind, limit)
        if missing > 0 then
          return {kind, s.name, whole(math.ceil(missing * 60 / limit * 1000))}
        end
      end
    end
  end
  for _, s in ipairs(input.scopes) do
    local key = budget_key(s.name, s.period)
    redis.call('HINCRBY', key, 'held', whole(input.hold))
    redis.call('EXPIRE', key, 400 * 86400)
    if s.requests > 0 then
      set_level(s.name, 'requests', s.requests, level(s.name, 'requests', s.requests) - 1)
    end
    if s.tokens > 0 then
      set_level(s.name, 'tokens', s.tokens, level(s.name, 'tokens', s.tokens) - input.tokens)
    end
  end
  redis.call('SET', hold_key(input.id), cjson.encode({
    amount = whole(input.hold), tokens = input.tokens, scopes = input.scopes,
  }))
  redis.call('ZADD', expiry, string.format('%.6f', now + input.lifetime), input.id)
  return {'ok'}
end

if action == 'extend' then
  local raw = redis.call('GET', hold_key(input.id))
  if not raw then return {'gone'} end
  local hold = cjson.decode(raw)
  for _, s in ipairs(hold.scopes) do
    if s.budget > 0 then
      local spent, held = spending(budget_key(s.name, s.period))
      if spent + held + input.more > s.budget then
        return {'budget', s.name, whole(s.budget - spent - held)}
      end
    end
  end
  for _, s in ipairs(hold.scopes) do
    redis.call('HINCRBY', budget_key(s.name, s.period), 'held', whole(input.more))
  end
  hold.amount = whole(hold.amount + input.more)
  redis.call('SET', hold_key(input.id), cjson.encode(hold))
  return {'ok'}
end

if action == 'settle' then
  return {close(input.id, input.cost, input.tokens) == 1 and 'ok' or 'gone'}
end

if action == 'spending' then
  local spent, held = spending(budget_key(input.name, input.period))
  return {'ok', whole(spent), whole(held)}
end

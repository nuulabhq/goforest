// Package rediskeys keeps the key format and tag operations identical across
// Forest's two single-primary Redis drivers.
package rediskeys

import (
	"strconv"
	"strings"
	"time"
)

var glob = strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[", "]", "\\]")

// Pattern matches a literal prefix followed by any suffix.
func Pattern(prefix string) string { return glob.Replace(prefix) + "*" }

// TaggedKeys returns the entry first, followed by its indexes.
func TaggedKeys(prefix, key string, tags []string) []string {
	keys := make([]string, 1, len(tags)+1)
	keys[0] = prefix + key
	for _, tag := range tags {
		keys = append(keys, prefix+"tag:"+tag)
	}
	return keys
}

// Milliseconds rounds positive sub-millisecond durations up to Redis's minimum.
func Milliseconds(ttl time.Duration) string {
	return strconv.FormatInt(max(ttl.Milliseconds(), 1), 10)
}

// SetTagged updates all indexes in the same operation as the entry. Round
// tag lifetimes up to seconds for compatibility with existing tag indexes.
// A short-lived member must never shorten the life of a longer-lived tag.
const SetTagged = `local ttl = tonumber(ARGV[2])
local tagttl = math.ceil(ttl / 1000) * 1000
redis.call('SET', KEYS[1], ARGV[1], 'PX', ttl)
for i = 2, #KEYS do
  redis.call('SADD', KEYS[i], KEYS[1])
  if redis.call('PTTL', KEYS[i]) < tagttl then
    redis.call('PEXPIRE', KEYS[i], tagttl)
  end
end
return 1`

// Invalidate keeps a concurrent writer from adding a member between SMEMBERS
// and DEL. Never trust a stored member to name a key outside this store.
const Invalidate = `local prefix = ARGV[1]
for _, key in ipairs(redis.call('SMEMBERS', KEYS[1])) do
  if string.sub(key, 1, #prefix) == prefix then
    redis.call('DEL', key)
  end
end
return redis.call('DEL', KEYS[1])`

package uploads

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// Markers keeps the small claim and "used" markers of uploads. With Redis
// they live there (atomic SET NX with a TTL, shared by replicas); otherwise
// they are objects next to the uploads, removed by the sweeper.
type Markers interface {
	// Create sets key to value unless it exists (ErrExists).
	Create(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Get returns the value, or ErrNotFound.
	Get(ctx context.Context, key string) ([]byte, error)
	// DeleteIf deletes key only while it still holds value.
	DeleteIf(ctx context.Context, key string, value []byte) error
	// Extend sets a new TTL on key while it still holds value.
	Extend(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Expires reports markers that expire on their own (no takeover needed).
	Expires() bool
}

// StoreMarkers keeps markers as objects in the upload store.
type StoreMarkers struct{ Store Store }

func (m StoreMarkers) Create(ctx context.Context, key string, value []byte, _ time.Duration) error {
	return m.Store.Create(ctx, key, value, Meta{Size: int64(len(value))})
}

func (m StoreMarkers) Get(ctx context.Context, key string) ([]byte, error) {
	data, _, err := m.Store.Get(ctx, key)
	return data, err
}

// DeleteIf compares and deletes in two steps: object stores have no atomic
// compare-and-delete. A lost race only ends a claim early.
func (m StoreMarkers) DeleteIf(ctx context.Context, key string, value []byte) error {
	data, _, err := m.Store.Get(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if string(data) != string(value) {
		return nil
	}
	return m.Store.Delete(ctx, key)
}

// Extend is a no-op: store markers live until the sweeper removes them.
func (StoreMarkers) Extend(context.Context, string, []byte, time.Duration) error { return nil }

func (StoreMarkers) Expires() bool { return false }

// RedisMarkers keeps markers in Redis under a key prefix.
type RedisMarkers struct {
	RDB    redis.UniversalClient
	Prefix string
}

func (m RedisMarkers) Create(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	ok, err := m.RDB.SetNX(ctx, m.Prefix+key, value, ttl).Result()
	if err != nil {
		return err
	}
	if !ok {
		return ErrExists
	}
	return nil
}

func (m RedisMarkers) Get(ctx context.Context, key string) ([]byte, error) {
	data, err := m.RDB.Get(ctx, m.Prefix+key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotFound
	}
	return data, err
}

var deleteIfScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
`)

func (m RedisMarkers) DeleteIf(ctx context.Context, key string, value []byte) error {
	return deleteIfScript.Run(ctx, m.RDB, []string{m.Prefix + key}, value).Err()
}

var extendIfScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return 0
`)

func (m RedisMarkers) Extend(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return extendIfScript.Run(ctx, m.RDB, []string{m.Prefix + key}, value, ttl.Milliseconds()).Err()
}

func (RedisMarkers) Expires() bool { return true }

// Package redis provides a Redis-backed storage adapter.
package redis

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/store"
	goredis "github.com/redis/go-redis/v9"
)

// Redis is a storage adapter shared by all gateway replicas.
type Redis struct {
	c      goredis.UniversalClient
	prefix string
	ttl    time.Duration
	now    func() time.Time
}

type RedisOptions struct {
	Address    string
	Username   string
	Password   string
	DB         int
	TLS        bool
	KeyPrefix  string
	SessionTTL time.Duration
}

func NewRedis(o RedisOptions, clock ...func() time.Time) *Redis {
	opts := &goredis.Options{
		Addr:         o.Address,
		Username:     o.Username,
		Password:     o.Password,
		DB:           o.DB,
		DialTimeout:  5 * time.Second,
		ReadTimeout:  3 * time.Second,
		WriteTimeout: 3 * time.Second,
	}
	if o.TLS {
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	return NewRedisFromClient(goredis.NewClient(opts), o.KeyPrefix, o.SessionTTL, clock...)
}

func NewRedisFromClient(c goredis.UniversalClient, prefix string, ttl time.Duration, clock ...func() time.Time) *Redis {
	now := time.Now
	if len(clock) > 0 && clock[0] != nil {
		now = clock[0]
	}
	return &Redis{c: c, prefix: prefix, ttl: ttl, now: now}
}

func (r *Redis) k(kind, key string) string { return r.prefix + kind + ":" + key }

func (r *Redis) currentTime() time.Time {
	if r.now == nil {
		return time.Now()
	}
	return r.now()
}

func (r *Redis) GetSession(ctx context.Context, key string) (*domain.Session, error) {
	b, err := r.c.Get(ctx, r.k("session", key)).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s domain.Session
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (r *Redis) PutSession(ctx context.Context, key string, s *domain.Session) error {
	sessionKey := r.k("session", key)
	for {
		err := r.c.Watch(ctx, func(tx *goredis.Tx) error {
			b, err := tx.Get(ctx, sessionKey).Bytes()
			if err != nil && !errors.Is(err, goredis.Nil) {
				return err
			}

			var revision uint64
			if err == nil {
				var current domain.Session
				if err := json.Unmarshal(b, &current); err != nil {
					return err
				}
				revision = current.Revision
			}
			if s.Revision != revision {
				return store.ErrSessionConflict
			}

			next := *s
			next.Revision = revision + 1
			next.UpdatedAt = r.currentTime()
			b, err = json.Marshal(&next)
			if err != nil {
				return err
			}
			_, err = tx.TxPipelined(ctx, func(pipe goredis.Pipeliner) error {
				pipe.Set(ctx, sessionKey, b, r.ttl)
				return nil
			})
			if err != nil {
				return err
			}
			s.Revision = next.Revision
			s.UpdatedAt = next.UpdatedAt
			return nil
		}, sessionKey)
		if errors.Is(err, goredis.TxFailedErr) {
			continue
		}
		return err
	}
}

func (r *Redis) DeleteSession(ctx context.Context, key string) error {
	return r.c.Del(ctx, r.k("session", key)).Err()
}

func (r *Redis) FirstDelivery(ctx context.Context, id string, ttl time.Duration) (bool, error) {
	return r.c.SetNX(ctx, r.k("seen", id), 1, ttl).Result()
}

var acquireScript = goredis.NewScript(`
local cur = redis.call("GET", KEYS[1])
if cur == false or cur == ARGV[1] then
  redis.call("SET", KEYS[1], ARGV[1], "PX", ARGV[2])
  return 1
end
return 0`)

var releaseScript = goredis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0`)

func (r *Redis) Acquire(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	n, err := acquireScript.Run(ctx, r.c, []string{r.k("lock", key)}, owner, ttl.Milliseconds()).Int()
	return n == 1, err
}

func (r *Redis) Release(ctx context.Context, key, owner string) error {
	return releaseScript.Run(ctx, r.c, []string{r.k("lock", key)}, owner).Err()
}

func (r *Redis) Ping(ctx context.Context) error { return r.c.Ping(ctx).Err() }

func (r *Redis) Close() error { return r.c.Close() }

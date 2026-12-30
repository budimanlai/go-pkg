package base

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/gofiber/fiber/v3/log"
	"github.com/redis/go-redis/v9"
	"github.com/vmihailenco/msgpack/v5"
	"gorm.io/gorm"
)

// ErrCacheInvalidation is returned (wrapped) by write operations of the cached
// repository when the database write succeeded but the Redis entry could not
// be invalidated. The data is stored; the cache may serve the old value until
// its TTL expires. Check with errors.Is(err, base.ErrCacheInvalidation).
var ErrCacheInvalidation = errors.New("base: cache invalidation failed")

type noCacheKey struct{}

// WithoutCache returns a context that makes the cached repository read from
// the database instead of Redis (and not populate the cache). Use it for
// read-modify-write flows, where the value read is written back.
// BaseHandler.Update uses it automatically.
func WithoutCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, noCacheKey{}, true)
}

func cacheBypassed(ctx context.Context) bool {
	v, _ := ctx.Value(noCacheKey{}).(bool)
	return v
}

// setIfVersionScript stores the entity only if the invalidation version of
// the key is unchanged since the reader looked it up before querying the
// database. A write that invalidated the key in the meantime bumps the
// version, so the reader's (possibly stale) copy is discarded.
//
// KEYS[1] = data key, KEYS[2] = version key
// ARGV[1] = expected version ("" when absent), ARGV[2] = data, ARGV[3] = TTL ms
var setIfVersionScript = redis.NewScript(`
local v = redis.call('GET', KEYS[2])
if v == false then v = '' end
if v == ARGV[1] then
  redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
  return 1
end
return 0
`)

type cachedRepository[E any, M any] struct {
	next BaseRepository[E, M]
	rdb  *redis.Client
	ttl  time.Duration
}

// cacheKeyPrefix carries the serialisation format version. Bump it whenever
// the encoding changes so that entries in the old format are never decoded
// (v1: JSON, v2: gob, v3: MessagePack).
const cacheKeyPrefix = "cache:entity:v3:"

// getKey returns the data key. The {...} hash tag keeps the data key and its
// version key in the same Redis Cluster slot.
func (r *cachedRepository[E, M]) getKey(id any) string {
	return fmt.Sprintf("%s{%T:%v}", cacheKeyPrefix, *new(E), id)
}

// getVersionKey returns the key holding the invalidation counter for id.
func (r *cachedRepository[E, M]) getVersionKey(id any) string {
	return r.getKey(id) + ":ver"
}

// Helper untuk mengambil ID dari Generic Struct menggunakan Reflection
func (r *cachedRepository[E, M]) getIDFromEntity(entity any) (any, bool) {
	val := reflect.ValueOf(entity)
	if val.Kind() == reflect.Ptr {
		val = val.Elem()
	}
	if val.Kind() != reflect.Struct {
		return nil, false
	}

	// Cari field bernama "ID", "Id", atau "UID"
	possibleNames := []string{"ID", "Id", "UID"}
	for _, name := range possibleNames {
		field := val.FieldByName(name)
		if field.IsValid() && !field.IsZero() {
			return field.Interface(), true
		}
	}
	return nil, false
}

// encodeEntity serialises the entity with MessagePack
// (github.com/vmihailenco/msgpack/v5). The round trip must give back exactly
// the entity that was read from the database, because BaseHandler-style code
// writes it back with Save:
//   - JSON is unsuitable: fields tagged `json:"-"` (e.g. Password) are lost.
//   - gob is unsuitable: it drops pointers to zero values (*int(0), *string(""),
//     *bool(false)) and turns empty slices into nil, so Save writes NULL.
//   - msgpack only honours `msgpack` struct tags (json tags are ignored), and
//     encodes nil and pointer-to-zero, nil and empty slice/map distinctly.
//
// Only exported fields are stored; time.Time values come back as the same
// instant (in the local time zone).
func encodeEntity[E any](entity *E) ([]byte, error) {
	return msgpack.Marshal(entity)
}

func decodeEntity[E any](data []byte) (*E, error) {
	var entity E
	if err := msgpack.Unmarshal(data, &entity); err != nil {
		return nil, err
	}
	return &entity, nil
}

// invalidateRaw bumps the version keys (so in-flight readers cannot store an
// older copy) and then deletes the data keys. Version first, then delete:
// the other order lets a reader store stale data between the two commands.
func (r *cachedRepository[E, M]) invalidateRaw(ctx context.Context, ids ...any) error {
	if len(ids) == 0 {
		return nil
	}
	// The database write already happened: do not skip invalidation because
	// the request context was cancelled.
	ctx = context.WithoutCancel(ctx)

	verTTL := r.ttl + time.Minute
	_, err := r.rdb.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, id := range ids {
			pipe.Incr(ctx, r.getVersionKey(id))
			pipe.PExpire(ctx, r.getVersionKey(id), verTTL)
		}
		for _, id := range ids {
			pipe.Del(ctx, r.getKey(id))
		}
		return nil
	})
	return err
}

// invalidate is invalidateRaw with the error wrapped in ErrCacheInvalidation
// (use only where the database write is already durable).
func (r *cachedRepository[E, M]) invalidate(ctx context.Context, ids ...any) error {
	if err := r.invalidateRaw(ctx, ids...); err != nil {
		return fmt.Errorf("%w: %w", ErrCacheInvalidation, err)
	}
	return nil
}

// invalidateAfterWrite invalidates now and, when the write ran inside
// WithTransaction, once more after the transaction commits. Without the
// second step a reader outside the transaction could cache the old committed
// row between the write and the commit.
//
// Inside WithTransaction a failure of the immediate invalidation is only
// logged: returning it would roll the transaction back (and ErrCacheInvalidation
// would wrongly claim the data is stored); the after-commit invalidation
// covers the cache. With a transaction injected manually (InjectTx, no
// after-commit hook) the failure is returned, but not as ErrCacheInvalidation,
// because nothing has been committed yet.
func (r *cachedRepository[E, M]) invalidateAfterWrite(ctx context.Context, ids ...any) error {
	if ExtractTx(ctx) == nil {
		return r.invalidate(ctx, ids...)
	}

	hooked := registerAfterCommit(ctx, func() error {
		return r.invalidate(ctx, ids...)
	})
	err := r.invalidateRaw(ctx, ids...)
	if err == nil {
		return nil
	}
	if hooked {
		log.Warnf("base: cache: invalidation inside transaction failed, retrying after commit: %v", err)
		return nil
	}
	return fmt.Errorf("base: cache invalidation failed inside a transaction without after-commit hook (data not committed yet): %w", err)
}

func (r *cachedRepository[E, M]) GetDB(ctx context.Context) *gorm.DB {
	return r.next.GetDB(ctx)
}

func (r *cachedRepository[E, M]) FindByID(ctx context.Context, id any, scopes ...func(*gorm.DB) *gorm.DB) (*E, error) {
	// 1. Bypass cache when:
	//    - scopes are given (filter/preload; the key is only based on the ID),
	//    - running inside a transaction (data may be uncommitted or rolled back),
	//    - the caller asked for fresh data (WithoutCache).
	if len(scopes) > 0 || ExtractTx(ctx) != nil || cacheBypassed(ctx) {
		return r.next.FindByID(ctx, id, scopes...)
	}

	key := r.getKey(id)
	verKey := r.getVersionKey(id)

	// 2. Cache hit
	if data, err := r.rdb.Get(ctx, key).Bytes(); err == nil {
		if entity, err := decodeEntity[E](data); err == nil {
			return entity, nil
		}
	}

	// 3. Remember the invalidation version BEFORE reading the database.
	version, verErr := r.rdb.Get(ctx, verKey).Result()
	if errors.Is(verErr, redis.Nil) {
		version, verErr = "", nil
	}

	// 4. Cache MISS -> repository
	entity, err := r.next.FindByID(ctx, id)
	if err != nil {
		return nil, err
	}

	// 5. Store synchronously, before the caller can modify the entity, and
	//    only if no write invalidated the key in the meantime. Cache errors
	//    are not fatal: the data came from the database.
	if entity != nil && verErr == nil {
		data, err := encodeEntity(entity)
		if err != nil {
			log.Warnf("base: cache: cannot encode %T (id %v), not cached: %v", *new(E), id, err)
		} else if err := setIfVersionScript.Run(ctx, r.rdb, []string{key, verKey},
			version, data, r.ttl.Milliseconds()).Err(); err != nil {
			log.Warnf("base: cache: cannot store %s: %v", key, err)
		}
	}

	return entity, nil
}

func (r *cachedRepository[E, M]) Create(ctx context.Context, entity *E) error {
	return r.next.Create(ctx, entity)
}

func (r *cachedRepository[E, M]) UpdateFields(ctx context.Context, id any, fields map[string]interface{}) error {
	if err := r.next.UpdateFields(ctx, id, fields); err != nil {
		return err
	}
	return r.invalidateAfterWrite(ctx, id)
}

func (r *cachedRepository[E, M]) Update(ctx context.Context, entity *E) error {
	if err := r.next.Update(ctx, entity); err != nil {
		return err
	}

	if id, ok := r.getIDFromEntity(entity); ok {
		return r.invalidateAfterWrite(ctx, id)
	}
	return nil
}

func (r *cachedRepository[E, M]) Delete(ctx context.Context, id any) error {
	if err := r.next.Delete(ctx, id); err != nil {
		return err
	}
	return r.invalidateAfterWrite(ctx, id)
}

func (r *cachedRepository[E, M]) FindAll(ctx context.Context, page, limit int, scopes ...func(*gorm.DB) *gorm.DB) (PaginationResult[E], error) {
	return r.next.FindAll(ctx, page, limit, scopes...)
}

func (r *cachedRepository[E, M]) Restore(ctx context.Context, id any) error {
	if err := r.next.Restore(ctx, id); err != nil {
		return err
	}
	return r.invalidateAfterWrite(ctx, id)
}

func (r *cachedRepository[E, M]) ForceDelete(ctx context.Context, id any) error {
	if err := r.next.ForceDelete(ctx, id); err != nil {
		return err
	}
	return r.invalidateAfterWrite(ctx, id)
}

func (r *cachedRepository[E, M]) FindOne(ctx context.Context, scopes ...func(*gorm.DB) *gorm.DB) (*E, error) {
	// No caching for FindOne (complex filters)
	return r.next.FindOne(ctx, scopes...)
}

func (r *cachedRepository[E, M]) CreateBatch(ctx context.Context, entities []*E) error {
	return r.next.CreateBatch(ctx, entities)
}

func (r *cachedRepository[E, M]) DeleteBatch(ctx context.Context, ids []any) error {
	if err := r.next.DeleteBatch(ctx, ids); err != nil {
		return err
	}
	// Invalidate all deleted IDs synchronously.
	return r.invalidateAfterWrite(ctx, ids...)
}

func (r *cachedRepository[E, M]) Count(ctx context.Context, scopes ...func(*gorm.DB) *gorm.DB) (int64, error) {
	// No caching for count (filters may vary)
	return r.next.Count(ctx, scopes...)
}

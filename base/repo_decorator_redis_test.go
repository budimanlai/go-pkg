package base

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

type cacheEnv struct {
	db    *gorm.DB
	mr    *miniredis.Miniredis
	rdb   *redis.Client
	inner BaseRepository[userEntity, userModel]
	repo  BaseRepository[userEntity, userModel]
	uc    BaseUsecase[userEntity]
}

func newCacheEnv(t *testing.T) *cacheEnv {
	t.Helper()
	db := newTestDB(t)
	seedUsers(t, db)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	f := NewFactory(db, RepoConfig{EnableCache: true, RedisClient: rdb})
	repo := NewRepository[userEntity, userModel](f)
	return &cacheEnv{
		db:    db,
		mr:    mr,
		rdb:   rdb,
		inner: NewGormRepository[userEntity, userModel](db),
		repo:  repo,
		uc:    NewBaseUsecase[userEntity](repo, db),
	}
}

// dataKeys returns the cache keys holding entity data (not bookkeeping keys).
func (e *cacheEnv) dataKeys() []string {
	var out []string
	for _, k := range e.mr.Keys() {
		if strings.HasPrefix(k, "cache:entity:") && !strings.HasSuffix(k, ":ver") {
			out = append(out, k)
		}
	}
	return out
}

// waitForCachedData waits until some entity is cached or the timeout expires.
// (The old implementation populated the cache asynchronously.)
func (e *cacheEnv) waitForCachedData(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if len(e.dataKeys()) > 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return len(e.dataKeys()) > 0
}

func (e *cacheEnv) dbUser(t *testing.T, id uint) userModel {
	t.Helper()
	var m userModel
	if err := e.db.First(&m, id).Error; err != nil {
		t.Fatalf("load user %d: %v", id, err)
	}
	return m
}

// Regression [KRITIS]: the cache stored entities as JSON, so fields tagged
// json:"-" (e.g. Password) were missing on a cache hit; the following
// Update (Save writes every column) blanked them in the database.
func TestCachedRepository_UpdateAfterCacheHit_KeepsHiddenFields(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()

	if _, err := env.repo.FindByID(ctx, uint(1)); err != nil { // miss -> populate
		t.Fatal(err)
	}
	if !env.waitForCachedData(time.Second) {
		t.Fatal("entity was not cached")
	}

	e, err := env.repo.FindByID(ctx, uint(1)) // hit
	if err != nil || e == nil {
		t.Fatalf("FindByID: %v %v", e, err)
	}
	if e.Password != "p1" {
		t.Errorf("cache hit lost json:\"-\" field: Password = %q, want p1", e.Password)
	}

	e.Name = "new"
	if err := env.repo.Update(ctx, e); err != nil {
		t.Fatal(err)
	}
	got := env.dbUser(t, 1)
	if got.Password != "p1" || got.Name != "new" {
		t.Fatalf("after Update: DB row = %+v, want Name=new Password=p1", got)
	}
}

// Same scenario end-to-end through BaseHandler (audit PoC: GET then PUT).
func TestBaseHandler_UpdateWithCache_KeepsHiddenFields(t *testing.T) {
	env := newCacheEnv(t)
	type updateReq struct {
		Name string `json:"name"`
	}
	h := NewBaseHandler[userEntity, userEntity, updateReq](env.uc)
	app := fiber.New()
	app.Get("/u/:id", h.View)
	app.Put("/u/:id", h.Update)

	resp, err := app.Test(httptest.NewRequest("GET", "/u/1", nil))
	if err != nil || resp.StatusCode != fiber.StatusOK {
		t.Fatalf("GET: %v %v", resp, err)
	}
	if !env.waitForCachedData(time.Second) {
		t.Fatal("entity was not cached by GET")
	}

	req := httptest.NewRequest("PUT", "/u/1", strings.NewReader(`{"name":"new"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err = app.Test(req)
	if err != nil || resp.StatusCode != fiber.StatusOK {
		t.Fatalf("PUT: %v %v", resp, err)
	}
	got := env.dbUser(t, 1)
	if got.Password != "p1" || got.Name != "new" {
		t.Fatalf("after PUT: DB row = %+v, want Name=new Password=p1", got)
	}
}

// The read in a read-modify-write (BaseHandler.Update) must come from the
// database: a cache entry that is stale (row changed outside the repository)
// must not be written back over newer column values.
func TestBaseHandler_Update_ReadsFromDatabase(t *testing.T) {
	env := newCacheEnv(t)
	type updateReq struct {
		Name string `json:"name"`
	}
	h := NewBaseHandler[userEntity, userEntity, updateReq](env.uc)
	app := fiber.New()
	app.Put("/u/:id", h.Update)

	ctx := context.Background()
	if _, err := env.repo.FindByID(ctx, uint(1)); err != nil {
		t.Fatal(err)
	}
	if !env.waitForCachedData(time.Second) {
		t.Fatal("entity was not cached")
	}
	// Row changed outside the cached repository (other service, raw SQL).
	if err := env.db.Exec("UPDATE users SET password = ? WHERE id = 1", "rotated").Error; err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest("PUT", "/u/1", strings.NewReader(`{"name":"new"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil || resp.StatusCode != fiber.StatusOK {
		t.Fatalf("PUT: %v %v", resp, err)
	}
	if got := env.dbUser(t, 1); got.Password != "rotated" {
		t.Fatalf("PUT wrote stale cached data back: Password = %q, want rotated", got.Password)
	}
}

// Regression [TINGGI] #1: FindByID inside a transaction cached data that was
// later rolled back.
func TestCachedRepository_NoCachingOfRolledBackData(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()
	errRollback := errors.New("rollback")

	err := env.uc.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := env.repo.UpdateFields(txCtx, uint(1), map[string]interface{}{"name": "UNCOMMITTED"}); err != nil {
			return err
		}
		e, err := env.repo.FindByID(txCtx, uint(1))
		if err != nil {
			return err
		}
		if e.Name != "UNCOMMITTED" {
			t.Errorf("inside tx: Name = %q, want UNCOMMITTED", e.Name)
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("WithTransaction err = %v", err)
	}
	env.waitForCachedData(300 * time.Millisecond)

	e, err := env.repo.FindByID(ctx, uint(1))
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != "u1" {
		t.Fatalf("after rollback FindByID returned %q (from cache), DB has u1", e.Name)
	}
}

// Regression [TINGGI] #2: the entity returned to the caller was marshalled
// in a background goroutine while the caller could modify it (data race).
// Run with -race.
func TestCachedRepository_NoDataRaceOnReturnedEntity(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()
	for i := 0; i < 50; i++ {
		env.mr.FlushAll()
		e, err := env.repo.FindByID(ctx, uint(1+i%3))
		if err != nil || e == nil {
			t.Fatalf("FindByID: %v %v", e, err)
		}
		e.Name = "modified-by-caller" // caller owns the returned entity
		e.Password = ""
	}
	env.waitForCachedData(100 * time.Millisecond)
	if e, _ := env.repo.FindByID(ctx, uint(1)); e != nil && e.Name == "modified-by-caller" {
		t.Fatalf("caller's modification leaked into the cache")
	}
}

// blockingRepo wraps a repository; FindByID can be paused before returning
// and can return a fixed (stale) snapshot instead of reading the database.
type blockingRepo struct {
	BaseRepository[userEntity, userModel]
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
	stale   *userEntity
}

func (b *blockingRepo) FindByID(ctx context.Context, id any, scopes ...func(*gorm.DB) *gorm.DB) (*userEntity, error) {
	b.mu.Lock()
	entered, release, stale := b.entered, b.release, b.stale
	b.entered, b.release, b.stale = nil, nil, nil
	b.mu.Unlock()

	var e *userEntity
	var err error
	if stale != nil {
		c := *stale
		e = &c
	} else {
		e, err = b.BaseRepository.FindByID(ctx, id, scopes...)
	}
	if entered != nil {
		close(entered)
		<-release
	}
	return e, err
}

func (b *blockingRepo) pauseNext(stale *userEntity) (entered, release chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entered = make(chan struct{})
	b.release = make(chan struct{})
	b.stale = stale
	return b.entered, b.release
}

func newDecorated(env *cacheEnv, next BaseRepository[userEntity, userModel]) *cachedRepository[userEntity, userModel] {
	return &cachedRepository[userEntity, userModel]{next: next, rdb: env.rdb, ttl: time.Minute}
}

// Regression [TINGGI] #3: a reader that loaded the row before a concurrent
// update must not put its (old) copy into the cache after the update has
// invalidated it; otherwise the stale value is served until the TTL expires.
func TestCachedRepository_ConcurrentReadDuringUpdate_NoStaleCache(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()
	br := &blockingRepo{BaseRepository: env.inner}
	repo := newDecorated(env, br)

	entered, release := br.pauseNext(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = repo.FindByID(ctx, uint(1)) // reads "u1" from DB, then pauses
	}()
	<-entered

	if err := repo.UpdateFields(ctx, uint(1), map[string]interface{}{"name": "u1-new"}); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	env.waitForCachedData(300 * time.Millisecond)

	e, err := repo.FindByID(ctx, uint(1))
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != "u1-new" {
		t.Fatalf("FindByID after update returned stale %q from cache, want u1-new", e.Name)
	}
}

// Regression [TINGGI] #3 (transaction variant): invalidation must also happen
// after commit. A reader that started after the in-transaction write but
// before commit sees the old committed row and must not cache it.
func TestCachedRepository_InvalidatesAfterCommit(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()
	br := &blockingRepo{BaseRepository: env.inner}
	repo := newDecorated(env, br)
	uc := NewBaseUsecase[userEntity](repo, env.db)

	old, err := env.inner.FindByID(ctx, uint(1))
	if err != nil {
		t.Fatal(err)
	}

	var (
		readerDone = make(chan struct{})
		release    chan struct{}
	)
	err = uc.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := repo.UpdateFields(txCtx, uint(1), map[string]interface{}{"name": "committed"}); err != nil {
			return err
		}
		// Concurrent reader outside the transaction: it sees the old
		// committed row (simulated with a snapshot; SQLite would block).
		var entered chan struct{}
		entered, release = br.pauseNext(old)
		go func() {
			defer close(readerDone)
			_, _ = repo.FindByID(ctx, uint(1))
		}()
		<-entered
		return nil // commit
	})
	if err != nil {
		t.Fatal(err)
	}
	close(release) // reader tries to cache the old row after commit
	<-readerDone
	env.waitForCachedData(300 * time.Millisecond)

	e, err := repo.FindByID(ctx, uint(1))
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != "committed" {
		t.Fatalf("FindByID after commit returned stale %q from cache, want committed", e.Name)
	}
}

// Regression [TINGGI]: errors from cache invalidation (Del) were ignored, so a
// write could succeed while the old value stayed cached for the full TTL.
func TestCachedRepository_InvalidationErrorIsReported(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()
	if _, err := env.repo.FindByID(ctx, uint(1)); err != nil {
		t.Fatal(err)
	}
	env.waitForCachedData(time.Second)

	env.mr.SetError("LOADING simulated outage")
	defer env.mr.SetError("")

	if err := env.repo.UpdateFields(ctx, uint(1), map[string]interface{}{"name": "x"}); err == nil {
		t.Fatal("UpdateFields returned nil although the cache could not be invalidated")
	}
	if err := env.repo.Delete(ctx, uint(2)); err == nil {
		t.Fatal("Delete returned nil although the cache could not be invalidated")
	}
	err := env.repo.DeleteBatch(ctx, []any{uint(3)})
	if err == nil {
		t.Fatal("DeleteBatch returned nil although the cache could not be invalidated")
	}
	if !errors.Is(err, ErrCacheInvalidation) {
		t.Fatalf("err = %v, want ErrCacheInvalidation", err)
	}
	// The database write itself succeeded.
	var n int64
	env.db.Model(&userModel{}).Where("id = 3").Count(&n)
	if n != 0 {
		t.Fatal("row 3 not deleted")
	}
}

// With Redis unavailable, reads fall back to the database.
func TestCachedRepository_RedisDown_ReadsFromDB(t *testing.T) {
	env := newCacheEnv(t)
	env.mr.SetError("LOADING simulated outage")
	e, err := env.repo.FindByID(context.Background(), uint(2))
	if err != nil || e == nil || e.Name != "u2" {
		t.Fatalf("FindByID with Redis down = %+v, %v; want u2", e, err)
	}
}

// DeleteBatch invalidated asynchronously; a FindByID right after could still
// be served from cache.
func TestCachedRepository_DeleteBatch_InvalidatesSynchronously(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()
	for _, id := range []uint{1, 2} {
		if _, err := env.repo.FindByID(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	env.waitForCachedData(time.Second)
	time.Sleep(50 * time.Millisecond)

	if err := env.repo.DeleteBatch(ctx, []any{uint(1), uint(2)}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []uint{1, 2} {
		if e, _ := env.repo.FindByID(ctx, id); e != nil {
			t.Fatalf("deleted user %d still served (from cache)", id)
		}
	}
}

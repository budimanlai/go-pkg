package base

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2/server"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/log"
	"gorm.io/gorm"
)

// codecEntity covers the shapes that must survive a cache round trip
// unchanged: nil vs pointer-to-zero, nil vs empty slice/map, hidden fields.
type codecEntity struct {
	ID        uint
	ZeroInt   *int
	ZeroStr   *string
	ZeroBool  *bool
	NilInt    *int
	Empty     []string
	NilSlice  []string
	EmptyMap  map[string]int
	NilMap    map[string]int
	Password  string `json:"-"`
	Note      string `json:"note,omitempty"`
	Count     int    `json:"count,omitempty"`
	Nested    *codecNested
	CreatedAt time.Time
	DeletedAt gorm.DeletedAt
}

type codecNested struct {
	Tags []string
	Flag *bool
}

func ptr[T any](v T) *T { return &v }

func sampleCodecEntity() codecEntity {
	return codecEntity{
		ID:        7,
		ZeroInt:   ptr(0),
		ZeroStr:   ptr(""),
		ZeroBool:  ptr(false),
		Empty:     []string{},
		EmptyMap:  map[string]int{},
		Password:  "secret",
		Nested:    &codecNested{Tags: []string{}, Flag: ptr(false)},
		CreatedAt: time.Date(2026, 12, 30, 8, 0, 0, 123000000, time.UTC),
	}
}

// Regression (review W1): gob drops pointers to zero values and turns empty
// slices/maps into nil. A cache hit followed by Update(entity) then wrote
// NULL instead of 0 / "" / false.
func TestCacheCodec_RoundTripPreservesZeroPointersAndEmptyCollections(t *testing.T) {
	in := sampleCodecEntity()
	data, err := encodeEntity(&in)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	out, err := decodeEntity[codecEntity](data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	check := func(name string, cond bool) {
		t.Helper()
		if !cond {
			t.Errorf("%s not preserved", name)
		}
	}
	check("*int(0)", out.ZeroInt != nil && *out.ZeroInt == 0)
	check("*string(\"\")", out.ZeroStr != nil && *out.ZeroStr == "")
	check("*bool(false)", out.ZeroBool != nil && !*out.ZeroBool)
	check("nil *int", out.NilInt == nil)
	check("empty slice", out.Empty != nil && len(out.Empty) == 0)
	check("nil slice", out.NilSlice == nil)
	check("empty map", out.EmptyMap != nil && len(out.EmptyMap) == 0)
	check("nil map", out.NilMap == nil)
	check("json:\"-\" field", out.Password == "secret")
	check("nested pointer struct", out.Nested != nil)
	if out.Nested != nil {
		check("nested empty slice", out.Nested.Tags != nil && len(out.Nested.Tags) == 0)
		check("nested *bool(false)", out.Nested.Flag != nil && !*out.Nested.Flag)
	}
	check("time instant", out.CreatedAt.Equal(in.CreatedAt))
	check("DeletedAt", out.DeletedAt == in.DeletedAt)

	// Everything except the time location must be identical.
	out.CreatedAt = in.CreatedAt
	if !reflect.DeepEqual(in, *out) {
		t.Errorf("round trip changed the entity:\n in  %#v\n out %#v", in, *out)
	}
}

type nullableModel struct {
	ID     uint `gorm:"primaryKey"`
	Name   string
	Age    *int
	Nick   *string
	Active *bool
}

func (nullableModel) TableName() string { return "nullable_rows" }

type nullableEntity struct {
	ID     uint
	Name   string
	Age    *int
	Nick   *string
	Active *bool
}

// Regression (review W1), end to end: Update after a cache hit must not turn
// 0 / "" / false columns into NULL.
func TestCachedRepository_UpdateAfterCacheHit_KeepsZeroPointerColumns(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()
	if err := env.db.AutoMigrate(&nullableModel{}); err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&nullableModel{ID: 1, Name: "n", Age: ptr(0), Nick: ptr(""), Active: ptr(false)}).Error; err != nil {
		t.Fatal(err)
	}
	f := NewFactory(env.db, RepoConfig{EnableCache: true, RedisClient: env.rdb})
	repo := NewRepository[nullableEntity, nullableModel](f)

	if _, err := repo.FindByID(ctx, uint(1)); err != nil { // populate
		t.Fatal(err)
	}
	e, err := repo.FindByID(ctx, uint(1)) // hit
	if err != nil || e == nil {
		t.Fatalf("FindByID: %v %v", e, err)
	}
	e.Name = "changed"
	if err := repo.Update(ctx, e); err != nil {
		t.Fatal(err)
	}

	var nulls int64
	env.db.Model(&nullableModel{}).Where("id = 1 AND (age IS NULL OR nick IS NULL OR active IS NULL)").Count(&nulls)
	if nulls != 0 {
		var got nullableModel
		env.db.First(&got, 1)
		t.Fatalf("Update after cache hit wrote NULL: age=%v nick=%v active=%v", got.Age, got.Nick, got.Active)
	}
}

// Review S4: string primary keys are matched exactly (no trimming).
func TestRepository_StringPrimaryKey_NotTrimmed(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	if err := db.Create(&[]stringPKModel{{Code: " pad ", Name: "padded"}, {Code: "pad", Name: "plain"}}).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewGormRepository[stringPKEntity, stringPKModel](db)

	e, err := repo.FindByID(ctx, " pad ")
	if err != nil || e == nil || e.Name != "padded" {
		t.Fatalf("FindByID(\" pad \") = %+v, %v; want padded", e, err)
	}
	if err := repo.Delete(ctx, " pad "); err != nil {
		t.Fatal(err)
	}
	if e, _ := repo.FindByID(ctx, "pad"); e == nil || e.Name != "plain" {
		t.Fatalf("Delete(\" pad \") removed the wrong row; FindByID(\"pad\") = %+v", e)
	}
	if _, err := repo.FindByID(ctx, ""); err == nil {
		t.Fatal("empty id accepted")
	}
}

// Review S1: when the data is stored but cache invalidation fails, the
// handler answers success (and logs) instead of 500 with the Redis error text.
func TestBaseHandler_CacheInvalidationFailure_StillSucceeds(t *testing.T) {
	env := newCacheEnv(t)
	type updateReq struct {
		Name string `json:"name"`
	}
	h := NewBaseHandler[userEntity, userEntity, updateReq](env.uc)
	app := fiber.New()
	app.Put("/u/:id", h.Update)
	app.Delete("/u/:id", h.Delete)

	env.mr.SetError("LOADING simulated outage")
	defer env.mr.SetError("")

	req := httptest.NewRequest("PUT", "/u/1", strings.NewReader(`{"name":"new"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("PUT with failed cache invalidation: status %d, want 200 (data is stored)", resp.StatusCode)
	}
	if got := env.dbUser(t, 1); got.Name != "new" {
		t.Errorf("PUT did not store: %+v", got)
	}

	resp, err = app.Test(httptest.NewRequest("DELETE", "/u/2", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("DELETE with failed cache invalidation: status %d, want 200 (row is deleted)", resp.StatusCode)
	}
}

type unencodableEntity struct {
	ID       uint
	Name     string
	Callback func() // msgpack cannot encode funcs
}

type unencodableModel struct {
	ID   uint `gorm:"primaryKey"`
	Name string
}

func (unencodableModel) TableName() string { return "unencodable_rows" }

// Review S2: a failure to encode or store the cache entry must be logged,
// not silently dropped.
func TestCachedRepository_EncodeFailureIsLogged(t *testing.T) {
	env := newCacheEnv(t)
	if err := env.db.AutoMigrate(&unencodableModel{}); err != nil {
		t.Fatal(err)
	}
	env.db.Create(&unencodableModel{ID: 1, Name: "x"})
	repo := newDecoratedFor[unencodableEntity, unencodableModel](env)

	var buf safeBuffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	e, err := repo.FindByID(context.Background(), uint(1))
	if err != nil || e == nil || e.Name != "x" {
		t.Fatalf("FindByID = %+v, %v", e, err)
	}
	if !strings.Contains(buf.String(), "cannot encode") {
		t.Fatalf("encode failure not logged; log output: %q", buf.String())
	}
}

func TestCachedRepository_StoreFailureIsLogged(t *testing.T) {
	env := newCacheEnv(t)
	repo := newDecoratedFor[userEntity, userModel](env)

	var buf safeBuffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	// GET commands succeed, the compare-and-set script fails.
	env.mr.Server().SetPreHook(func(c *server.Peer, cmd string, args ...string) bool {
		if strings.EqualFold(cmd, "EVALSHA") || strings.EqualFold(cmd, "EVAL") {
			c.WriteError("ERR simulated script failure")
			return true
		}
		return false
	})
	defer env.mr.Server().SetPreHook(nil)

	if _, err := repo.FindByID(context.Background(), uint(1)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "cannot store") {
		t.Fatalf("store failure not logged; log output: %q", buf.String())
	}
}

func newDecoratedFor[E any, M any](env *cacheEnv) *cachedRepository[E, M] {
	return &cachedRepository[E, M]{next: NewGormRepository[E, M](env.db), rdb: env.rdb, ttl: time.Minute}
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type embeddedEntity struct {
	gorm.Model
	Name  string
	Score *float64
}

// Entities embedding gorm.Model (common in apps) round-trip unchanged.
func TestCacheCodec_EmbeddedGormModel(t *testing.T) {
	in := embeddedEntity{Name: "e", Score: ptr(0.0)}
	in.ID = 5
	in.CreatedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	in.DeletedAt = gorm.DeletedAt{Time: in.CreatedAt, Valid: true}
	data, err := encodeEntity(&in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := decodeEntity[embeddedEntity](data)
	if err != nil {
		t.Fatal(err)
	}
	if out.ID != 5 || out.Name != "e" || out.Score == nil || *out.Score != 0 ||
		!out.CreatedAt.Equal(in.CreatedAt) || !out.DeletedAt.Valid || !out.DeletedAt.Time.Equal(in.CreatedAt) {
		t.Fatalf("round trip changed the entity: %+v", *out)
	}
}

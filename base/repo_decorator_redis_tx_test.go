package base

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Volta-Global/go-pkg/v3/types"
	"gorm.io/gorm"
)

// Regression (re-audit #1): inside WithTransaction a failed initial cache
// invalidation (Redis down) was returned to fn, so the transaction was rolled
// back while the caller received ErrCacheInvalidation ("data is stored").
// The initial failure must only be logged; the after-commit invalidation
// takes care of the cache.
func TestWithTransaction_RedisDownDuringWrite_CommitsAndReturnsNil(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()

	// Stale entry that must be gone after the commit.
	if _, err := env.repo.FindByID(ctx, uint(1)); err != nil {
		t.Fatal(err)
	}
	if !env.waitForCachedData(time.Second) {
		t.Fatal("entity was not cached")
	}

	err := env.uc.WithTransaction(ctx, func(txCtx context.Context) error {
		env.mr.SetError("LOADING simulated outage")
		defer env.mr.SetError("") // Redis is back before the commit
		return env.repo.UpdateFields(txCtx, uint(1), map[string]interface{}{"name": "committed"})
	})
	if err != nil {
		t.Fatalf("WithTransaction returned %v; the write must commit", err)
	}
	if got := env.dbUser(t, 1); got.Name != "committed" {
		t.Fatalf("transaction rolled back: DB name = %q, want committed", got.Name)
	}
	e, err := env.repo.FindByID(ctx, uint(1))
	if err != nil || e == nil || e.Name != "committed" {
		t.Fatalf("after commit FindByID = %+v, %v; want committed (stale cache not invalidated)", e, err)
	}
}

// Redis down for the whole transaction: the data is committed; the only error
// is the after-commit invalidation failure, which (per contract) wraps
// ErrCacheInvalidation and means "stored, cache may be stale".
func TestWithTransaction_RedisDownThroughout_DataStored(t *testing.T) {
	env := newCacheEnv(t)
	ctx := context.Background()
	env.mr.SetError("LOADING simulated outage")
	defer env.mr.SetError("")

	err := env.uc.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := env.repo.UpdateFields(txCtx, uint(1), map[string]interface{}{"name": "committed"}); err != nil {
			return err
		}
		return env.repo.Delete(txCtx, uint(2))
	})
	if got := env.dbUser(t, 1); got.Name != "committed" {
		t.Fatalf("transaction rolled back: DB name = %q, want committed (err %v)", got.Name, err)
	}
	if n := countUsers(t, env.db); n != 2 {
		t.Fatalf("delete rolled back: %d users, want 2", n)
	}
	if err != nil && !errors.Is(err, ErrCacheInvalidation) {
		t.Fatalf("unexpected error %v", err)
	}
}

// Manual transaction (InjectTx, no after-commit hook): the error must not
// claim "stored" (ErrCacheInvalidation), because nothing is committed yet.
func TestInjectTx_RedisDown_ErrorDoesNotClaimStored(t *testing.T) {
	env := newCacheEnv(t)
	env.mr.SetError("LOADING simulated outage")
	defer env.mr.SetError("")

	_ = env.db.Transaction(func(tx *gorm.DB) error {
		err := env.repo.UpdateFields(InjectTx(context.Background(), tx), uint(1), map[string]interface{}{"name": "x"})
		if err == nil {
			t.Error("expected an error: cache could not be invalidated and there is no after-commit hook")
		} else if errors.Is(err, ErrCacheInvalidation) {
			t.Errorf("error %v wraps ErrCacheInvalidation (\"data is stored\") although the transaction is not committed", err)
		}
		return err
	})
}

type timedEntity struct {
	ID       uint
	At       types.UTCTime
	Optional *types.UTCTime
}

// Regression (re-audit #2): types.UTCTime has only unexported fields and no
// binary/msgpack marshaler, so msgpack stored it as an empty value and a
// cache hit returned 0001-01-01.
func TestCacheCodec_UTCTimeRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 30, 9, 12, 13, 456789000, time.UTC)
	opt := types.UTCTime(at.Add(time.Hour))
	in := timedEntity{ID: 1, At: types.UTCTime(at), Optional: &opt}

	data, err := encodeEntity(&in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := decodeEntity[timedEntity](data)
	if err != nil {
		t.Fatal(err)
	}
	if !time.Time(out.At).Equal(at) {
		t.Errorf("UTCTime lost in cache round trip: got %v, want %v", time.Time(out.At), at)
	}
	if out.Optional == nil || !time.Time(*out.Optional).Equal(time.Time(opt)) {
		t.Errorf("*UTCTime lost in cache round trip: got %v", out.Optional)
	}

	var zero timedEntity
	data, _ = encodeEntity(&zero)
	back, err := decodeEntity[timedEntity](data)
	if err != nil {
		t.Fatal(err)
	}
	if !time.Time(back.At).IsZero() || back.Optional != nil {
		t.Errorf("zero UTCTime / nil *UTCTime not preserved: %+v", back)
	}
}

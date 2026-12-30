package base

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v3"
	"gorm.io/gorm"
)

// Regression: FindByID/Delete/ForceDelete passed id as an inline GORM
// condition. GORM treats a non-numeric string as raw SQL, so ":id" from the
// URL was injected into the WHERE clause (e.g. DELETE /u/1=1 wiped the table).
var sqlInjectionIDs = []string{
	"1=1",
	"1 OR 1=1",
	"id > 0",
	"name='u3'",
	"1; DROP TABLE users",
}

func TestRepository_Delete_IDIsNotSQL(t *testing.T) {
	ctx := context.Background()
	for _, id := range sqlInjectionIDs {
		t.Run(id, func(t *testing.T) {
			db := newTestDB(t)
			seedUsers(t, db)
			repo := NewGormRepository[userEntity, userModel](db)

			_ = repo.Delete(ctx, id)
			if n := countUsers(t, db); n != 3 {
				t.Fatalf("Delete(%q) removed rows: %d of 3 left", id, n)
			}

			_ = repo.ForceDelete(ctx, id)
			if n := countUsers(t, db); n != 3 {
				t.Fatalf("ForceDelete(%q) removed rows: %d of 3 left", id, n)
			}
		})
	}
}

func TestRepository_FindByID_IDIsNotSQL(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	seedUsers(t, db)
	repo := NewGormRepository[userEntity, userModel](db)

	for _, id := range sqlInjectionIDs {
		e, _ := repo.FindByID(ctx, id)
		if e != nil {
			t.Fatalf("FindByID(%q) returned row %+v chosen by attacker-controlled SQL", id, *e)
		}
	}
}

func TestRepository_NumericStringID_StillWorks(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	seedUsers(t, db)
	repo := NewGormRepository[userEntity, userModel](db)

	e, err := repo.FindByID(ctx, "2")
	if err != nil || e == nil || e.Name != "u2" {
		t.Fatalf("FindByID(\"2\") = %+v, %v; want u2", e, err)
	}
	e, err = repo.FindByID(ctx, uint(3))
	if err != nil || e == nil || e.Name != "u3" {
		t.Fatalf("FindByID(3) = %+v, %v; want u3", e, err)
	}
	if err := repo.Delete(ctx, "2"); err != nil {
		t.Fatalf("Delete(\"2\"): %v", err)
	}
	if n := countUsers(t, db); n != 2 {
		t.Fatalf("Delete(\"2\") left %d rows, want 2", n)
	}
	if e, _ := repo.FindByID(ctx, 2); e != nil {
		t.Fatalf("row 2 still found after Delete")
	}
}

// Regression: string primary keys (UUID, codes) were also parsed as SQL, so
// lookups by a non-numeric key failed and could be abused.
func TestRepository_StringPrimaryKey(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	rows := []stringPKModel{{Code: "abc-123", Name: "a"}, {Code: "def-456", Name: "b"}}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewGormRepository[stringPKEntity, stringPKModel](db)

	e, err := repo.FindByID(ctx, "abc-123")
	if err != nil || e == nil || e.Name != "a" {
		t.Fatalf("FindByID(\"abc-123\") = %+v, %v; want a", e, err)
	}

	for _, id := range []string{"1=1", "code <> ''", "x' OR '1'='1"} {
		_ = repo.Delete(ctx, id)
	}
	var n int64
	db.Model(&stringPKModel{}).Count(&n)
	if n != 2 {
		t.Fatalf("injected Delete removed rows: %d of 2 left", n)
	}

	if err := repo.Delete(ctx, "def-456"); err != nil {
		t.Fatalf("Delete(\"def-456\"): %v", err)
	}
	db.Model(&stringPKModel{}).Count(&n)
	if n != 1 {
		t.Fatalf("Delete(\"def-456\") left %d rows, want 1", n)
	}
}

// End-to-end through BaseHandler, as in the audit PoC.
func TestBaseHandler_IDParamIsNotSQL(t *testing.T) {
	db := newTestDB(t)
	seedUsers(t, db)
	repo := NewGormRepository[userEntity, userModel](db)
	uc := NewBaseUsecase[userEntity](repo, db)
	h := NewBaseHandler[userEntity, userEntity, userEntity](uc)

	app := fiber.New()
	app.Get("/u/:id", h.View)
	app.Delete("/u/:id", h.Delete)

	resp, err := app.Test(httptest.NewRequest("GET", "/u/name='u3'", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode == fiber.StatusOK {
		t.Fatalf("GET /u/name='u3' returned 200; injected condition selected a row")
	}

	resp, err = app.Test(httptest.NewRequest("DELETE", "/u/1=1", nil))
	if err != nil {
		t.Fatal(err)
	}
	if n := countUsers(t, db); n != 3 {
		t.Fatalf("DELETE /u/1=1 (status %d) deleted rows: %d of 3 left", resp.StatusCode, n)
	}
	if resp.StatusCode == fiber.StatusOK {
		t.Fatalf("DELETE /u/1=1 returned 200")
	}

	resp, err = app.Test(httptest.NewRequest("GET", "/u/1", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusOK {
		t.Fatalf("GET /u/1 returned %d, want 200", resp.StatusCode)
	}
}

func TestRepository_InvalidIDError(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	seedUsers(t, db)
	repo := NewGormRepository[userEntity, userModel](db)

	for _, id := range []any{nil, "", "   ", "1=1", "abc", "-1x"} {
		if _, err := repo.FindByID(ctx, id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("FindByID(%#v) err = %v, want ErrInvalidID", id, err)
		}
		if err := repo.Delete(ctx, id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Delete(%#v) err = %v, want ErrInvalidID", id, err)
		}
		if err := repo.ForceDelete(ctx, id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("ForceDelete(%#v) err = %v, want ErrInvalidID", id, err)
		}
	}
}

type softModel struct {
	ID        uint `gorm:"primaryKey"`
	Name      string
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (softModel) TableName() string { return "soft_rows" }

type softEntity struct {
	ID   uint
	Name string
}

func TestRepository_SoftDeleteAndForceDelete(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	if err := db.AutoMigrate(&softModel{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&[]softModel{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}}).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewGormRepository[softEntity, softModel](db)

	if err := repo.Delete(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	if e, _ := repo.FindByID(ctx, 1); e != nil {
		t.Fatal("soft-deleted row still visible")
	}
	var all int64
	db.Unscoped().Model(&softModel{}).Count(&all)
	if all != 2 {
		t.Fatalf("soft delete removed the row physically: %d rows", all)
	}
	if err := repo.ForceDelete(ctx, "1"); err != nil {
		t.Fatal(err)
	}
	db.Unscoped().Model(&softModel{}).Count(&all)
	if all != 1 {
		t.Fatalf("ForceDelete: %d rows left, want 1", all)
	}
}

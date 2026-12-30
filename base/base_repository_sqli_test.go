package base

import (
	"context"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type sqliUser struct {
	ID   uint `gorm:"primaryKey"`
	Name string
}

func newSQLiRepo(t *testing.T) (BaseRepository[sqliUser, sqliUser], *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&sqliUser{}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"u1", "u2", "u3"} {
		db.Create(&sqliUser{Name: n})
	}
	return NewGormRepository[sqliUser, sqliUser](db), db
}

func count(db *gorm.DB) int64 {
	var c int64
	db.Model(&sqliUser{}).Count(&c)
	return c
}

// Regression: id string dulu diteruskan GORM sebagai potongan SQL mentah.
func TestRepository_ID_NotInterpretedAsSQL(t *testing.T) {
	ctx := context.Background()
	evil := "1=1"

	t.Run("Delete", func(t *testing.T) {
		repo, db := newSQLiRepo(t)
		_ = repo.Delete(ctx, evil)
		if c := count(db); c != 3 {
			t.Fatalf("Delete(%q) menghapus baris lain, sisa %d", evil, c)
		}
	})
	t.Run("ForceDelete", func(t *testing.T) {
		repo, db := newSQLiRepo(t)
		_ = repo.ForceDelete(ctx, evil)
		if c := count(db); c != 3 {
			t.Fatalf("ForceDelete(%q) menghapus baris lain, sisa %d", evil, c)
		}
	})
	t.Run("FindByID", func(t *testing.T) {
		repo, _ := newSQLiRepo(t)
		got, _ := repo.FindByID(ctx, "name='u3'")
		if got != nil {
			t.Fatalf("FindByID dengan kondisi SQL mengembalikan baris %+v", got)
		}
	})
	t.Run("id_valid_tetap_bekerja", func(t *testing.T) {
		repo, db := newSQLiRepo(t)
		for _, id := range []any{2, "2", uint(2)} {
			got, err := repo.FindByID(ctx, id)
			if err != nil || got == nil || got.Name != "u2" {
				t.Fatalf("FindByID(%v) = %+v, %v", id, got, err)
			}
		}
		if err := repo.Delete(ctx, "2"); err != nil || count(db) != 2 {
			t.Fatalf("Delete id valid gagal: %v, sisa %d", err, count(db))
		}
	})
}

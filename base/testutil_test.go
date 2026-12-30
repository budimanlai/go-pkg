package base

import (
	"fmt"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// userModel is the persistence model (M) used by the tests.
type userModel struct {
	ID       uint `gorm:"primaryKey"`
	Name     string
	Password string
}

func (userModel) TableName() string { return "users" }

// userEntity is the domain entity (E). Password is hidden from JSON output.
type userEntity struct {
	ID       uint   `json:"id"`
	Name     string `json:"name"`
	Password string `json:"-"`
}

// stringPKModel / stringPKEntity use a string primary key (e.g. UUID).
type stringPKModel struct {
	Code string `gorm:"primaryKey"`
	Name string
}

func (stringPKModel) TableName() string { return "codes" }

type stringPKEntity struct {
	Code string
	Name string
}

func newTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	// A named shared-cache in-memory DB so every connection of the pool sees
	// the same data; unique per test.
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.AutoMigrate(&userModel{}, &stringPKModel{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func seedUsers(t *testing.T, db *gorm.DB) {
	t.Helper()
	users := []userModel{
		{ID: 1, Name: "u1", Password: "p1"},
		{ID: 2, Name: "u2", Password: "p2"},
		{ID: 3, Name: "u3", Password: "p3"},
	}
	if err := db.Create(&users).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
}

func countUsers(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	if err := db.Unscoped().Model(&userModel{}).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

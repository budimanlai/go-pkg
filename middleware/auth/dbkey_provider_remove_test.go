package auth

import "testing"

// Regression: DbKeyProvider.Remove returned nil without touching the
// database, so a revoked (leaked) key stayed valid.
func TestDbKeyProvider_Remove_RevokesKey(t *testing.T) {
	db := setupTestDB(t)
	p := NewDbKeyProvider(db)

	if err := p.AddKeyValue("leaked-key", "secret"); err != nil {
		t.Fatal(err)
	}
	if err := p.Add("other-key"); err != nil {
		t.Fatal(err)
	}

	if err := p.Remove("leaked-key"); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	if p.IsExists("leaked-key") {
		t.Fatal("removed key is still accepted by IsExists")
	}
	if v, err := p.GetValue("leaked-key"); err == nil {
		t.Fatalf("removed key still returns a value: %q", v)
	}

	// The row is kept but deactivated (soft delete, see docs/middleware.md).
	var row ApiKey
	if err := db.Where("api_key = ?", "leaked-key").First(&row).Error; err != nil {
		t.Fatalf("expected the row to be kept as inactive: %v", err)
	}
	if row.Status != "inactive" {
		t.Fatalf("status = %q, want inactive", row.Status)
	}

	// Other keys are not affected.
	if !p.IsExists("other-key") {
		t.Fatal("Remove deactivated an unrelated key")
	}

	// Removing an unknown key is not an error (same as BaseKeyProvider).
	if err := p.Remove("does-not-exist"); err != nil {
		t.Fatalf("Remove of unknown key: %v", err)
	}
}

// Regression: DbKeyProvider.RemoveAll returned nil without touching the
// database, so no key was revoked.
func TestDbKeyProvider_RemoveAll_RevokesAllKeys(t *testing.T) {
	db := setupTestDB(t)
	p := NewDbKeyProvider(db)

	for _, k := range []string{"k1", "k2", "k3"} {
		if err := p.Add(k); err != nil {
			t.Fatal(err)
		}
	}

	if err := p.RemoveAll(); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}

	for _, k := range []string{"k1", "k2", "k3"} {
		if p.IsExists(k) {
			t.Fatalf("key %q still valid after RemoveAll", k)
		}
		if _, err := p.GetValue(k); err == nil {
			t.Fatalf("key %q still returns a value after RemoveAll", k)
		}
	}

	var active int64
	db.Model(&ApiKey{}).Where("status = ?", "active").Count(&active)
	if active != 0 {
		t.Fatalf("%d keys still active after RemoveAll", active)
	}
}

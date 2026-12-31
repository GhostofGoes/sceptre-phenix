package store

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestBoltDBModify(t *testing.T) {
	db := NewBoltDB()

	if err := db.Init(Endpoint("bolt://" + filepath.Join(t.TempDir(), "store.bdb"))); err != nil {
		t.Fatalf("Init(): %v", err)
	}

	original := DefaultStore
	t.Cleanup(func() { DefaultStore = original })

	DefaultStore = db

	c, _ := NewConfig("experiment/modify")
	c.Status = map[string]any{"count": 0.0}

	if err := Create(c); err != nil {
		t.Fatalf("Create(): %v", err)
	}

	count := func() float64 {
		t.Helper()

		c, _ := NewConfig("experiment/modify")
		if err := Get(c); err != nil {
			t.Fatalf("Get(): %v", err)
		}

		n, _ := c.Status["count"].(float64)

		return n
	}

	t.Run("concurrent changes are not lost", func(t *testing.T) {
		var wg sync.WaitGroup

		for range 20 {
			wg.Add(1)

			go func() {
				defer wg.Done()

				c, _ := NewConfig("experiment/modify")

				err := Modify(c, func(c *Config) error {
					n, _ := c.Status["count"].(float64)
					c.Status["count"] = n + 1

					return nil
				})
				if err != nil {
					t.Errorf("Modify(): %v", err)
				}
			}()
		}

		wg.Wait()

		if got := count(); got != 20 {
			t.Errorf("count = %v after 20 increments, want 20", got)
		}
	})

	t.Run("a refused change stores nothing", func(t *testing.T) {
		refused := errors.New("refused")

		c, _ := NewConfig("experiment/modify")

		err := Modify(c, func(c *Config) error {
			c.Status["count"] = -1.0

			return refused
		})
		if !errors.Is(err, refused) {
			t.Errorf("Modify() returned %v, want the change's error", err)
		}

		if got := count(); got != 20 {
			t.Errorf("count = %v after a refused change, want 20", got)
		}
	})

	t.Run("a missing config does not exist", func(t *testing.T) {
		c, _ := NewConfig("experiment/missing")

		err := Modify(c, func(*Config) error { return nil })
		if !errors.Is(err, ErrNotExist) {
			t.Errorf("Modify() of a missing config returned %v, want ErrNotExist", err)
		}
	})
}

// TestBoltDBModifySetsUpdated checks that BoltDB's Modify sets the updated time
// of the config it stores and returns to the time of the change.
func TestBoltDBModifySetsUpdated(t *testing.T) {
	const old = "2000-01-01T00:00:00Z"

	path := filepath.Join(t.TempDir(), "store.bdb")
	db := newTestBolt(t, path)

	c := newTestConfig(t, "experiment/updated")
	if err := db.Create(c); err != nil {
		t.Fatalf("Create(): %v", err)
	}

	c.Metadata.Updated = old

	stored, err := c.StoredJSON()
	if err != nil {
		t.Fatalf("StoredJSON(): %v", err)
	}

	boltRawPut(t, path, c.Kind, c.Metadata.Name, stored)

	before := time.Now().Truncate(time.Second)

	c = newTestConfig(t, "experiment/updated")
	if err := db.Modify(c, func(*Config) error { return nil }); err != nil {
		t.Fatalf("Modify(): %v", err)
	}

	updated, err := time.Parse(time.RFC3339, c.Metadata.Updated)
	if err != nil || updated.Before(before) {
		t.Errorf("Modify() set updated = %q, want a time no earlier than %s", c.Metadata.Updated, before.Format(time.RFC3339))
	}

	got := newTestConfig(t, "experiment/updated")
	if err := db.Get(got); err != nil {
		t.Fatalf("Get(): %v", err)
	}

	if got.Metadata.Updated != c.Metadata.Updated {
		t.Errorf("stored updated = %q after Modify(), want %q", got.Metadata.Updated, c.Metadata.Updated)
	}
}

// plainStore is a store without a Modify method of its own.
type plainStore struct {
	Store
}

// TestModifyReadsChangesAndWrites checks Modify on a store that is not a
// modifier: it reads the config, changes it, and stores it unless the change
// fails.
func TestModifyReadsChangesAndWrites(t *testing.T) {
	original := DefaultStore
	t.Cleanup(func() { DefaultStore = original })

	DefaultStore = plainStore{newTestBolt(t, filepath.Join(t.TempDir(), "store.bdb"))}

	if _, ok := DefaultStore.(modifier); ok {
		t.Fatal("plainStore is a modifier, want a store without Modify")
	}

	c := newTestConfig(t, "experiment/modify")
	c.Status = map[string]any{"count": 1.0}

	if err := Create(c); err != nil {
		t.Fatalf("Create(): %v", err)
	}

	count := func() float64 {
		t.Helper()

		c := newTestConfig(t, "experiment/modify")
		if err := Get(c); err != nil {
			t.Fatalf("Get(): %v", err)
		}

		n, _ := c.Status["count"].(float64)

		return n
	}

	increment := func(c *Config) error {
		n, _ := c.Status["count"].(float64)
		c.Status = map[string]any{"count": n + 1}

		return nil
	}

	t.Run("a change is stored", func(t *testing.T) {
		c := newTestConfig(t, "experiment/modify")

		if err := Modify(c, increment); err != nil {
			t.Fatalf("Modify(): %v", err)
		}

		if got := count(); got != 2 {
			t.Errorf("count = %v after an increment of 1, want 2", got)
		}
	})

	t.Run("a refused change stores nothing", func(t *testing.T) {
		refused := errors.New("refused")

		c := newTestConfig(t, "experiment/modify")

		err := Modify(c, func(c *Config) error {
			c.Status = map[string]any{"count": -1.0}

			return refused
		})
		if !errors.Is(err, refused) {
			t.Errorf("Modify() returned %v, want the change's error", err)
		}

		if got := count(); got != 2 {
			t.Errorf("count = %v after a refused change, want 2", got)
		}
	})

	t.Run("a missing config does not exist", func(t *testing.T) {
		c := newTestConfig(t, "experiment/missing")

		var called bool

		err := Modify(c, func(*Config) error {
			called = true

			return nil
		})
		if !errors.Is(err, ErrNotExist) {
			t.Errorf("Modify() of a missing config returned %v, want ErrNotExist", err)
		}

		if called {
			t.Error("Modify() of a missing config called the change, want no call")
		}
	})
}

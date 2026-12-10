// Package storetest gives an area's tests a migrated database to build its stores on,
// so tests of what one area's store does live beside it rather than in internal/app.
package storetest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shutthegoatup/drover"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/shutthegoatup/prospector/internal/dbtest"
	"github.com/shutthegoatup/prospector/internal/store"
	"github.com/shutthegoatup/prospector/migrations"
)

var server *dbtest.Server

// pools are drover's pool for each test's core, for JobsPool.
var pools sync.Map

// Main runs a package's tests, from its TestMain, on databases made on
// PROSPECTOR_TEST_PG's server and migrated as the server migrates at start-up. ready
// then builds, once on the template, whatever the server builds outside the migrations
// that the package's tests rely on (a search index, say).
func Main(m *testing.M, ready ...func(*store.Core)) {
	srv, stop, err := dbtest.Start(func(url string) error {
		c, err := open(url)
		if err != nil {
			return err
		}
		defer closeCore(c)
		db, err := c.DB.DB()
		if err != nil {
			return err
		}
		if err := migrations.Up(context.Background(), db, migrations.Numbered); err != nil {
			return err
		}
		jobs, closeJobs, err := openJobs(url)
		if err != nil {
			return err
		}
		defer closeJobs()
		if err := store.ReadyJobs(context.Background(), jobs.Client); err != nil {
			return err
		}
		for _, r := range ready {
			r(c)
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	server = srv
	code := m.Run()
	stop()
	os.Exit(code)
}

// Core is an empty, migrated database for the test, with a keyring to seal under and to
// do the other jobs in purposes, closed and given back when the test ends.
func Core(t testing.TB, purposes ...store.Purpose) *store.Core {
	t.Helper()
	url := server.Borrow(t)
	c, err := open(url)
	if err != nil {
		t.Fatal(err)
	}
	jobs, closeJobs, err := openJobs(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeJobs)
	if err := store.UseJobs(c.DB, jobs.Client); err != nil {
		t.Fatal(err)
	}
	pools.Store(c, jobs.pool)
	// Each test holds its own pool, and Postgres takes only so many connections at once.
	if db, err := c.DB.DB(); err == nil {
		db.SetMaxOpenConns(10)
	}
	if c.Keyring, err = store.ParseKeys("1:"+strings.Repeat("0a", store.KeySize), append([]store.Purpose{store.Sealing}, purposes...)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeCore(c) })
	return c
}

func open(url string) (*store.Core, error) {
	db, err := gorm.Open(postgres.Open(url), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		return nil, err
	}
	return &store.Core{DB: db}, nil
}

// jobs is drover on a test's database, and the pool it is over.
type jobs struct {
	*drover.Client
	pool *pgxpool.Pool
}

// openJobs is drover on the database at url, as the server opens it.
func openJobs(url string) (jobs, func(), error) {
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		return jobs{}, nil, err
	}
	c, err := drover.New(pool, drover.Config{})
	if err != nil {
		pool.Close()
		return jobs{}, nil, err
	}
	return jobs{c, pool}, pool.Close, nil
}

// JobsPool is the pool drover reaches a core from Core over, for jobtest.WorkDue.
func JobsPool(c *store.Core) *pgxpool.Pool {
	p, _ := pools.Load(c)
	return p.(*pgxpool.Pool)
}

func closeCore(c *store.Core) {
	if db, err := c.DB.DB(); err == nil {
		_ = db.Close()
	}
}

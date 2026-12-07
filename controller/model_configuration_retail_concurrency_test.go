package controller

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func retailConcurrencyDB(t *testing.T) (*gorm.DB, model.PublishedModelConfiguration) {
	t.Helper()
	driver, dsn := os.Getenv("CATALOG_CPU_TEST_DRIVER"), os.Getenv("CATALOG_CPU_TEST_DSN")
	var dialect gorm.Dialector
	kind := common.DatabaseTypeSQLite
	switch driver {
	case "", "sqlite":
		dialect = sqlite.Open(fmt.Sprintf("file:%s?mode=memory&cache=shared", t.Name()))
	case "mysql", "postgres":
		// External test engines must be new task-owned Unix-socket databases.
		// Never accept a production/TCP DSN for this optional local matrix.
		require.Contains(t, dsn, "/Library/Caches/CodexTaskScratch/server-catalog-cpu-")
		require.Contains(t, dsn, "catalog_cpu_test")
		if driver == "mysql" {
			require.Contains(t, dsn, "@unix(")
			dialect, kind = mysql.Open(dsn), common.DatabaseTypeMySQL
		} else {
			require.Contains(t, dsn, "host=/Users/")
			dialect, kind = postgres.Open(dsn), common.DatabaseTypePostgreSQL
		}
	default:
		t.Fatalf("unsupported synthetic matrix driver %q", driver)
	}
	db, err := gorm.Open(dialect, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	oldDB := model.DB
	oldMain, oldLog := common.MainDatabaseType(), common.LogDatabaseType()
	model.DB = db
	common.SetDatabaseTypes(kind, kind)
	t.Cleanup(func() {
		model.DB = oldDB
		common.SetDatabaseTypes(oldMain, oldLog)
		conn, e := db.DB()
		require.NoError(t, e)
		require.NoError(t, conn.Close())
	})
	require.NoError(t, db.AutoMigrate(&model.Channel{}))
	// A real disabled synthetic route exercises the same SQL MISS path without
	// any plugin execution, upstream credentials, wallet or network operation.
	channel := model.Channel{Name: "Synthetic catalog CPU test", Status: common.ChannelStatusManuallyDisabled}
	require.NoError(t, db.Create(&channel).Error)
	return db, model.PublishedModelConfiguration{Definition: model.ModelConfiguration{
		Kind: "image", Routes: []model.ModelConfigurationRoute{{ChannelID: channel.Id, Group: "default", Enabled: true}},
	}}
}

func blockRetailConcurrencyQueries(t *testing.T, db *gorm.DB) (<-chan struct{}, func(), *atomic.Int32) {
	t.Helper()
	entered, release := make(chan struct{}, 64), make(chan struct{})
	var once sync.Once
	var count atomic.Int32
	name := "synthetic_retail_" + t.Name()
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table != "channels" {
			return
		}
		count.Add(1)
		entered <- struct{}{}
		select {
		case <-release:
		case <-tx.Statement.Context.Done():
		}
	}))
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(func() { open(); _ = db.Callback().Query().Remove(name) })
	return entered, open, &count
}

func awaitRetailSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("synthetic query did not reach its controlled barrier")
	}
}

func TestUnifiedRetailCacheConcurrentMiss(t *testing.T) {
	db, record := retailConcurrencyDB(t)
	entered, release, queries := blockRetailConcurrencyQueries(t, db)
	const callers = 16
	start, done := make(chan struct{}), make(chan struct{}, callers)
	var ready sync.WaitGroup
	ready.Add(callers)
	for range callers {
		go func() {
			ready.Done()
			<-start
			unifiedModelRetailRows(context.Background(), "synthetic-image", record, map[string]any{}, []string{"default"}, t.Name())
			done <- struct{}{}
		}()
	}
	ready.Wait()
	close(start)
	awaitRetailSignal(t, entered)
	// Keep the owner inside SQL while other callers reach the same MISS.
	time.Sleep(40 * time.Millisecond)
	beforeRelease := queries.Load()
	release()
	for range callers {
		awaitRetailSignal(t, done)
	}
	require.EqualValues(t, 1, beforeRelease, "concurrent identical directory reads must share the original computation")
	require.EqualValues(t, 1, queries.Load())
}

func TestUnifiedRetailCacheCancelledWaiter(t *testing.T) {
	db, record := retailConcurrencyDB(t)
	entered, release, queries := blockRetailConcurrencyQueries(t, db)
	owner := make(chan struct{})
	go func() {
		unifiedModelRetailRows(context.Background(), "synthetic-image", record, map[string]any{}, nil, t.Name())
		close(owner)
	}()
	awaitRetailSignal(t, entered)
	ctx, cancel := context.WithCancel(context.Background())
	waiter := make(chan struct{})
	started := make(chan struct{})
	go func() {
		close(started)
		unifiedModelRetailRows(ctx, "synthetic-image", record, map[string]any{}, nil, t.Name())
		close(waiter)
	}()
	awaitRetailSignal(t, started)
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case <-waiter:
	case <-time.After(100 * time.Millisecond):
		t.Error("cancelled directory caller remained blocked behind another request")
	}
	release()
	awaitRetailSignal(t, owner)
	awaitRetailSignal(t, waiter)
	require.EqualValues(t, 1, queries.Load(), "cancelled waiter must not enter another SQL/JS computation")
}

func TestUnifiedRetailCacheCancelledOwnerDoesNotPoisonWaiter(t *testing.T) {
	db, record := retailConcurrencyDB(t)
	entered, release, queries := blockRetailConcurrencyQueries(t, db)
	ctx, cancel := context.WithCancel(context.Background())
	owner := make(chan struct{})
	go func() {
		unifiedModelRetailRows(ctx, "synthetic-image", record, map[string]any{}, nil, t.Name())
		close(owner)
	}()
	awaitRetailSignal(t, entered)
	active := make(chan []map[string]any, 1)
	go func() {
		active <- unifiedModelRetailRows(context.Background(), "synthetic-image", record, map[string]any{}, nil, t.Name())
	}()
	cancel()
	select {
	case <-owner:
	case <-time.After(100 * time.Millisecond):
		t.Error("cancelled owner SQL was not bound to the existing request timeout")
	}
	release()
	awaitRetailSignal(t, owner)
	select {
	case rows := <-active:
		require.NotNil(t, rows, "active caller must recompute; cancellation is not a cached empty failure")
	case <-time.After(2 * time.Second):
		t.Fatal("active caller never recovered the cancelled owner slot")
	}
	require.EqualValues(t, 2, queries.Load())
}

func TestUnifiedRetailCacheKeysAndExistingExpiry(t *testing.T) {
	db, record := retailConcurrencyDB(t)
	vip := record.Definition.Routes[0]
	vip.Group = "vip"
	record.Definition.Routes = append(record.Definition.Routes, vip)
	var queries atomic.Int32
	name := "synthetic_retail_count_" + t.Name()
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "channels" {
			queries.Add(1)
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
	for _, input := range []struct {
		model, version string
		groups         []string
	}{
		{"image-a", t.Name(), []string{"default"}},
		{"image-a", t.Name() + "-new", []string{"default"}},
		{"image-a", t.Name(), []string{"vip"}},
		{"image-b", t.Name(), []string{"default"}},
	} {
		unifiedModelRetailRows(context.Background(), input.model, record, map[string]any{}, input.groups, input.version)
	}
	require.EqualValues(t, 4, queries.Load(), "name, configuration version and account groups must remain isolated")
	unifiedModelRetailRows(context.Background(), "image-a", record, map[string]any{}, []string{"default"}, t.Name())
	require.EqualValues(t, 4, queries.Load(), "fresh existing15s entry should be reused")
	modelRetailCache.Lock()
	for key, entry := range modelRetailCache.entries {
		if strings.Contains(key, t.Name()) {
			entry.at = time.Now().Add(-16 * time.Second)
			modelRetailCache.entries[key] = entry
		}
	}
	modelRetailCache.Unlock()
	unifiedModelRetailRows(context.Background(), "image-a", record, map[string]any{}, []string{"default"}, t.Name())
	require.EqualValues(t, 5, queries.Load(), "coalescing must not extend the existing15s cache lifetime")
}

func TestUnifiedRetailCacheDifferentKeysDoNotSerialize(t *testing.T) {
	db, record := retailConcurrencyDB(t)
	entered, release, _ := blockRetailConcurrencyQueries(t, db)
	done := make(chan struct{}, 2)
	for _, version := range []string{t.Name() + "-a", t.Name() + "-b"} {
		go func() {
			unifiedModelRetailRows(context.Background(), "synthetic-image", record, map[string]any{}, nil, version)
			done <- struct{}{}
		}()
	}
	awaitRetailSignal(t, entered)
	awaitRetailSignal(t, entered)
	release()
	awaitRetailSignal(t, done)
	awaitRetailSignal(t, done)
}

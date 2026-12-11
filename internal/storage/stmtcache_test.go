package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// countingDriver counts the statements the cache prepares and the ones it
// finalizes on the driver below it.
type countingDriver struct {
	inner    driver.Driver
	prepares atomic.Int64
	closes   atomic.Int64
}

func (d *countingDriver) live() int64 { return d.prepares.Load() - d.closes.Load() }

func (d *countingDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: conn, d: d}, nil
}

type countingConn struct {
	driver.Conn
	d *countingDriver
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	c.d.prepares.Add(1)
	return &countingStmt{Stmt: stmt, d: c.d}, nil
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func (c *countingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

type countingStmt struct {
	driver.Stmt
	d *countingDriver
}

func (s *countingStmt) Unwrap() driver.Stmt { return s.Stmt }

func (s *countingStmt) Close() error {
	s.d.closes.Add(1)
	return s.Stmt.Close()
}

func (s *countingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}

func (s *countingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

var cacheTestDrivers atomic.Int64

// openCounted opens a database through the cache over a counting driver.
func openCounted(t *testing.T, size int, dsn string) (*sql.DB, *countingDriver) {
	t.Helper()
	raw, err := sql.Open("sqlite", "")
	if err != nil {
		t.Fatal(err)
	}
	inner := raw.Driver()
	_ = raw.Close()
	counting := &countingDriver{inner: inner}
	name := fmt.Sprintf("sqlite-cache-test-%d", cacheTestDrivers.Add(1))
	sql.Register(name, &cacheDriver{inner: counting, size: size})
	db, err := sql.Open(name, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, counting
}

func memoryDSN(t *testing.T) string {
	return "file:" + filepath.Join(t.TempDir(), "cache.sqlite3") + "?_journal_mode=wal&_busy_timeout=5000"
}

// The same text on one connection is prepared once.
func TestStatementIsPreparedOncePerConnection(t *testing.T) {
	db, counting := openCounted(t, stmtCacheSize, memoryDSN(t))
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE t(a INTEGER)`); err != nil {
		t.Fatal(err)
	}
	before := counting.prepares.Load()
	for i := 0; i < 1000; i++ {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM t WHERE a >= ?`, i).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	if got := counting.prepares.Load() - before; got != 1 {
		t.Fatalf("1000 runs prepared %d statements, want 1", got)
	}
	// Executions reuse too.
	before = counting.prepares.Load()
	for i := 0; i < 100; i++ {
		if _, err := db.Exec(`INSERT INTO t(a) VALUES(?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	if got := counting.prepares.Load() - before; got != 1 {
		t.Fatalf("100 inserts prepared %d statements, want 1", got)
	}
}

// 129 distinct texts evict the least recently used one.
func TestCacheIsBoundedAndEvictsTheLeastRecentlyUsed(t *testing.T) {
	db, counting := openCounted(t, stmtCacheSize, memoryDSN(t))
	db.SetMaxOpenConns(1)
	run := func(i int) {
		t.Helper()
		var n int
		if err := db.QueryRow(fmt.Sprintf(`SELECT %d`, i)).Scan(&n); err != nil || n != i {
			t.Fatalf("select %d: %d, %v", i, n, err)
		}
	}
	before := counting.prepares.Load()
	for i := 0; i < stmtCacheSize+1; i++ {
		run(i)
		if live := counting.live(); live > stmtCacheSize {
			t.Fatalf("%d statements cached after text %d, want at most %d", live, i, stmtCacheSize)
		}
	}
	if got := counting.prepares.Load() - before; got != stmtCacheSize+1 {
		t.Fatalf("prepared %d, want %d", got, stmtCacheSize+1)
	}
	// Text 0 was the least recently used: it is parsed again, text 2 is not.
	before = counting.prepares.Load()
	run(2)
	if counting.prepares.Load() != before {
		t.Fatal("a cached text was prepared again")
	}
	run(0)
	if counting.prepares.Load() != before+1 {
		t.Fatal("the evicted text was not prepared again")
	}
	if live := counting.live(); live > stmtCacheSize {
		t.Fatalf("%d statements cached", live)
	}
}

// A text in use is never shared; the second run is separate.
func TestTextInUseIsNeverSharedAndNeverEvictedWhileOpen(t *testing.T) {
	db, counting := openCounted(t, 2, memoryDSN(t))
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE t(a INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		if _, err := db.Exec(`INSERT INTO t(a) VALUES(?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	outer, err := tx.QueryContext(ctx, `SELECT a FROM t ORDER BY a`)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Close()
	var seen []int
	for outer.Next() {
		var a int
		if err := outer.Scan(&a); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, a)
		// The same text while its rows are open, and enough other texts to
		// evict everything idle in a cache of two.
		var inner []int
		rows, err := tx.QueryContext(ctx, `SELECT a FROM t ORDER BY a`)
		if err != nil {
			t.Fatalf("nested run: %v", err)
		}
		for rows.Next() {
			var b int
			if err := rows.Scan(&b); err != nil {
				t.Fatal(err)
			}
			inner = append(inner, b)
		}
		rows.Close()
		if fmt.Sprint(inner) != "[1 2 3]" {
			t.Fatalf("nested rows = %v", inner)
		}
		for k := 0; k < 4; k++ {
			var n int
			if err := tx.QueryRowContext(ctx, fmt.Sprintf(`SELECT %d`, k)).Scan(&n); err != nil {
				t.Fatal(err)
			}
		}
	}
	if fmt.Sprint(seen) != "[1 2 3]" {
		t.Fatalf("outer rows = %v", seen)
	}
	outer.Close()
	if live := counting.live(); live > 2 {
		t.Fatalf("%d statements held with a cache of 2", live)
	}
}

// A finished read holds no snapshot, so a checkpoint completes.
func TestFinishedReadDoesNotHoldBackACheckpoint(t *testing.T) {
	dsn := memoryDSN(t)
	db, _ := openCounted(t, stmtCacheSize, dsn)
	if _, err := db.Exec(`CREATE TABLE t(a INTEGER)`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := db.Exec(`INSERT INTO t(a) VALUES(?)`, i); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM t`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	// A cached read that returned rows and was closed before they were all read.
	rows, err := db.Query(`SELECT a FROM t ORDER BY a`)
	if err != nil {
		t.Fatal(err)
	}
	rows.Next()
	rows.Close()
	if _, err := db.Exec(`INSERT INTO t(a) VALUES(100)`); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	var busy, logFrames, checkpointed int
	if err := other.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		t.Fatal(err)
	}
	if busy != 0 {
		t.Fatalf("checkpoint busy = %d (log %d, done %d)", busy, logFrames, checkpointed)
	}
}

// Errors and schema changes behave as without the cache.
func TestCachedStatementsKeepErrorsAndSeeSchemaChanges(t *testing.T) {
	cachedDB, _ := openCounted(t, stmtCacheSize, memoryDSN(t))
	plain, err := sql.Open("sqlite", memoryDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	for name, db := range map[string]*sql.DB{"cached": cachedDB, "plain": plain} {
		db.SetMaxOpenConns(1)
		if _, err := db.Exec(`CREATE TABLE t(a INTEGER PRIMARY KEY, b TEXT)`); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	errorText := func(db *sql.DB, a int) string {
		_, err := db.Exec(`INSERT INTO t(a, b) VALUES(?, 'x')`, a)
		if err == nil {
			return ""
		}
		return err.Error()
	}
	for _, db := range []*sql.DB{cachedDB, plain} {
		if errorText(db, 1) != "" {
			t.Fatal("first insert failed")
		}
	}
	if got, want := errorText(cachedDB, 1), errorText(plain, 1); got == "" || got != want {
		t.Fatalf("duplicate insert: cached %q, plain %q", got, want)
	}
	if got := errorText(cachedDB, 2); got != "" {
		t.Fatalf("valid run after the failure: %v", got)
	}
	columns := func(db *sql.DB) int {
		rows, err := db.Query(`SELECT * FROM t`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		names, _ := rows.Columns()
		return len(names)
	}
	if columns(cachedDB) != 2 {
		t.Fatal("columns before the change")
	}
	if _, err := cachedDB.Exec(`ALTER TABLE t ADD COLUMN c TEXT`); err != nil {
		t.Fatal(err)
	}
	if got := columns(cachedDB); got != 3 {
		t.Fatalf("select * after ADD COLUMN sees %d columns, want 3", got)
	}
}

// Only a statement the driver retains natively occupies a
// cache slot; a script, or a text with anything after its statement (which the
// driver parses again at every run), runs as before and holds no slot.
func TestOnlyNativelyRetainedStatementsAreCached(t *testing.T) {
	cached := []string{
		`SELECT 42`, `SELECT 42;`, `SELECT 42 -- trailing comment`, `SELECT 42 WHERE ';' = ';'`, `SELECT 1 /* a; b */ + 41`,
		`SELECT 42 AS "a;b";`, "SELECT 42\n",
	}
	// A text with anything after its statement end runs uncached, as before.
	notCached := []string{
		"SELECT 42;\n", `SELECT 42; `, "SELECT 42; -- c", "SELECT 42 ;\n-- c\n/* d */ \n",
		`SELECT 42; SELECT 43`, `SELECT 42;;`, "SELECT 42; -- c\nSELECT 43", `-- only a comment`,
	}
	for _, text := range cached {
		db, counting := openCounted(t, stmtCacheSize, memoryDSN(t))
		db.SetMaxOpenConns(1)
		for i := 0; i < 50; i++ {
			var got int
			if err := db.QueryRow(text).Scan(&got); err != nil || got != 42 {
				t.Fatalf("%q: %d, %v", text, got, err)
			}
		}
		if prepares, live := counting.prepares.Load(), counting.live(); prepares != 1 || live != 1 {
			t.Fatalf("%q: %d prepares, %d held after 50 runs, want 1 and 1", text, prepares, live)
		}
	}
	for _, text := range notCached {
		db, counting := openCounted(t, stmtCacheSize, memoryDSN(t))
		db.SetMaxOpenConns(1)
		for i := 0; i < 5; i++ {
			rows, err := db.Query(text)
			if err != nil {
				t.Fatalf("%q: %v", text, err)
			}
			rows.Close()
		}
		if live := counting.live(); live != 0 {
			t.Fatalf("%q holds %d statements in the cache, want none", text, live)
		}
	}
	// A multi-statement script still runs, and repeatedly.
	db, _ := openCounted(t, stmtCacheSize, memoryDSN(t))
	for i := 0; i < 3; i++ {
		if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS s(a); INSERT INTO s VALUES(1);`); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM s`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("script ran %d times: %v", n, err)
	}
}

// A run that failed leaves no argument bound in the cache: its statement
// is finalized and the next run prepares a fresh one, with the original error.
// The two arms are independent: neither can hide the other.
func TestFailedRunsDoNotReturnABoundStatementToTheCache(t *testing.T) {
	t.Run("missing named argument", func(t *testing.T) {
		db, counting := openCounted(t, stmtCacheSize, memoryDSN(t))
		db.SetMaxOpenConns(1)
		named := `SELECT :a, :b`
		var a, b int
		if err := db.QueryRow(named, sql.Named("a", 7)).Scan(&a, &b); err == nil {
			t.Fatal("the driver accepted a missing named argument: the failed-bind arm is not established")
		}
		if live := counting.live(); live != 0 {
			t.Fatalf("%d statements held after a failed bind", live)
		}
		if err := db.QueryRow(named, sql.Named("a", 1), sql.Named("b", 2)).Scan(&a, &b); err != nil || a != 1 || b != 2 {
			t.Fatalf("run after the failed bind: %d %d %v", a, b, err)
		}
	})
	t.Run("error after the first row", func(t *testing.T) {
		db, counting := openCounted(t, stmtCacheSize, memoryDSN(t))
		db.SetMaxOpenConns(1)
		overflow := `SELECT ? UNION ALL SELECT abs(-9223372036854775807 - 1)`
		failure := func(arg int) error {
			rows, err := db.Query(overflow, arg)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
			}
			scanErr := rows.Err()
			_ = rows.Close()
			return scanErr
		}
		first := failure(1)
		if first == nil {
			t.Fatal("the overflow was not reported: the late-error arm is not established")
		}
		before := counting.prepares.Load()
		if second := failure(2); second == nil || second.Error() != first.Error() {
			t.Fatalf("second failure: %v, want %v", second, first)
		}
		if counting.prepares.Load() == before {
			t.Fatal("the failed statement was reused instead of finalized")
		}
		var a int
		healthy := `SELECT ?`
		for i := 0; i < 10; i++ {
			if err := db.QueryRow(healthy, i).Scan(&a); err != nil || a != i {
				t.Fatalf("healthy run: %d %v", a, err)
			}
		}
		before = counting.prepares.Load()
		if err := db.QueryRow(healthy, 11).Scan(&a); err != nil || counting.prepares.Load() != before {
			t.Fatalf("healthy statement was prepared again: %v", err)
		}
	})
}

// Closing finalizes everything; the store closes cleanly.
func TestCloseFinalizesEveryCachedStatement(t *testing.T) {
	db, counting := openCounted(t, stmtCacheSize, memoryDSN(t))
	for i := 0; i < 20; i++ {
		var n int
		if err := db.QueryRow(fmt.Sprintf(`SELECT %d`, i)).Scan(&n); err != nil {
			t.Fatal(err)
		}
	}
	if counting.live() == 0 {
		t.Fatal("nothing cached")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if live := counting.live(); live != 0 {
		t.Fatalf("%d statements not finalized after Close", live)
	}
	store := openTestStore(t, testProjectA, filepath.Join(t.TempDir(), "nested", "room.sqlite3"))
	for i := 0; i < 10; i++ {
		var id string
		if err := store.DB().QueryRow(`SELECT project_id FROM project_metadata WHERE singleton = ?`, 1).Scan(&id); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}
}

// Concurrent use, same and different texts, over several connections.
func TestCacheUnderConcurrentUse(t *testing.T) {
	db, _ := openCounted(t, 4, memoryDSN(t))
	db.SetMaxOpenConns(8)
	if _, err := db.Exec(`CREATE TABLE t(a INTEGER)`); err != nil {
		t.Fatal(err)
	}
	// SQLite allows one writer at a time. The cache has no writer queue,
	// so the fixture serializes its INSERT calls.
	var writes sync.Mutex
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				switch i % 3 {
				case 0:
					writes.Lock()
					_, err := db.Exec(`INSERT INTO t(a) VALUES(?)`, g)
					writes.Unlock()
					if err != nil {
						errs <- err
						return
					}
				case 1:
					rows, err := db.Query(`SELECT a FROM t WHERE a = ? LIMIT 5`, g)
					if err != nil {
						errs <- err
						return
					}
					for rows.Next() {
						var a int
						if err := rows.Scan(&a); err != nil || a != g {
							errs <- fmt.Errorf("goroutine %d read %d: %v", g, a, err)
							rows.Close()
							return
						}
					}
					rows.Close()
				default:
					var n int
					if err := db.QueryRow(fmt.Sprintf(`SELECT %d + ?`, i%7), g).Scan(&n); err != nil || n != i%7+g {
						errs <- fmt.Errorf("goroutine %d: %d, %v", g, n, err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// The pinned driver shows whether it holds a native statement (nativelyPrepared
// reads it): a failure here means the driver changed and the cache would stop caching.
func TestDriverShowsWhetherItHoldsANativeStatement(t *testing.T) {
	raw, err := sql.Open("sqlite", memoryDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	conn, err := raw.Driver().Open(memoryDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for text, want := range map[string]bool{"SELECT 1": true, "SELECT 1;": true, "SELECT 1;\n": false, "SELECT 1; SELECT 2": false, "-- c": false} {
		stmt, err := conn.Prepare(text)
		if err != nil {
			t.Fatal(err)
		}
		if got := nativelyPrepared(stmt); got != want {
			t.Fatalf("%q: nativelyPrepared = %v, want %v", text, got, want)
		}
		_ = stmt.Close()
	}
}

// Results and errors are those of the driver without the cache, for
// texts whose tail or lexing is unusual.
func TestCachedResultsAndErrorsMatchPlainSQLite(t *testing.T) {
	cachedDB, _ := openCounted(t, stmtCacheSize, memoryDSN(t))
	plainDB, err := sql.Open("sqlite", memoryDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	defer plainDB.Close()
	for _, db := range []*sql.DB{cachedDB, plainDB} {
		db.SetMaxOpenConns(1)
	}
	type probe struct {
		text string
		args []any
	}
	run := func(db *sql.DB, p probe) string {
		rows, err := db.Query(p.text, p.args...)
		if err != nil {
			return "error: " + err.Error()
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v any
			if err := rows.Scan(&v); err != nil {
				return "scan: " + err.Error()
			}
			out = append(out, fmt.Sprint(v))
		}
		if err := rows.Err(); err != nil {
			return "error: " + err.Error()
		}
		return fmt.Sprint(out)
	}
	for _, p := range []probe{
		{text: "SELECT 42;\v"},
		{text: "SELECT 42;\n"},
		{text: "SELECT 42; -- c"},
		{text: "SELECT 42; /* c */"},
		{text: "SELECT 42; /* unterminated"},
		{text: "SELECT 42; \u00a0"},
		{text: "SELECT $x(;--tail)", args: []any{sql.Named("x(;--tail)", 42)}},
		{text: "SELECT $x(;--tail);\n", args: []any{sql.Named("x(;--tail)", 42)}},
		{text: "SELECT 42; SELECT 43"},
		{text: "SELECT 42 WHERE ';' = ';';\n"},
		{text: "SELECT 42 AS [a;b];\n"},
		{text: "SELECT 1; -- c\nSELECT 2"},
	} {
		for pass := 0; pass < 2; pass++ { // the second run is the cached one
			if got, want := run(cachedDB, p), run(plainDB, p); got != want {
				t.Fatalf("%q (pass %d): cached %q, plain %q", p.text, pass, got, want)
			}
		}
	}
}

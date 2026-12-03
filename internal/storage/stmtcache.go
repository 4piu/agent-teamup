package storage

import (
	"container/list"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"reflect"
	"sync"

	"modernc.org/sqlite"
)

// stmtCacheSize is how many prepared statements one connection keeps: twice
// the 54 distinct texts the room ran across all 13 profiled actions (AT-453),
// so an eviction costs one parse and the room holds at most
// maxOpenConns * stmtCacheSize statements.
const stmtCacheSize = 128

// cachedDriverName is the name the room's storage opens its database under.
const cachedDriverName = "sqlite-cached"

func init() {
	// The registered SQLite driver is taken as it is, so everything it carries
	// reaches the connections the cache wraps.
	db, err := sql.Open("sqlite", "")
	if err != nil {
		panic("storage: the sqlite driver is not registered: " + err.Error())
	}
	inner := db.Driver()
	_ = db.Close()
	sql.Register(cachedDriverName, &cacheDriver{inner: inner, size: stmtCacheSize})
}

// cacheDriver wraps a driver so each connection reuses the statements it has
// already prepared, keyed by SQL text (AT-471).
type cacheDriver struct {
	inner driver.Driver
	size  int
}

func (d *cacheDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.inner.Open(name)
	if err != nil {
		return nil, err
	}
	return &cacheConn{Conn: conn, size: d.size, entries: map[string]*list.Element{}, order: list.New()}, nil
}

// cacheEntry is one prepared statement of a connection. inUse is set from the
// run's start until its rows are closed or its exec is done: a statement in
// use is never handed out a second time and never finalized by eviction.
type cacheEntry struct {
	text  string
	stmt  driver.Stmt
	inUse bool
}

// cacheConn is a connection with its statement cache. database/sql serializes
// the calls on one connection, and closes rows under the same lock; mu only
// keeps the cache consistent for the race detector and for a late Rows.Close.
type cacheConn struct {
	driver.Conn
	size int

	mu      sync.Mutex
	entries map[string]*list.Element // text -> *cacheEntry, in order
	order   *list.List               // most recently used first
	closed  bool
}

// nativelyPrepared reports whether the driver holds a native statement for
// stmt, the single statements it reuses (PS-5): for a script, a comment, or a
// text with anything after its statement the driver keeps only the text and
// parses again on every run, so such a statement is never worth a cache slot.
// A driver that doesn't show it is treated as not caching: the room then runs
// as before, and the regression cases fail.
func nativelyPrepared(stmt driver.Stmt) bool {
	// A driver wrapped for counting or tracing says what it wraps.
	for {
		wrapper, ok := stmt.(interface{ Unwrap() driver.Stmt })
		if !ok {
			break
		}
		stmt = wrapper.Unwrap()
	}
	value := reflect.ValueOf(stmt)
	for value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface {
		value = value.Elem()
	}
	if value.Kind() != reflect.Struct {
		return false
	}
	handle := value.FieldByName("pstmt")
	return handle.IsValid() && handle.CanUint() && handle.Uint() != 0
}

// acquire returns a prepared statement for the text and whether it is a
// separate, one-run statement (PS-3) that release finalizes.
func (c *cacheConn) acquire(ctx context.Context, query string) (entry *cacheEntry, temp bool, err error) {
	c.mu.Lock()
	if element, ok := c.entries[query]; ok {
		entry = element.Value.(*cacheEntry)
		if !entry.inUse {
			entry.inUse = true
			c.order.MoveToFront(element)
			c.mu.Unlock()
			return entry, false, nil
		}
		c.mu.Unlock()
		stmt, err := c.prepare(ctx, query)
		if err != nil {
			return nil, false, err
		}
		return &cacheEntry{text: query, stmt: stmt, inUse: true}, true, nil
	}
	c.mu.Unlock()
	stmt, err := c.prepare(ctx, query)
	if err != nil {
		return nil, false, err
	}
	entry = &cacheEntry{text: query, stmt: stmt, inUse: true}
	if !nativelyPrepared(stmt) {
		return entry, true, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return entry, true, nil
	}
	// Make room: finalize the least recently used statement that is idle.
	for c.order.Len() >= c.size {
		var victim *list.Element
		for element := c.order.Back(); element != nil; element = element.Prev() {
			if !element.Value.(*cacheEntry).inUse {
				victim = element
				break
			}
		}
		if victim == nil {
			return entry, true, nil // every cached statement is in use: this run is one-off
		}
		c.order.Remove(victim)
		old := victim.Value.(*cacheEntry)
		delete(c.entries, old.text)
		_ = old.stmt.Close()
	}
	c.entries[query] = c.order.PushFront(entry)
	return entry, false, nil
}

func (c *cacheConn) prepare(ctx context.Context, query string) (driver.Stmt, error) {
	if preparer, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return preparer.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

// release ends a run: the statement goes back to the cache idle, or, when it
// was a one-off, is finalized (PS-3, PS-4). The driver resets it and clears
// its arguments when the run's rows are closed or its exec is done.
//
// A run that failed doesn't go back: the driver can leave arguments bound
// after a failed bind or a failed rows close, and a cached statement must hold
// none from an earlier run (PS-4). It is finalized and leaves the cache; the
// run's own error is what the caller sees.
func (c *cacheConn) release(entry *cacheEntry, temp, failed bool) {
	if temp {
		_ = entry.stmt.Close()
		return
	}
	c.mu.Lock()
	if failed {
		if element, ok := c.entries[entry.text]; ok && element.Value.(*cacheEntry) == entry {
			c.order.Remove(element)
			delete(c.entries, entry.text)
		}
		c.mu.Unlock()
		_ = entry.stmt.Close()
		return
	}
	entry.inUse = false
	c.mu.Unlock()
}

func (c *cacheConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	entry, temp, err := c.acquire(ctx, query)
	if err != nil {
		return nil, err
	}
	run, ok := entry.stmt.(driver.StmtQueryContext)
	if !ok {
		c.release(entry, true, false)
		return nil, driver.ErrSkip
	}
	rows, err := run.QueryContext(ctx, args)
	if err != nil {
		c.release(entry, temp, true)
		return nil, err
	}
	return &cacheRows{Rows: rows, release: func(failed bool) { c.release(entry, temp, failed) }}, nil
}

func (c *cacheConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	entry, temp, err := c.acquire(ctx, query)
	if err != nil {
		return nil, err
	}
	run, ok := entry.stmt.(driver.StmtExecContext)
	if !ok {
		c.release(entry, true, false)
		return nil, driver.ErrSkip
	}
	result, err := run.ExecContext(ctx, args)
	c.release(entry, temp, false)
	return result, err
}

func (c *cacheConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.prepare(ctx, query)
}

func (c *cacheConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if beginner, ok := c.Conn.(driver.ConnBeginTx); ok {
		return beginner.BeginTx(ctx, opts)
	}
	return c.Conn.Begin()
}

func (c *cacheConn) Ping(ctx context.Context) error {
	if pinger, ok := c.Conn.(driver.Pinger); ok {
		return pinger.Ping(ctx)
	}
	return nil
}

func (c *cacheConn) ResetSession(ctx context.Context) error {
	if resetter, ok := c.Conn.(driver.SessionResetter); ok {
		return resetter.ResetSession(ctx)
	}
	return nil
}

func (c *cacheConn) IsValid() bool {
	if validator, ok := c.Conn.(driver.Validator); ok {
		return validator.IsValid()
	}
	return true
}

func (c *cacheConn) CheckNamedValue(nv *driver.NamedValue) error {
	if checker, ok := c.Conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

// NewBackup exposes the driver's online backup (backup.go).
func (c *cacheConn) NewBackup(destination string) (*sqlite.Backup, error) {
	backuper, ok := c.Conn.(sqliteBackuper)
	if !ok {
		return nil, errors.New("SQLite driver does not expose online backup")
	}
	return backuper.NewBackup(destination)
}

// Close finalizes every cached statement, then closes the connection (PS-7).
func (c *cacheConn) Close() error {
	c.mu.Lock()
	c.closed = true
	var first error
	for element := c.order.Front(); element != nil; element = element.Next() {
		if err := element.Value.(*cacheEntry).stmt.Close(); err != nil && first == nil {
			first = err
		}
	}
	c.entries = map[string]*list.Element{}
	c.order.Init()
	c.mu.Unlock()
	if err := c.Conn.Close(); err != nil {
		return err
	}
	return first
}

// cacheRows hands the statement back when the rows are closed.
type cacheRows struct {
	driver.Rows
	release func(failed bool)
	once    sync.Once
}

func (r *cacheRows) Close() error {
	err := r.Rows.Close()
	r.once.Do(func() { r.release(err != nil) })
	return err
}

func (r *cacheRows) ColumnTypeDatabaseTypeName(index int) string {
	if rows, ok := r.Rows.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return rows.ColumnTypeDatabaseTypeName(index)
	}
	return ""
}

func (r *cacheRows) ColumnTypeLength(index int) (int64, bool) {
	if rows, ok := r.Rows.(driver.RowsColumnTypeLength); ok {
		return rows.ColumnTypeLength(index)
	}
	return 0, false
}

func (r *cacheRows) ColumnTypeNullable(index int) (bool, bool) {
	if rows, ok := r.Rows.(driver.RowsColumnTypeNullable); ok {
		return rows.ColumnTypeNullable(index)
	}
	return false, false
}

func (r *cacheRows) ColumnTypePrecisionScale(index int) (int64, int64, bool) {
	if rows, ok := r.Rows.(driver.RowsColumnTypePrecisionScale); ok {
		return rows.ColumnTypePrecisionScale(index)
	}
	return 0, 0, false
}

func (r *cacheRows) ColumnTypeScanType(index int) reflect.Type {
	if rows, ok := r.Rows.(driver.RowsColumnTypeScanType); ok {
		return rows.ColumnTypeScanType(index)
	}
	return reflect.TypeOf(new(any)).Elem()
}

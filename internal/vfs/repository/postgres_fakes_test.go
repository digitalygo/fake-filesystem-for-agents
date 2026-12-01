package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/digitalygo/fake-filesystem-for-agents/internal/vfs/domain"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var testTime = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

type fakeRow struct {
	vals []any
	err  error
}

func (r *fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if r.vals == nil {
		return fmt.Errorf("no rows in result set")
	}
	for i, d := range dest {
		if i >= len(r.vals) {
			break
		}
		switch dp := d.(type) {
		case *string:
			if r.vals[i] != nil {
				*dp = r.vals[i].(string)
			}
		case **string:
			if r.vals[i] != nil {
				s := r.vals[i].(string)
				*dp = &s
			}
		case *[]string:
			if r.vals[i] != nil {
				*dp = r.vals[i].([]string)
			}
		case *domain.NodeKind:
			*dp = domain.NodeKind(r.vals[i].(string))
		case *time.Time:
			*dp = r.vals[i].(time.Time)
		case *int64:
			*dp = r.vals[i].(int64)
		case *int32:
			*dp = r.vals[i].(int32)
		case *bool:
			*dp = r.vals[i].(bool)
		}
	}
	return nil
}

type fakeRows struct {
	rows [][]any
	idx  int
	err  error
	tag  pgconn.CommandTag
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return r.err }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return r.tag }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }

func (r *fakeRows) Next() bool {
	r.idx++
	return r.idx <= len(r.rows)
}

func (r *fakeRows) Scan(dest ...any) error {
	if r.idx < 1 || r.idx > len(r.rows) {
		return fmt.Errorf("scan past end of rows")
	}
	row := r.rows[r.idx-1]
	for i, d := range dest {
		if i >= len(row) {
			break
		}
		switch dp := d.(type) {
		case *string:
			if row[i] != nil {
				*dp = row[i].(string)
			}
		case **string:
			if row[i] != nil {
				s := row[i].(string)
				*dp = &s
			}
		case *time.Time:
			*dp = row[i].(time.Time)
		case *int64:
			*dp = row[i].(int64)
		case *domain.NodeKind:
			if row[i] != nil {
				*dp = domain.NodeKind(row[i].(string))
			}
		}
	}
	return nil
}

func (r *fakeRows) Values() ([]any, error) {
	if r.idx < 1 || r.idx > len(r.rows) {
		return nil, fmt.Errorf("no row")
	}
	return r.rows[r.idx-1], nil
}

func (r *fakeRows) RawValues() [][]byte { return nil }

type fakeQuerier struct {
	queryRowVals [][]any
	queryRowErrs []error
	queryRows    [][][]any
	queryErrs    []error
	queryRowsErr error
	execTags     []pgconn.CommandTag
	execErrs     []error

	queryRowCalls int
	queryCalls    int
	execCalls     int

	lastQueryRowSQL  string
	lastQueryRowArgs []any
	lastQuerySQL     string
	lastExecSQL      string
}

func (q *fakeQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.lastQueryRowSQL = sql
	q.lastQueryRowArgs = args
	var vals []any
	var ferr error
	if q.queryRowCalls < len(q.queryRowErrs) {
		ferr = q.queryRowErrs[q.queryRowCalls]
	}
	if ferr == nil && q.queryRowCalls < len(q.queryRowVals) {
		vals = q.queryRowVals[q.queryRowCalls]
	}
	q.queryRowCalls++
	if ferr != nil {
		return &fakeRow{err: ferr}
	}
	return &fakeRow{vals: vals}
}

func (q *fakeQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.lastQuerySQL = sql
	if q.queryCalls < len(q.queryErrs) {
		ferr := q.queryErrs[q.queryCalls]
		q.queryCalls++
		if ferr != nil {
			return nil, ferr
		}
	}
	var rows [][]any
	if q.queryCalls < len(q.queryRows) {
		rows = q.queryRows[q.queryCalls]
	}
	q.queryCalls++
	return &fakeRows{rows: rows, err: q.queryRowsErr}, nil
}

func (q *fakeQuerier) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	q.lastExecSQL = sql
	call := q.execCalls
	q.execCalls++
	if call < len(q.execErrs) && q.execErrs[call] != nil {
		return pgconn.NewCommandTag(""), q.execErrs[call]
	}
	if call < len(q.execTags) {
		return q.execTags[call], nil
	}
	return pgconn.NewCommandTag("SELECT 0"), nil
}

func makeRepo(q querier) *postgresRepo {
	return &postgresRepo{q: q}
}

func scanValues(kind domain.NodeKind, name string, path string, pathTree string) []any {
	return []any{
		"uuid-1",
		"parent-uuid",
		name,
		path,
		pathTree,
		string(kind),
		"",
		nil,
		int64(0),
		"text/plain",
		nil,
		testTime,
		testTime,
	}
}

func dirScan(name, path string) []any {
	return scanValues(domain.KindDirectory, name, path, "root")
}

func fileScan(name, path string) []any {
	return scanValues(domain.KindFile, name, path, "root")
}

func dirScanWithTree(name, path, pathTree string) []any {
	return scanValues(domain.KindDirectory, name, path, pathTree)
}

func newNode(path string, kind domain.NodeKind) *VFSNode {
	return &VFSNode{
		AbsolutePath: path,
		Kind:         kind,
		ContentText:  "hello",
		SizeBytes:    5,
	}
}

func blobRec(key string) *BlobRecord {
	return &BlobRecord{
		StorageKey: key,
		SizeBytes:  42,
		MIMEType:   "text/plain",
	}
}

func assertPanic(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic")
		}
	}()
	fn()
}

func TestPing_NilPool(t *testing.T) {
	t.Parallel()
	r := &postgresRepo{q: &fakeQuerier{}}
	err := r.Ping(context.Background())
	if err == nil {
		t.Fatal("expected error from nil pool Ping")
	}
}

func TestRoot(t *testing.T) {
	t.Parallel()
	q := &fakeQuerier{
		queryRowVals: [][]any{
			dirScan("node", "/node"),
		},
	}
	r := makeRepo(q)
	node, err := r.Root(context.Background())
	if err != nil {
		t.Fatalf("Root failed: %v", err)
	}
	if node.Kind != domain.KindDirectory {
		t.Errorf("expected directory kind, got %q", node.Kind)
	}
}

func TestStrToUUID_Nil(t *testing.T) {
	t.Parallel()
	if strToUUID(nil) != nil {
		t.Error("expected nil for nil input")
	}
}

func TestStrToUUID_Empty(t *testing.T) {
	t.Parallel()
	v := ""
	if strToUUID(&v) != nil {
		t.Error("expected nil for empty string")
	}
}

func TestStrToUUID_Value(t *testing.T) {
	t.Parallel()
	v := "abc"
	if strToUUID(&v) != "abc" {
		t.Error("expected string value")
	}
}

func TestEncChecksum_Empty(t *testing.T) {
	t.Parallel()
	if encChecksum("") != nil {
		t.Error("expected nil for empty checksum")
	}
}

func TestEncChecksum_Value(t *testing.T) {
	t.Parallel()
	result := encChecksum("abc")
	if result == nil {
		t.Fatal("expected non-nil for non-empty checksum")
	}
	b, ok := result.([]byte)
	if !ok {
		t.Fatal("expected []byte result")
	}
	if string(b) != "abc" {
		t.Errorf("expected abc, got %s", string(b))
	}
}

func TestIsNoRows_Match(t *testing.T) {
	t.Parallel()
	if !isNoRows(fmt.Errorf("no rows in result set")) {
		t.Error("expected true for no rows error")
	}
}

func TestIsNoRows_NoMatch(t *testing.T) {
	t.Parallel()
	if isNoRows(fmt.Errorf("other error")) {
		t.Error("expected false for other error")
	}
}

func TestIsNoRows_Nil(t *testing.T) {
	t.Parallel()
	if isNoRows(nil) {
		t.Error("expected false for nil")
	}
}

func TestPing_Success(t *testing.T) {
	// Ping with a real Pool pointer can't be tested in unit tests (needs real DB).
	// This path is covered by feature tests.
}

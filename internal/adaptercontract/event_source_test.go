package adaptercontract_test

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/zufardhiyaulhaq/runtime-manager/internal/adaptercontract"
)

// The contract names each event type that the code writes, and no other one.
// This test reads the source, so a new event with no test of its own shows
// here too.
func TestEventTypesMatchSource(t *testing.T) {
	written := map[string]bool{}
	add := func(types []string, err error) {
		t.Helper()
		if err != nil {
			t.Error(err)
		}
		for _, typ := range types {
			written[typ] = true
		}
	}

	files, err := filepath.Glob("../store/migrations/*.sql") // sorted, so in the order in which they run
	if err != nil || len(files) == 0 {
		t.Fatalf("%d migrations, err %v", len(files), err)
	}
	var sql strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		sql.Write(b)
		sql.WriteString("\n")
	}
	add(sqlEventTypes(sql.String()))

	for _, dir := range []string{"../../internal", "../../pkg"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			add(goEventTypes(filepath.ToSlash(path), src))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	types, err := adaptercontract.EventTypes()
	if err != nil {
		t.Fatal(err)
	}
	// Only the command adapter-check sends adapter.check.
	types = slices.DeleteFunc(types, func(typ string) bool { return typ == "adapter.check" })
	for _, typ := range types {
		if !written[typ] {
			t.Errorf("events.yaml names the type %s, but nothing writes it", typ)
		}
	}
	for _, typ := range slices.Sorted(maps.Keys(written)) {
		if !slices.Contains(types, typ) {
			t.Errorf("runtime-manager writes the event type %s, but events.yaml does not name it", typ)
		}
	}
}

var (
	sqlComment  = regexp.MustCompile(`--[^\n]*`)
	sqlFunction = regexp.MustCompile(`(?is)CREATE\s+(?:OR\s+REPLACE\s+)?FUNCTION\s+(\w+)\s*\(.*?\$\$(.*?)\$\$`)
	sqlInsert   = regexp.MustCompile(`(?i)INSERT\s+INTO\s+events\b`)
	sqlType     = regexp.MustCompile(`(?is)^INSERT\s+INTO\s+events\s*\(\s*type\s*,[^)]*\)\s*VALUES\s*\(\s*(.*)`)
	sqlLiteral  = regexp.MustCompile(`^'([^']*)'\s*,`)
	sqlState    = regexp.MustCompile(`(?i)^'([^']*)'\s*\|\|\s*lower\(NEW\.state\)\s*,`)
	sqlCase     = regexp.MustCompile(`(?is)^CASE\b(.*?)\bEND\s*,`)
	sqlResult   = regexp.MustCompile(`(?i)\b(?:THEN|ELSE)\s+(?:'([^']*)')?`)
	sqlStates   = regexp.MustCompile(`(?is)CREATE\s+TABLE\s+operations\s*\(.*?CHECK\s*\(\s*state\s+IN\s*\(([^)]*)\)`)
	sqlQuoted   = regexp.MustCompile(`'([^']*)'`)
)

// sqlEventTypes gives the event types that the migrations write. A function
// that a later migration replaces counts only in its last form. A type that it
// cannot read is an error, so no type can hide.
func sqlEventTypes(sql string) ([]string, error) {
	sql = sqlComment.ReplaceAllString(sql, "")
	bodies := map[string]string{"": sqlFunction.ReplaceAllString(sql, "")}
	for _, m := range sqlFunction.FindAllStringSubmatch(sql, -1) {
		bodies[m[1]] = m[2]
	}
	var out []string
	var errs []error
	for name, body := range bodies {
		for _, at := range sqlInsert.FindAllStringIndex(body, -1) {
			types, ok := sqlInsertTypes(body[at[0]:], sql)
			if !ok {
				errs = append(errs, fmt.Errorf("migrations, function %q: this test cannot read the event type of an INSERT INTO events; use a literal, or teach the test the new form", name))
			}
			out = append(out, types...)
		}
	}
	return out, errors.Join(errs...)
}

// sqlInsertTypes reads the type of the INSERT statement at the start of stmt.
func sqlInsertTypes(stmt, all string) (types []string, ok bool) {
	m := sqlType.FindStringSubmatch(stmt)
	if m == nil {
		return nil, false
	}
	if lit := sqlLiteral.FindStringSubmatch(m[1]); lit != nil {
		return []string{lit[1]}, true
	}
	if pre := sqlState.FindStringSubmatch(m[1]); pre != nil {
		states := sqlStates.FindStringSubmatch(all)
		// A later change of the CHECK needs a look at this test.
		if states == nil || strings.Contains(all, "operations_state_check") {
			return nil, false
		}
		for _, s := range sqlQuoted.FindAllStringSubmatch(states[1], -1) {
			types = append(types, pre[1]+strings.ToLower(s[1]))
		}
		return types, len(types) > 0
	}
	c := sqlCase.FindStringSubmatch(m[1])
	if c == nil {
		return nil, false
	}
	for _, r := range sqlResult.FindAllStringSubmatch(c[1], -1) {
		if r[1] == "" {
			return nil, false
		}
		types = append(types, r[1])
	}
	return types, len(types) > 0
}

// eventWriter is the only Go file that may insert into the table events.
const eventWriter = "internal/store/events.go"

// goEventTypes gives the event types that a Go file writes with
// (*store.Tx).Event. A type that is not a string literal is an error.
func goEventTypes(path string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []string
	var errs []error
	ast.Inspect(file, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && sqlInsert.MatchString(lit.Value) && !strings.HasSuffix(path, eventWriter) {
			errs = append(errs, fmt.Errorf("%s: write an event with (*store.Tx).Event, not with INSERT INTO events", fset.Position(lit.Pos())))
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "Event" {
			return true
		}
		if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if typ, err := strconv.Unquote(lit.Value); err == nil {
				out = append(out, typ)
				return true
			}
		}
		errs = append(errs, fmt.Errorf("%s: the event type given to .Event( is not a string literal, so no test can compare it with events.yaml; use a literal", fset.Position(call.Pos())))
		return true
	})
	return out, errors.Join(errs...)
}

// What TestEventTypesMatchSource cannot read is an error, not a gap.
func TestEventSourceReaders(t *testing.T) {
	const table = "CREATE TABLE operations (state text CHECK (state IN ('RUNNING', 'FAILED')));\n"
	insert := func(typ string) string {
		return "INSERT INTO events (type, subject_kind, subject_key, data)\n VALUES (" + typ + ", 'k', NEW.name, '{}');"
	}
	fn := func(name, body string) string {
		return "CREATE OR REPLACE FUNCTION " + name + "() RETURNS trigger LANGUAGE plpgsql AS $$\nBEGIN\n" + body + "\nEND;\n$$;\n"
	}
	for _, c := range []struct {
		name, sql string
		want      []string
		ok        bool
	}{
		{"literal", fn("f", insert("'a.b'")), []string{"a.b"}, true},
		{"no function", insert("'a.b'"), []string{"a.b"}, true},
		{"states", table + fn("f", insert("'operation.' || lower(NEW.state)")), []string{"operation.failed", "operation.running"}, true},
		{"states with no table", fn("f", insert("'operation.' || lower(NEW.state)")), nil, false},
		{"case", fn("f", insert("CASE WHEN NEW.x IS NULL THEN 'a.off' ELSE 'a.on' END")), []string{"a.off", "a.on"}, true},
		{"case with a column", fn("f", insert("CASE WHEN NEW.x IS NULL THEN 'a.off' ELSE NEW.typ END")), nil, false},
		{"column", fn("f", insert("NEW.typ")), nil, false},
		{"select", "INSERT INTO events (type) SELECT 'a.b'", nil, false},
		{"replaced", fn("f", insert("'a.old'")) + fn("f", insert("'a.new'")), []string{"a.new"}, true},
		{"comment", "-- INSERT INTO events\n", nil, true},
		{"another table", "INSERT INTO event_deliveries (event_id) VALUES ('x');", nil, true},
	} {
		got, err := sqlEventTypes(c.sql)
		slices.Sort(got)
		if (err == nil) != c.ok || !slices.Equal(got, c.want) {
			t.Errorf("SQL, %s: types %v, err %v; want %v, ok = %v", c.name, got, err, c.want, c.ok)
		}
	}
	for _, c := range []struct {
		name, code string
		want       []string
		ok         bool
	}{
		{"literal", `tx.Event("a.b", "k", "x", nil)`, []string{"a.b"}, true},
		{"variable", `tx.Event(typ, "k", "x", nil)`, nil, false},
		{"joined", `tx.Event("a."+state, "k", "x", nil)`, nil, false},
		{"raw insert", `tx.Exec("INSERT INTO events (type) VALUES ('a.b')")`, nil, false},
	} {
		got, err := goEventTypes("internal/x/x.go", []byte("package x\nfunc f() { "+c.code+" }\n"))
		if (err == nil) != c.ok || !slices.Equal(got, c.want) {
			t.Errorf("Go, %s: types %v, err %v; want %v, ok = %v", c.name, got, err, c.want, c.ok)
		}
	}
}

package store

import (
	"strings"
	"testing"
)

// P49: migrations marked `-- migrate:split` must be executed statement by
// statement, so the splitter has to respect quotes, dollar blocks and comments.
func TestSplitSQLStatements(t *testing.T) {
	t.Run("simple statements", func(t *testing.T) {
		got := splitSQLStatements("SELECT 1;\nSELECT 2;\n")
		if len(got) != 2 || !strings.Contains(got[0], "SELECT 1") || !strings.Contains(got[1], "SELECT 2") {
			t.Fatalf("unexpected split: %#v", got)
		}
	})

	t.Run("semicolon inside string literal", func(t *testing.T) {
		got := splitSQLStatements("INSERT INTO t VALUES ('a;b');\nSELECT 1;")
		if len(got) != 2 {
			t.Fatalf("literal semicolon should not split: %#v", got)
		}
		if !strings.Contains(got[0], "'a;b'") {
			t.Fatalf("literal mangled: %q", got[0])
		}
	})

	t.Run("escaped quote", func(t *testing.T) {
		got := splitSQLStatements("SELECT 'it''s; fine';SELECT 2;")
		if len(got) != 2 {
			t.Fatalf("escaped quote handling: %#v", got)
		}
	})

	t.Run("dollar quoted function body", func(t *testing.T) {
		sql := `CREATE FUNCTION f() RETURNS void LANGUAGE plpgsql AS $$ BEGIN PERFORM 1; PERFORM 2; END; $$;
SELECT f();`
		got := splitSQLStatements(sql)
		if len(got) != 2 {
			t.Fatalf("dollar block should be one statement: %#v", got)
		}
		if !strings.Contains(got[0], "PERFORM 1; PERFORM 2;") {
			t.Fatalf("function body mangled: %q", got[0])
		}
	})

	t.Run("named dollar tag", func(t *testing.T) {
		sql := "DO $fn$ BEGIN EXECUTE 'SELECT 1;'; END $fn$;\nSELECT 2;"
		got := splitSQLStatements(sql)
		if len(got) != 2 {
			t.Fatalf("named dollar tag: %#v", got)
		}
	})

	t.Run("line comment", func(t *testing.T) {
		sql := "SELECT 1; -- comment; with semicolon\nSELECT 2;"
		got := splitSQLStatements(sql)
		if len(got) != 2 {
			t.Fatalf("comment handling: %#v", got)
		}
	})

	t.Run("trailing statement without semicolon", func(t *testing.T) {
		got := splitSQLStatements("SELECT 1;\nSELECT 2")
		if len(got) != 2 {
			t.Fatalf("trailing statement dropped: %#v", got)
		}
	})

	t.Run("real partitioning migration", func(t *testing.T) {
		body, err := migrationFiles.ReadFile("migrations/019_p49_events_partition.sql")
		if err != nil {
			t.Fatalf("read migration: %v", err)
		}
		statements := splitSQLStatements(string(body))
		if len(statements) < 100 {
			t.Fatalf("expected the partition DDL to expand into many statements, got %d", len(statements))
		}
		partitions := 0
		for _, statement := range statements {
			if strings.Contains(statement, "PARTITION OF events") {
				partitions++
			}
		}
		if partitions < 100 {
			t.Fatalf("expected >=100 partition statements, got %d", partitions)
		}
	})
}

package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func TestTopTables(t *testing.T) {
	for _, limit := range []int{0, 1, 2, 10} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			tables := []tableSize{
				{database: "example", name: "table_small", data: 1_000_000},
				{database: "example", name: "table_large", data: 3_000_000},
				{database: "other", name: "table_middle", data: 2_000_000},
			}
			var output bytes.Buffer
			if err := printReport(&output, tables, true, limit); err != nil {
				t.Fatal(err)
			}
			text := output.String()
			detail := strings.SplitN(text, "TABLE DETAIL", 2)[1]
			count := 3
			if limit > 0 && limit < count {
				count = limit
			}
			if !strings.Contains(detail, fmt.Sprintf("Showing %d of 3 tables", count)) {
				t.Fatal("incorrect displayed count")
			}
			for i, name := range []string{"table_large", "table_middle", "table_small"} {
				if strings.Contains(detail, name) != (i < count) {
					t.Fatalf("incorrect visibility for %s", name)
				}
			}
			if !strings.Contains(text, "2 databases, 3 tables. Total: 6.00 MB") {
				t.Fatal("table limit must not change overall totals")
			}
		})
	}
}

func TestNegativeTop(t *testing.T) {
	var output bytes.Buffer
	err := run(strings.NewReader(""), &output, "-top", "-1")
	if err == nil || !strings.Contains(err.Error(), "-top must be") {
		t.Fatal("negative limits must be rejected before connecting")
	}
}

func TestBuildSizeQuery(t *testing.T) {
	query, args := buildSizeQuery("")
	if query != sizeQuery || len(args) != 0 {
		t.Fatal("default query should include all non-system databases")
	}
	for _, name := range []string{"example", "database with spaces", "test' OR 1=1 --"} {
		query, args := buildSizeQuery(name)
		if query != sizeQuery+"\n  AND TABLE_SCHEMA = ?" || len(args) != 1 || args[0] != name {
			t.Fatal("database must be passed as a query parameter")
		}
	}
}

func TestServerAddress(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{" db.example.com \n", "db.example.com:3306"},
		{"localhost:3307", "localhost:3307"},
		{"127.0.0.1", "127.0.0.1:3306"},
		{"::1", "[::1]:3306"},
		{"[::1]", "[::1]:3306"},
		{"[::1]:3307", "[::1]:3307"},
	} {
		t.Run(tt.input, func(t *testing.T) {
			got, err := serverAddress(tt.input)
			if err != nil || got != tt.want {
				t.Fatalf("got %q, %v; want %q", got, err, tt.want)
			}
		})
	}
	for _, input := range []string{"", "mysql://localhost", "user@host", "host:0", "host:65536", "host:abc", ":3306", "two hosts"} {
		if _, err := serverAddress(input); err == nil {
			t.Errorf("expected error for %q", input)
		}
	}
}

func TestSummarize(t *testing.T) {
	got := summarize([]tableSize{
		{database: "small", data: 10, index: 5},
		{database: "large", data: 20, index: 10},
		{database: "large", data: 40, index: 20},
	})
	if len(got) != 2 || got[0] != (databaseSize{name: "large", tables: 2, data: 60, index: 30}) {
		t.Fatalf("unexpected summary: %+v", got)
	}
	if got[1].name != "small" {
		t.Fatalf("unexpected sorting: %+v", got)
	}
}

func TestPrintReport(t *testing.T) {
	const mb = 1_000_000
	var output bytes.Buffer
	err := printReport(&output, []tableSize{
		{database: "small", name: "tiny", data: mb},
		{database: "large", name: "biggest", data: 8 * mb, index: 2 * mb},
	}, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, want := range []string{"DATABASE SUMMARY", "TABLE DETAIL", "ALL DATABASES", "11.00", "2 databases, 2 tables", "EST. ROWS"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	detail := strings.SplitN(text, "TABLE DETAIL", 2)[1]
	if strings.Index(detail, "biggest") > strings.Index(detail, "tiny") {
		t.Fatal("tables are not largest first")
	}
}

func TestEmptyReport(t *testing.T) {
	var output bytes.Buffer
	if err := printReport(&output, nil, false, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "No accessible") {
		t.Fatal("missing empty-report message")
	}
}

func TestReportUnits(t *testing.T) {
	for _, tt := range []struct {
		name   string
		showMB bool
		header string
		total  string
	}{
		{"default GB", false, "DATA GB", "Total: 1.50 GB"},
		{"MB option", true, "DATA MB", "Total: 1500.00 MB"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			tables := []tableSize{{database: "example", name: "items", data: 1_000_000_000, index: 500_000_000}}
			var err error
			if tt.showMB {
				err = printReport(&output, tables, true, 0)
			} else {
				err = printReport(&output, tables, false, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			text := output.String()
			if !strings.Contains(text, tt.header) || !strings.Contains(text, tt.total) {
				t.Fatalf("incorrect units:\n%s", text)
			}
			if strings.Contains(text, "GiB") || strings.Contains(text, "MiB") {
				t.Fatal("report contains binary units")
			}
		})
	}
}

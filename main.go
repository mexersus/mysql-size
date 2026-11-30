package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/go-sql-driver/mysql"
)

const sizeQuery = `
SELECT TABLE_SCHEMA, TABLE_NAME, COALESCE(ENGINE, ''),
       COALESCE(TABLE_ROWS, 0), COALESCE(DATA_LENGTH, 0),
       COALESCE(INDEX_LENGTH, 0)
FROM information_schema.TABLES
WHERE TABLE_SCHEMA NOT IN ('information_schema', 'mysql', 'performance_schema', 'sys')
  AND TABLE_TYPE = 'BASE TABLE'`

type tableSize struct {
	database string
	name     string
	engine   string
	rows     uint64
	data     uint64
	index    uint64
}

type databaseSize struct {
	name   string
	tables int
	data   uint64
	index  uint64
}

func main() {
	if err := run(os.Stdin, os.Stdout, os.Args[1:]...); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func run(input io.Reader, output io.Writer, args ...string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("locate home directory: %w", err)
	}
	flags := flag.NewFlagSet("mysql-size", flag.ContinueOnError)
	flags.SetOutput(output)
	showMB := flags.Bool("mb", false, "show sizes in decimal MB instead of decimal GB")
	top := flags.Int("top", 0, "show only the largest N tables (0 = all); database totals remain complete")
	serverFlag := flags.String("server", "", "MySQL hostname or hostname:port (prompts if omitted)")
	databaseFlag := flags.String("database", "", "report only this database (default: all non-system databases)")
	defaultsFile := flags.String("defaults-file", "$HOME/.my.cnf", "MySQL client configuration file ([client] section)")
	userFlag := flags.String("user", "", "MySQL user (overrides environment and client file)")
	passwordFlag := flags.String("password", "", "MySQL password (overrides environment and client file; may be visible in process listings)")
	tlsFlag := flags.Bool("tls", false, "enable TLS with certificate verification (default: off; MYSQL_TLS also supported)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments; use -server hostname or enter the server at the prompt")
	}
	if *top < 0 {
		return fmt.Errorf("-top must be zero (all tables) or a positive number")
	}
	provided := make(map[string]bool)
	flags.Visit(func(f *flag.Flag) { provided[f.Name] = true })
	path := *defaultsFile
	if strings.HasPrefix(path, "$HOME/") {
		path = filepath.Join(home, strings.TrimPrefix(path, "$HOME/"))
	}
	if strings.HasPrefix(path, "~/") {
		path = filepath.Join(home, path[2:])
	}
	if provided["defaults-file"] {
		if path == "" {
			return fmt.Errorf("-defaults-file cannot be empty")
		}
		// An explicitly selected file must exist, unlike the optional home default.
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("access selected MySQL client configuration: %w", err)
		}
	}
	lookup := func(key string) (string, bool) {
		// Explicit flags take precedence even over invalid environment values.
		if key == "MYSQL_TLS" && provided["tls"] {
			return "", false
		}
		return os.LookupEnv(key)
	}
	options, err := loadOptions(path, lookup)
	if err != nil {
		return err
	}
	applyCredentialFlags(&options, provided, *userFlag, *passwordFlag, *tlsFlag)
	line := *serverFlag
	if !provided["server"] {
		fmt.Fprint(output, "MySQL server (hostname or hostname:port): ")
		line, err = bufio.NewReader(input).ReadString('\n')
		if err != nil && err != io.EOF {
			return fmt.Errorf("read server: %w", err)
		}
	}
	address, err := serverAddress(line)
	if err != nil {
		return err
	}
	// An explicitly supplied port overrides the client-file default.
	server := strings.TrimSpace(line)
	if !strings.Contains(server, ":") || net.ParseIP(strings.Trim(server, "[]")) != nil {
		host, _, _ := net.SplitHostPort(address)
		address = net.JoinHostPort(host, options.port)
	}
	tlsMode := strconv.FormatBool(options.tls)
	config := mysql.NewConfig()
	config.User = options.user
	config.Passwd = options.password
	config.Net = "tcp"
	config.Addr = address
	config.TLSConfig = tlsMode
	config.Timeout = 10 * time.Second
	config.ReadTimeout = 60 * time.Second
	config.WriteTimeout = 10 * time.Second
	connector, err := mysql.NewConnector(config)
	if err != nil {
		return fmt.Errorf("configure MySQL connection: %w", err)
	}
	db := sql.OpenDB(connector)
	defer db.Close()

	fmt.Fprintf(output, "\nConnecting to %s as %s (TLS: %s)...\n", address, options.user, tlsMode)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("connect: %w\nCheck credentials supplied through -user/-password, MYSQL_USER/MYSQL_PWD, or the selected [client] configuration. TLS is off by default; enable it with -tls", err)
	}
	query, queryArgs := buildSizeQuery(*databaseFlag)
	rows, err := db.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return fmt.Errorf("query table sizes: %w", err)
	}
	defer rows.Close()

	var tables []tableSize
	for rows.Next() {
		var t tableSize
		if err := rows.Scan(&t.database, &t.name, &t.engine, &t.rows, &t.data, &t.index); err != nil {
			return fmt.Errorf("read table sizes: %w", err)
		}
		tables = append(tables, t)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read table sizes: %w", err)
	}
	if *databaseFlag != "" && len(tables) == 0 {
		_, err := fmt.Fprintf(output, "\nNo accessible base tables found in database %q (it may be empty, unavailable, or excluded as a system database).\n", *databaseFlag)
		return err
	}
	return printReport(output, tables, *showMB, *top)
}

func buildSizeQuery(database string) (string, []any) {
	if database == "" {
		return sizeQuery, nil
	}
	return sizeQuery + "\n  AND TABLE_SCHEMA = ?", []any{database}
}

func serverAddress(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", fmt.Errorf("server name cannot be empty")
	}
	if strings.ContainsAny(value, "/@ \t\r\n") {
		return "", fmt.Errorf("enter only a hostname or IP address, optionally with a port")
	}
	if ip := net.ParseIP(strings.Trim(value, "[]")); ip != nil {
		return net.JoinHostPort(ip.String(), "3306"), nil
	}
	if !strings.Contains(value, ":") {
		return net.JoinHostPort(value, "3306"), nil
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil || host == "" {
		return "", fmt.Errorf("invalid server address %q; use hostname:port or [IPv6]:port", value)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", fmt.Errorf("port must be a number between 1 and 65535")
	}
	return net.JoinHostPort(host, port), nil
}

func summarize(tables []tableSize) []databaseSize {
	grouped := make(map[string]databaseSize)
	for _, t := range tables {
		d := grouped[t.database]
		d.name = t.database
		d.tables++
		d.data += t.data
		d.index += t.index
		grouped[t.database] = d
	}
	databases := make([]databaseSize, 0, len(grouped))
	for _, d := range grouped {
		databases = append(databases, d)
	}
	sort.Slice(databases, func(i, j int) bool {
		a, b := databases[i], databases[j]
		if a.data+a.index == b.data+b.index {
			return a.name < b.name
		}
		return a.data+a.index > b.data+b.index
	})
	return databases
}

func formatSize(bytes uint64, divisor float64) string {
	return fmt.Sprintf("%.2f", float64(bytes)/divisor)
}

func printReport(output io.Writer, tables []tableSize, showMB bool, top int) error {
	unit, divisor := "GB", float64(1_000_000_000)
	if showMB {
		unit, divisor = "MB", 1_000_000
	}
	size := func(bytes uint64) string { return formatSize(bytes, divisor) }
	if len(tables) == 0 {
		_, err := fmt.Fprintln(output, "\nNo accessible non-system base tables found.")
		return err
	}
	sort.Slice(tables, func(i, j int) bool {
		a, b := tables[i], tables[j]
		if a.data+a.index != b.data+b.index {
			return a.data+a.index > b.data+b.index
		}
		if a.database != b.database {
			return a.database < b.database
		}
		return a.name < b.name
	})
	databases := summarize(tables)
	w := tabwriter.NewWriter(output, 0, 4, 3, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\nDATABASE SUMMARY — largest to smallest")
	fmt.Fprintf(w, "DATABASE\tTABLES\tDATA %s\tINDEX %s\tTOTAL %s\t\n", unit, unit, unit)
	fmt.Fprintln(w, "--------\t------\t--------\t---------\t---------\t")
	var data, index uint64
	for _, d := range databases {
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t\n", d.name, d.tables, size(d.data), size(d.index), size(d.data+d.index))
		data += d.data
		index += d.index
	}
	fmt.Fprintf(w, "ALL DATABASES\t%d\t%s\t%s\t%s\t\n", len(tables), size(data), size(index), size(data+index))
	if err := w.Flush(); err != nil {
		return err
	}
	w = tabwriter.NewWriter(output, 0, 4, 3, ' ', tabwriter.AlignRight)
	fmt.Fprintln(w, "\nTABLE DETAIL — largest to smallest")
	displayed := tables
	if top > 0 && top < len(tables) {
		displayed = tables[:top]
	}
	fmt.Fprintf(w, "Showing %d of %d tables; database totals include all tables.\n", len(displayed), len(tables))
	fmt.Fprintf(w, "DATABASE\tTABLE\tENGINE\tEST. ROWS\tDATA %s\tINDEX %s\tTOTAL %s\t\n", unit, unit, unit)
	fmt.Fprintln(w, "--------\t-----\t------\t---------\t--------\t---------\t---------\t")
	for _, t := range displayed {
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t\n",
			t.database, t.name, t.engine, t.rows, size(t.data), size(t.index), size(t.data+t.index))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	_, err := fmt.Fprintf(output,
		"\n%d databases, %d tables. Total: %s %s.\n"+
			"Sizes are estimates, not filesystem usage. Decimal units: 1 GB = 1,000,000,000 bytes; 1 MB = 1,000,000 bytes.\n"+
			"InnoDB data includes the primary-key index; index size covers secondary indexes.\n"+
			"System databases and views are excluded; only accessible base tables are shown.\n",
		len(databases), len(tables), size(data+index), unit)
	return err
}

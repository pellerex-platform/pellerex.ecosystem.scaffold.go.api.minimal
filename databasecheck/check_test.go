package databasecheck

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

// testPassword is the password in every test connection string. No log line may
// hold it.
const testPassword = "tezt-password-not-for-any-log"

// logLine is one line the check wrote.
type logLine struct {
	Level   string `json:"level"`
	Message string `json:"msg"`
}

// newTestLogger returns a logger writing JSON lines to a buffer the test reads.
func newTestLogger() (*slog.Logger, *bytes.Buffer) {
	written := &bytes.Buffer{}
	return slog.New(slog.NewJSONHandler(written, nil)), written
}

// onlyLine returns the one line a single ask wrote.
func onlyLine(t *testing.T, written *bytes.Buffer) logLine {
	t.Helper()
	texts := strings.Split(strings.TrimSpace(written.String()), "\n")
	if len(texts) != 1 || texts[0] == "" {
		t.Fatalf("expected one line per ask, got %d:\n%s", len(texts), written.String())
	}
	var line logLine
	if err := json.Unmarshal([]byte(texts[0]), &line); err != nil {
		t.Fatalf("the written line is not one JSON object: %v\n%s", err, texts[0])
	}
	return line
}

// expectNoSecretWritten fails the test when what was written holds the
// connection string or its password.
func expectNoSecretWritten(t *testing.T, written *bytes.Buffer, connectionString string) {
	t.Helper()
	if text := written.String(); strings.Contains(text, testPassword) || strings.Contains(text, connectionString) {
		t.Errorf("a line holds the connection string or its password:\n%s", text)
	}
}

// connectionStringFor returns a connection string for a server at address in the
// form EngineeringOps writes an app's DbConnectionString (DatabaseConnectionStringPattern
// in its settings).
func connectionStringFor(address string) string {
	host, port, _ := net.SplitHostPort(address)
	return "Server=tcp:" + host + "," + port + ";Initial Catalog=tezt-orders;Persist Security Info=False;" +
		"User ID=tezt-user;Password=" + testPassword + ";MultipleActiveResultSets=True;Encrypt=True;" +
		"TrustServerCertificate=False;Connection Timeout=30;"
}

// localConnectionStringFor returns a connection string for a server at address in
// the form start/setup-secrets.sh writes for local development, which sets no
// Connection Timeout.
func localConnectionStringFor(address string) string {
	host, port, _ := net.SplitHostPort(address)
	return "Server=" + host + "," + port + ";Database=tezt-orders;User Id=sa;Password=" + testPassword + ";TrustServerCertificate=True;"
}

// refusingAddress returns a local address nothing listens on, so a connection to
// it is refused straight away.
func refusingAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("cannot find a free local port: %v", err)
	}
	address := listener.Addr().String()
	listener.Close()
	return address
}

// silentServer is a server that takes connections and never answers, as a
// database that hangs does. It counts the connections it took.
type silentServer struct {
	listener net.Listener
	mu       sync.Mutex
	taken    []net.Conn
}

func newSilentServer(t *testing.T) *silentServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("cannot listen on a local port: %v", err)
	}
	server := &silentServer{listener: listener}
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			server.mu.Lock()
			server.taken = append(server.taken, connection)
			server.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		server.mu.Lock()
		defer server.mu.Unlock()
		for _, connection := range server.taken {
			connection.Close()
		}
	})
	return server
}

func (server *silentServer) connectionsTaken() int {
	server.mu.Lock()
	defer server.mu.Unlock()
	return len(server.taken)
}

// standInDatabase stands in for SQL Server: it answers every query with one row
// holding 1, and keeps the queries it was sent and how many connections are open.
// Given a connect failure, it fails every connection with it instead, as the
// driver does when it cannot reach the server or sign in.
type standInDatabase struct {
	mu              sync.Mutex
	queries         []string
	openConnections int
	connectFailure  error
}

func (database *standInDatabase) Connect(context.Context) (driver.Conn, error) {
	database.mu.Lock()
	defer database.mu.Unlock()
	if database.connectFailure != nil {
		return nil, database.connectFailure
	}
	database.openConnections++
	return &standInConnection{database: database}, nil
}

func (database *standInDatabase) Driver() driver.Driver { return standInDriver{} }

func (database *standInDatabase) sentQueries() []string {
	database.mu.Lock()
	defer database.mu.Unlock()
	return append([]string(nil), database.queries...)
}

func (database *standInDatabase) connectionsOpen() int {
	database.mu.Lock()
	defer database.mu.Unlock()
	return database.openConnections
}

type standInDriver struct{}

func (standInDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("the stand-in is opened through its connector")
}

type standInConnection struct {
	database *standInDatabase
}

func (connection *standInConnection) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	connection.database.mu.Lock()
	defer connection.database.mu.Unlock()
	connection.database.queries = append(connection.database.queries, query)
	return &oneRowHoldingOne{}, nil
}

func (connection *standInConnection) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("the check sends its query without preparing it")
}

func (connection *standInConnection) Begin() (driver.Tx, error) {
	return nil, errors.New("the check opens no transaction")
}

func (connection *standInConnection) Close() error {
	connection.database.mu.Lock()
	defer connection.database.mu.Unlock()
	connection.database.openConnections--
	return nil
}

type oneRowHoldingOne struct {
	given bool
}

func (row *oneRowHoldingOne) Columns() []string { return []string{""} }
func (row *oneRowHoldingOne) Close() error      { return nil }

func (row *oneRowHoldingOne) Next(values []driver.Value) error {
	if row.given {
		return io.EOF
	}
	row.given = true
	values[0] = int64(1)
	return nil
}

// newStandInCheck returns a check of the stand-in database, opened as New opens SQL Server's.
func newStandInCheck(database *standInDatabase) (*Check, *bytes.Buffer) {
	logger, written := newTestLogger()
	return &Check{logger: logger, timeLimit: checkTimeLimit, hasDatabase: true, connection: openConnection(database), tracer: tracenoop.NewTracerProvider().Tracer(tracerName)}, written
}

func TestAnAppWithoutAConnectionStringAnswersThatItHasNoDatabase(t *testing.T) {
	logger, written := newTestLogger()

	if reach := New("", logger, tracenoop.NewTracerProvider()).Test(context.Background()); reach != NoDatabase {
		t.Errorf("expected %q, got %q", NoDatabase, reach)
	}
	if written.Len() != 0 {
		t.Errorf("an app with no database wrote a line:\n%s", written.String())
	}
}

// A check that passed writes no line: the call's request line says it.
func TestADatabaseThatAnswersIsReachedWithOneQueryThatSavesNothing(t *testing.T) {
	database := &standInDatabase{}
	check, written := newStandInCheck(database)

	if reach := check.Test(context.Background()); reach != Reached {
		t.Fatalf("expected %q, got %q", Reached, reach)
	}
	if queries := database.sentQueries(); len(queries) != 1 || queries[0] != "SELECT 1" {
		t.Errorf("expected the one query SELECT 1, the database was sent %q", queries)
	}
	if written.Len() != 0 {
		t.Errorf("a check that passed wrote a line:\n%s", written.String())
	}
}

// The databases Pellerex makes for apps share one pool, so the check holds one
// connection at most and closes it once it has answered.
func TestTheCheckHoldsOneConnectionAtMostAndClosesItOnceItHasAnswered(t *testing.T) {
	database := &standInDatabase{}
	check, _ := newStandInCheck(database)

	check.Test(context.Background())

	if open := database.connectionsOpen(); open != 0 {
		t.Errorf("expected no connection left open after the answer, %d are open", open)
	}
	if most := check.connection.Stats().MaxOpenConnections; most != 1 {
		t.Errorf("expected the check to hold one connection at most, it may hold %d", most)
	}
}

// The driver's text for a refused connection names the server's address, so the
// line gives only the system's code beneath it.
func TestADatabaseThatRefusesTheConnectionIsNotReachedAndItsLineGivesOnlyTheSystemsCode(t *testing.T) {
	connectionString := connectionStringFor(refusingAddress(t))
	logger, written := newTestLogger()

	if reach := New(connectionString, logger, tracenoop.NewTracerProvider()).Test(context.Background()); reach != NotReached {
		t.Fatalf("expected %q, got %q", NotReached, reach)
	}

	// The driver read the connection string and was refused at the address it names
	line := onlyLine(t, written)
	if line.Level != "WARN" || line.Message != "Database check: the database was not reached (ECONNREFUSED)" {
		t.Errorf("expected a WARN line giving only the code of the refused connection, got %s %q", line.Level, line.Message)
	}
	expectNoSecretWritten(t, written, connectionString)
}

// serverName and serverAddress are the server the driver's stand-in failures name.
const (
	serverName    = "tezt-server.database.windows.net"
	serverAddress = "10.0.0.4"
)

// networkFailure returns cause as Go's network library gives it for a call to
// the server: its text names the server's address. The driver gives a failed
// read (a server that hangs up as it signs in) this way.
func networkFailure(operation, systemCall string, cause syscall.Errno) *net.OpError {
	return &net.OpError{
		Op:   operation,
		Net:  "tcp",
		Addr: &net.TCPAddr{IP: net.ParseIP(serverAddress), Port: 1433},
		Err:  os.NewSyscallError(systemCall, cause),
	}
}

// dialFailure returns cause as the driver gives a connection it could not open:
// its text names the server's name and address.
func dialFailure(cause syscall.Errno) error {
	return fmt.Errorf("unable to open tcp connection with host '%s:1433': %w", serverName, networkFailure("dial", "connect", cause))
}

// The driver's text names the server's name or address, so each failure on the
// way to the server is written as its code alone, and a failure with no code the
// check knows says so rather than quoting it.
func TestAFailureOnTheWayToTheServerIsWrittenAsItsCodeAloneAndNeverNamesTheServer(t *testing.T) {
	failures := []struct {
		name    string
		failure error
		reason  string
	}{
		{"a server that hangs up", networkFailure("read", "read", syscall.ECONNRESET), "ECONNRESET"},
		{"a server with no route to it", dialFailure(syscall.EHOSTUNREACH), "EHOSTUNREACH"},
		{"a server that does not answer the connection", dialFailure(syscall.ETIMEDOUT), "ETIMEDOUT"},
		{"a server name that is not found", &net.DNSError{Err: "no such host", Name: serverName, IsNotFound: true}, "ENOTFOUND"},
		{"a system code the check does not name", dialFailure(syscall.EACCES), "a failure with no code"},
		{"a certificate that does not match the server", fmt.Errorf("TLS Handshake failed: %w",
			errors.New("x509: certificate is valid for tezt-other.example, not "+serverName)), "a failure with no code"},
	}

	for _, given := range failures {
		t.Run(given.name, func(t *testing.T) {
			check, written := newStandInCheck(&standInDatabase{connectFailure: given.failure})

			if reach := check.Test(context.Background()); reach != NotReached {
				t.Fatalf("expected %q, got %q", NotReached, reach)
			}

			line := onlyLine(t, written)
			if expected := "Database check: the database was not reached (" + given.reason + ")"; line.Level != "WARN" || line.Message != expected {
				t.Errorf("expected a WARN line %q, got %s %q", expected, line.Level, line.Message)
			}
			if text := written.String(); strings.Contains(text, "tezt-server") || strings.Contains(text, serverAddress) {
				t.Errorf("the line names the server:\n%s", text)
			}
		})
	}
}

// The driver ignores the ask's time limit while it signs in, and waits on each read
// for the Connection Timeout alone: 30 seconds in the string EngineeringOps writes,
// and for ever in the local one, which sets none. The check answers when its time
// is up, and the attempt it gave up on ends soon after, so the next ask is answered
// the same way rather than waiting behind it.
func TestADatabaseThatDoesNotAnswerIsNotReachedOnceItsTimeIsUp(t *testing.T) {
	forms := map[string]func(address string) string{
		"the form EngineeringOps writes":   connectionStringFor,
		"the form setup-secrets.sh writes": localConnectionStringFor,
	}

	for name, writeConnectionString := range forms {
		t.Run(name, func(t *testing.T) {
			server := newSilentServer(t)
			connectionString := writeConnectionString(server.listener.Addr().String())
			logger, written := newTestLogger()
			check := newCheck(connectionString, logger, tracenoop.NewTracerProvider(), 200*time.Millisecond)

			for ask := 1; ask <= 2; ask++ {
				start := time.Now()
				reach := check.Test(context.Background())
				if elapsed := time.Since(start); elapsed > time.Second {
					t.Errorf("ask %d: expected an answer after 200 ms, it took %v", ask, elapsed)
				}
				if reach != NotReached {
					t.Fatalf("ask %d: expected %q, got %q", ask, NotReached, reach)
				}

				line := onlyLine(t, written)
				if line.Level != "WARN" || line.Message != "Database check: the database did not answer within 0.2 seconds" {
					t.Errorf("ask %d: expected a WARN line saying the database did not answer in time, got %s %q", ask, line.Level, line.Message)
				}
				expectNoSecretWritten(t, written, connectionString)
				written.Reset()

				expectConnectionFreed(t, check, 2*time.Second)
			}

			if server.connectionsTaken() != 2 {
				t.Errorf("expected the driver to reach the server the connection string names once per ask, it did %d times", server.connectionsTaken())
			}
		})
	}
}

// expectConnectionFreed fails the test when the check still holds a connection
// once within has passed.
func expectConnectionFreed(t *testing.T, check *Check, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for check.connection.Stats().OpenConnections != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the check still holds its connection %v after it answered", within)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The driver's reason for refusing a connection string can quote it, password
// included, so the line says only that it cannot be read.
func TestAConnectionStringTheDriverCannotReadIsNotReachedAndItsLineQuotesNothing(t *testing.T) {
	connectionString := "sqlserver://tezt-user:" + testPassword + "@127.0.0.1:not-a-port?database=tezt-orders"
	logger, written := newTestLogger()

	if reach := New(connectionString, logger, tracenoop.NewTracerProvider()).Test(context.Background()); reach != NotReached {
		t.Fatalf("expected %q, got %q", NotReached, reach)
	}

	line := onlyLine(t, written)
	if line.Level != "WARN" || line.Message != "Database check: the database was not reached (the connection string could not be read)" {
		t.Errorf("expected a WARN line saying the connection string cannot be read, got %s %q", line.Level, line.Message)
	}
	expectNoSecretWritten(t, written, connectionString)
}

func TestEachAskGivesTheDatabaseFiveSeconds(t *testing.T) {
	check := New(connectionStringFor("127.0.0.1:1433"), slog.New(slog.NewJSONHandler(io.Discard, nil)), tracenoop.NewTracerProvider())

	if check.timeLimit != 5*time.Second {
		t.Errorf("expected the database to have 5 seconds, it has %v", check.timeLimit)
	}
}

// Without its server, database, user or password, the driver would try localhost,
// the login's default database or a sign-in Pellerex never sets up, so the check
// does not try at all.
func TestAConnectionStringLackingItsServerDatabaseUserOrPasswordIsNotReached(t *testing.T) {
	complete := map[string]string{
		"Server":          "tcp:127.0.0.1,1433",
		"Initial Catalog": "tezt-orders",
		"User ID":         "tezt-user",
		"Password":        testPassword,
	}

	for lacking := range complete {
		t.Run("without "+lacking, func(t *testing.T) {
			parts := []string{}
			for key, value := range complete {
				if key != lacking {
					parts = append(parts, key+"="+value)
				}
			}
			connectionString := strings.Join(parts, ";") + ";Encrypt=True;"
			logger, written := newTestLogger()

			if reach := New(connectionString, logger, tracenoop.NewTracerProvider()).Test(context.Background()); reach != NotReached {
				t.Fatalf("expected %q, got %q", NotReached, reach)
			}

			line := onlyLine(t, written)
			if line.Level != "WARN" || line.Message != "Database check: the database was not reached (the connection string lacks its server, database, user or password)" {
				t.Errorf("expected a WARN line saying what the connection string lacks, got %s %q", line.Level, line.Message)
			}
			expectNoSecretWritten(t, written, connectionString)
		})
	}
}

// The string EngineeringOps writes names its server as tcp:{host},1433, and its
// password may hold an equals sign (its 50 characters are letters, digits and
// !#%^&*-_=+).
func TestTheCheckReadsTheServerPortAndWholePasswordOfTheStringEngineeringOpsWrites(t *testing.T) {
	password := "tezt=pass=word!#%^&*-_+"
	connectionString := "Server=tcp:tezt-server.database.windows.net,1433;Initial Catalog=tezt-orders;Persist Security Info=False;" +
		"User ID=tezt-user;Password=" + password + ";MultipleActiveResultSets=True;Encrypt=True;TrustServerCertificate=False;Connection Timeout=30;"

	settings, err := readSettings(connectionString, checkTimeLimit)
	if err != nil {
		t.Fatalf("the check cannot use the string EngineeringOps writes: %v", err)
	}

	if settings.Host != "tezt-server.database.windows.net" || settings.Port != 1433 {
		t.Errorf("expected the server tezt-server.database.windows.net on port 1433, got %q on port %d", settings.Host, settings.Port)
	}
	if settings.Database != "tezt-orders" || settings.User != "tezt-user" {
		t.Errorf("expected the database tezt-orders and the user tezt-user, got %q and %q", settings.Database, settings.User)
	}
	if settings.Password != password {
		t.Error("the password was not kept whole")
	}
}

// The SQL Server driver encrypts only the sign-in when a string does not ask for
// more, so the check keeps what the string EngineeringOps writes asks for: the
// whole connection encrypted, and the server's certificate checked against its name.
func TestTheCheckKeepsTheConnectionEncryptedAndTheCertificateChecked(t *testing.T) {
	settings, err := readSettings(connectionStringFor("10.0.0.1:1433"), checkTimeLimit)
	if err != nil {
		t.Fatalf("the check cannot use the connection string: %v", err)
	}

	if settings.Encryption != msdsn.EncryptionRequired {
		t.Errorf("expected the whole connection encrypted, the encryption setting is %v", settings.Encryption)
	}
	if settings.TLSConfig == nil || settings.TLSConfig.InsecureSkipVerify || settings.TLSConfig.ServerName != "10.0.0.1" {
		t.Errorf("expected the server's certificate checked against 10.0.0.1, got %+v", settings.TLSConfig)
	}
}

// The check's own connection waits on each read twice the check's time at most,
// rather than the string's Connection Timeout of 30 seconds.
func TestTheCheckWaitsOnEachReadTwiceItsTimeRatherThanTheStringsConnectionTimeout(t *testing.T) {
	settings, err := readSettings(connectionStringFor("10.0.0.1:1433"), checkTimeLimit)
	if err != nil {
		t.Fatalf("the check cannot use the connection string: %v", err)
	}

	if settings.ConnTimeout != 10*time.Second {
		t.Errorf("expected each read to wait 10 seconds at most, it waits %v", settings.ConnTimeout)
	}
}

// SQL Server's message for a refused sign-in names the user, so its errors are
// written by number only.
func TestARefusedSignInIsNotReachedAndItsLineGivesOnlySQLServersErrorNumber(t *testing.T) {
	database := &standInDatabase{connectFailure: mssql.Error{Number: 18456, Message: "login error: Login failed for user 'tezt-user'."}}
	check, written := newStandInCheck(database)

	if reach := check.Test(context.Background()); reach != NotReached {
		t.Fatalf("expected %q, got %q", NotReached, reach)
	}

	line := onlyLine(t, written)
	if line.Level != "WARN" || line.Message != "Database check: the database was not reached (SQL error 18456)" {
		t.Errorf("expected a WARN line giving SQL Server's error by number, got %s %q", line.Level, line.Message)
	}
	if strings.Contains(written.String(), "tezt-user") {
		t.Errorf("the line names the user:\n%s", written.String())
	}
}

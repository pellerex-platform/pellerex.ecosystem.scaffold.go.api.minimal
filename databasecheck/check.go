// Package databasecheck answers one question for Pellerex's move job: does this copy
// of the app reach the database its connection string names? Before the job moves
// an app's compute to its other cloud, it asks the app's copy there, at
// GET /health/database (handlers/database.go), and moves only when the answer is
// reached (plan step 1420, decision MC-D51).
//
// The check is not part of the health test (package health): Kubernetes never
// calls it, so a database that is down never restarts the app's copies or takes
// them out of traffic.
package databasecheck

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"syscall"
	"time"

	"RepoUniqueNormalisedIdentifier/health"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"
	"go.opentelemetry.io/otel/trace"
)

// Reach is what one check found, in the word the database address answers with.
// The words are the same in all five API templates (plan step 1420).
type Reach string

const (
	// Reached: the database answered the check's query in time.
	Reached Reach = "reached"
	// NotReached: the query failed, or the database did not answer in time.
	NotReached Reach = "not-reached"
	// NoDatabase: the app has no connection string, so it has no database to reach.
	NoDatabase Reach = "none"
)

const (
	// checkTimeLimit is how long the database has to answer: 5 seconds, the same
	// in all five API templates (plan step 1420).
	checkTimeLimit = 5 * time.Second
	// checkQuery reads without saving anything.
	checkQuery = "SELECT 1"
	// checkOperation names the query's client span, and is its operation: the query
	// names no table, so the operation alone (the database conventions of OpenTelemetry).
	checkOperation = "SELECT"
	// tracerName is the name the check's client spans are recorded under: this package.
	tracerName = "RepoUniqueNormalisedIdentifier/databasecheck"
	// notReachedLine is the line a failed check writes, with why it failed.
	notReachedLine = "Database check: the database was not reached (%s)"
	// serverNameNotFound is the code a check gives when the server's name is not
	// found: Go's lookup failure has no code of its own, so the check gives it the
	// usual one for a name that is not found.
	serverNameNotFound = "ENOTFOUND"
	// failureWithNoCode is the reason a check gives when the driver's failure holds
	// no code the check knows.
	failureWithNoCode = "a failure with no code"
	// queryTimedOut is why a query's span failed when the check's time was up first:
	// the word OpenTelemetry's conventions give a timeout.
	queryTimedOut = "timeout"
)

// systemErrorCodes are the codes the system gives beneath the driver's failure on
// the way to the server, by name. Go's syscall package names none of them. They
// are Linux's, where the app runs, and macOS's; Windows gives its own (WSA) codes,
// which the check gives as a failure with no code.
var systemErrorCodes = map[syscall.Errno]string{
	syscall.ECONNREFUSED:  "ECONNREFUSED",
	syscall.ECONNRESET:    "ECONNRESET",
	syscall.ECONNABORTED:  "ECONNABORTED",
	syscall.ETIMEDOUT:     "ETIMEDOUT",
	syscall.EHOSTUNREACH:  "EHOSTUNREACH",
	syscall.ENETUNREACH:   "ENETUNREACH",
	syscall.EHOSTDOWN:     "EHOSTDOWN",
	syscall.ENETDOWN:      "ENETDOWN",
	syscall.EPIPE:         "EPIPE",
	syscall.EADDRNOTAVAIL: "EADDRNOTAVAIL",
}

var (
	// errConnectionStringUnreadable is the reason a check gives when the driver
	// cannot read the connection string. The driver's own reason is not used: it can
	// quote the connection string, password included.
	errConnectionStringUnreadable = errors.New("the connection string could not be read")
	// errConnectionStringIncomplete is the reason a check gives when the connection
	// string lacks its server, database, user or password. The driver would then try
	// localhost, the login's default database or a sign-in Pellerex never sets up, so
	// a reached answer would not be about the app's database.
	errConnectionStringIncomplete = errors.New("the connection string lacks its server, database, user or password")
)

// Check runs the database check. It is built once in main and handed to the
// database address. Each ask sends one query, so nothing is tested between asks.
type Check struct {
	logger    *slog.Logger
	timeLimit time.Duration
	// hasDatabase is false when the app has no connection string.
	hasDatabase bool
	// connectionStringProblem says why the check cannot use the connection string,
	// and is nil when it can.
	connectionStringProblem error
	// connection is the check's own way to the database. It is nil when the check
	// cannot use the connection string.
	connection *sql.DB
	// tracer records each query as a client span: the node collector's on a shard that
	// names one, and one that records nothing otherwise.
	tracer trace.Tracer
	// databaseAttributes say which database the query's span went to: SQL Server, its
	// server, port and database. Never the user or the password.
	databaseAttributes []attribute.KeyValue
}

// New returns the check for the database the connection string names: the app's
// DbConnectionString secret, in the form EngineeringOps writes it
// (Server=tcp:{host},1433;Initial Catalog={database};User ID=...), which the SQL
// Server driver reads as it stands. Nothing connects until the first ask. Each
// query is a client span recorded with tracerProvider (Telemetry.OutgoingCalls).
func New(connectionString string, logger *slog.Logger, tracerProvider trace.TracerProvider) *Check {
	return newCheck(connectionString, logger, tracerProvider, checkTimeLimit)
}

// newCheck returns the check with the time limit given: New's 5 seconds, or a
// shorter one in this package's tests.
func newCheck(connectionString string, logger *slog.Logger, tracerProvider trace.TracerProvider, timeLimit time.Duration) *Check {
	check := &Check{
		logger:      logger,
		timeLimit:   timeLimit,
		hasDatabase: connectionString != "",
		tracer:      tracerProvider.Tracer(tracerName),
	}
	if !check.hasDatabase {
		return check
	}

	// A connection string the check cannot use makes every ask answer not reached,
	// with the reason, and send nothing.
	settings, err := readSettings(connectionString, timeLimit)
	if err != nil {
		check.connectionStringProblem = err
		return check
	}

	check.connection = openConnection(mssql.NewConnectorConfig(settings))
	check.databaseAttributes = describeDatabase(settings)
	return check
}

// describeDatabase says which database the settings name, in the attributes the
// dependency map reads from a client span: SQL Server, the server and its port, and
// the database. A string that names no port (a named instance) gives no port.
func describeDatabase(settings msdsn.Config) []attribute.KeyValue {
	attributes := []attribute.KeyValue{
		semconv.DBSystemNameMicrosoftSQLServer,
		semconv.ServerAddress(settings.Host),
		semconv.DBNamespace(settings.Database),
		semconv.DBOperationName(checkOperation),
	}
	if settings.Port != 0 {
		attributes = append(attributes, semconv.ServerPort(int(settings.Port)))
	}
	return attributes
}

// readSettings reads the connection string into the settings of the check's own
// connection, as the string sets them: its encryption and certificate check
// included. It refuses a string the driver cannot read or that lacks its server,
// database, user or password.
func readSettings(connectionString string, timeLimit time.Duration) (msdsn.Config, error) {
	settings, err := msdsn.Parse(connectionString)
	if err != nil {
		return msdsn.Config{}, errConnectionStringUnreadable
	}
	if settings.Parameters[msdsn.Server] == "" || settings.Database == "" || settings.User == "" || settings.Password == "" {
		return msdsn.Config{}, errConnectionStringIncomplete
	}

	// While it signs in, the driver waits on each read for the Connection Timeout
	// alone (30 seconds in the string EngineeringOps writes, and for ever when the
	// string sets none), whatever the ask's time limit. The check's own connection
	// waits on each read twice the check's time at most: long enough that the
	// check's own limit always answers first (equal limits race, and the driver's
	// reason would then stand in the line), and short enough that an attempt given
	// up on ends soon after and frees the check's one connection.
	settings.ConnTimeout = 2 * timeLimit
	return settings, nil
}

// openConnection opens the check's own pool on the connector. It holds one
// connection at most and closes it once the ask is answered: the databases
// Pellerex makes for apps share one pool, so a check never keeps a connection of
// it in between.
func openConnection(connector driver.Connector) *sql.DB {
	connection := sql.OpenDB(connector)
	connection.SetMaxOpenConns(1)
	connection.SetMaxIdleConns(0)
	return connection
}

// Test asks the database for one row within the time limit. A failed check writes
// one warning line saying why, in codes alone for the driver's failures
// (failureReason); only that line says why, since the
// reach it returns is one word. A check that passed writes nothing: the call's
// request line says it.
//
// When the time is up the answer is given at once, even while the driver still
// waits on a database that does not answer as it signs in.
func (check *Check) Test(ctx context.Context) Reach {
	if !check.hasDatabase {
		return NoDatabase
	}
	if check.connectionStringProblem != nil {
		check.logger.WarnContext(ctx, fmt.Sprintf(notReachedLine, check.connectionStringProblem))
		return NotReached
	}

	// The ask's own deadline tells a check whose time was up from one that failed.
	askContext, cancel := context.WithTimeout(ctx, check.timeLimit)
	defer cancel()

	err := health.TestWithin(askContext, check.timeLimit, check.query)
	if err == nil {
		return Reached
	}
	if errors.Is(askContext.Err(), context.DeadlineExceeded) {
		check.logger.WarnContext(ctx, fmt.Sprintf("Database check: the database did not answer within %g seconds", check.timeLimit.Seconds()))
		return NotReached
	}

	check.logger.WarnContext(ctx, fmt.Sprintf(notReachedLine, failureReason(err)))
	return NotReached
}

// failureReason says why the driver failed in codes alone, never in its text: the
// driver's text names the server's address or its name, and SQL Server's own
// messages can name the user (a refused sign-in, 18456) or the caller's address (a
// refused firewall, 40615). SQL Server's errors are given by number (SQL error
// 18456); a failure on the way to the server by the system's code beneath it
// (ECONNREFUSED), or ENOTFOUND when the server's name is not found; and any other
// failure as one with no code.
func failureReason(err error) string {
	var sqlServerError mssql.Error
	if errors.As(err, &sqlServerError) {
		return fmt.Sprintf("SQL error %d", sqlServerError.Number)
	}

	var lookupFailure *net.DNSError
	if errors.As(err, &lookupFailure) && lookupFailure.IsNotFound {
		return serverNameNotFound
	}

	var systemError syscall.Errno
	if errors.As(err, &systemError) {
		if code, named := systemErrorCodes[systemError]; named {
			return code
		}
	}
	return failureWithNoCode
}

// query sends the check's one query and reads its one row, as one client span of
// the call that asked. The span ends when the driver answers, even after the check
// gave up on it. A failed query's span gives why in the failure's code alone
// (failureReason), as its log line does: never the driver's text.
func (check *Check) query(ctx context.Context) error {
	ctx, span := check.tracer.Start(ctx, checkOperation,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(check.databaseAttributes...),
	)
	defer span.End()

	var answer int
	err := check.connection.QueryRowContext(ctx, checkQuery).Scan(&answer)
	if err != nil {
		reason := failureReason(err)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = queryTimedOut
		}
		span.SetAttributes(semconv.ErrorTypeKey.String(reason))
		span.SetStatus(codes.Error, reason)
	}
	return err
}

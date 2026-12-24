package middleware

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"runtime/debug"
	"strings"
	"time"

	"RepoUniqueNormalisedIdentifier/config"
	"RepoUniqueNormalisedIdentifier/observability"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.opentelemetry.io/otel/trace"
)

const (
	// CorrelationIDHeader carries a per-request id in and out of the service so
	// logs and downstream calls can be stitched together (the Go analogue of the
	// .NET LogContextEnrichment CorrelationId).
	CorrelationIDHeader = "X-Correlation-Id"
	// CorrelationIDKey is the gin context key the id is stored under.
	CorrelationIDKey = "correlation_id"
	// maxCorrelationIDLength is the longest correlation id taken from a caller as sent.
	maxCorrelationIDLength = 128
)

// healthPaths are the health addresses (handlers/health.go). Kubernetes calls them
// once a minute and the health test writes its own line, so a request line or a
// request record for them would only repeat it.
var healthPaths = map[string]bool{
	"/health/startup": true,
	"/health/live":    true,
	"/health/ready":   true,
}

// IsHealthPath reports whether path is one of the health addresses. A call to one
// writes no request line (LoggingMiddleware) and gets no span (newRouter in
// main.go), which Application Insights would keep as a request record.
func IsHealthPath(path string) bool {
	return healthPaths[path]
}

// NameRequestOperation puts the name of the request being served in its context: its
// method and its route, such as GET /v1/orders/{id}. The records sent to the shard's node
// collector carry it (observability.WithRequestOperation), and the portal's Logs page finds
// and groups an app's records by it.
//
// The name never holds the address as it was called, which can hold an id or a person's
// details and would make one name for each call. A call that matches no route is named by
// its method alone. gin finds the route before any middleware runs, so every line written
// while a request is served can carry the name.
//
// Register it BEFORE otelgin, so the request's own span starts with the name in its context.
func NameRequestOperation() gin.HandlerFunc {
	return func(c *gin.Context) {
		operation := c.Request.Method
		if route := c.FullPath(); route != "" {
			operation += " " + routeWithBraces(route, c.Params)
		}
		c.Request = c.Request.WithContext(observability.WithRequestOperation(c.Request.Context(), operation))

		c.Next()
	}
}

// routeWithBraces returns gin's route with its parameters written in braces, the one form
// all five API templates name a route in: /v1/orders/:id becomes /v1/orders/{id}, and the
// catch-all /v1/files/*path becomes /v1/files/{path}. A parameter always runs to the end
// of its segment. A colon that is part of the address itself (/v1/orders\:batch, which gin
// hands over without its backslash) names no parameter of the call and stays.
func routeWithBraces(route string, parameters gin.Params) string {
	segments := strings.Split(route, "/")
	for index, segment := range segments {
		mark := strings.LastIndexAny(segment, ":*")
		if mark < 0 {
			continue
		}
		name := segment[mark+1:]
		if _, isParameter := parameters.Get(name); isParameter {
			segments[index] = segment[:mark] + "{" + name + "}"
		}
	}
	return strings.Join(segments, "/")
}

// LoggingMiddleware logs each request completion with slog, enriched with a
// correlation id (taken from the inbound header or generated, and echoed on the
// response) — the Go analogue of .NET's LogContextEnrichment +
// UseSerilogRequestLogging. Requests to the health addresses write no line.
//
// The id also goes into the request's context, so every record logged with
// c.Request.Context() while the request is served carries it, not only the
// request line.
//
// The attribute names are a CONTRACT with the Pellerex portal's Logs tab: its
// KQL reads customDimensions.RequestMethod / RequestPath / StatusCode /
// Elapsed / CorrelationId / Environment / UserAgent / ClientIPAddress /
// ClientPort / Port / MachineName by exact name. Renaming any of them blanks
// the matching column in the portal.
func LoggingMiddleware(logger *slog.Logger, cfg *config.Config) gin.HandlerFunc {
	machineName, _ := os.Hostname()

	return func(c *gin.Context) {
		start := time.Now()

		correlationID := c.GetHeader(CorrelationIDHeader)
		if !isAcceptableCorrelationID(correlationID) {
			correlationID = uuid.NewString()
		}
		c.Set(CorrelationIDKey, correlationID)
		c.Writer.Header().Set(CorrelationIDHeader, correlationID)
		c.Request = c.Request.WithContext(observability.WithCorrelationID(c.Request.Context(), correlationID))

		c.Next()

		if IsHealthPath(c.Request.URL.Path) {
			return
		}

		_, clientPort, _ := net.SplitHostPort(c.Request.RemoteAddr)

		logger.LogAttrs(c.Request.Context(), slog.LevelInfo, "HTTP request",
			slog.Int("StatusCode", c.Writer.Status()),
			slog.String("RequestMethod", c.Request.Method),
			slog.String("RequestPath", c.Request.URL.Path),
			slog.Float64("Elapsed", float64(time.Since(start).Microseconds())/1000.0),
			slog.String("CorrelationId", correlationID),
			slog.String("Environment", cfg.Environment),
			slog.String("UserAgent", c.Request.UserAgent()),
			slog.String("ClientIPAddress", c.ClientIP()),
			slog.String("ClientPort", clientPort),
			slog.String("Port", cfg.Port),
			slog.String("MachineName", machineName),
		)
	}
}

// isAcceptableCorrelationID reports whether a caller's correlation id is taken
// as sent. The id comes from outside and is written to the logs and to the
// reply, so only a short run of ASCII letters, digits, hyphens, underscores and
// dots is. Any other is replaced with a new one.
func isAcceptableCorrelationID(correlationID string) bool {
	if correlationID == "" || len(correlationID) > maxCorrelationIDLength {
		return false
	}

	for i := 0; i < len(correlationID); i++ {
		character := correlationID[i]
		isLetterOrDigit := (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9')

		if !isLetterOrDigit && character != '-' && character != '_' && character != '.' {
			return false
		}
	}

	return true
}

// RecoveryMiddleware turns a panic inside a request into a 500 response and
// writes it to every log sink, tied to the request it happened in. gin's own
// Recovery only prints the panic to stderr, which never reaches Azure Monitor.
// This keeps gin's recovery (a broken client connection is still left alone) and
// replaces what happens next: one error record with the OpenTelemetry exception
// attributes (exception.type / exception.message / exception.stacktrace), logged
// with the request's context so it shares the request's trace id, and the same
// error recorded on the request's span.
//
// Register it AFTER LoggingMiddleware. The panic is then handled before the
// request line is written, so a request that crashed still gets its
// "HTTP request" record, with StatusCode 500.
func RecoveryMiddleware(logger *slog.Logger) gin.HandlerFunc {
	// In debug mode (a developer's machine) gin also keeps printing the panic and
	// its stack to stderr in readable form. Deployed, the structured record is the only copy.
	var readablePanic io.Writer
	if gin.IsDebugging() {
		readablePanic = gin.DefaultErrorWriter
	}

	return gin.CustomRecoveryWithWriter(readablePanic, func(c *gin.Context, recovered any) {
		err, isError := recovered.(error)
		if !isError {
			err = fmt.Errorf("%v", recovered)
		}

		ctx := c.Request.Context()

		// otelgin marks the span as failed from the 500 status, so only the error itself is added here
		trace.SpanFromContext(ctx).RecordError(err, trace.WithStackTrace(true))

		logger.LogAttrs(ctx, slog.LevelError, "Unhandled panic in request",
			slog.String("exception.type", fmt.Sprintf("%T", recovered)),
			slog.String("exception.message", err.Error()),
			slog.String("exception.stacktrace", string(debug.Stack())),
			slog.String("RequestMethod", c.Request.Method),
			slog.String("RequestPath", c.Request.URL.Path),
			slog.String("CorrelationId", c.GetString(CorrelationIDKey)),
		)

		c.AbortWithStatus(http.StatusInternalServerError)
	})
}

// CORSMiddleware lets a browser on one of the allowed websites call the API, with
// the allowed methods and headers (cors_allowed_origins, cors_allowed_methods and
// cors_allowed_headers in config.{env}.json). Credentials are never allowed: a
// caller's token travels in the Authorization header, never in a cookie.
//
// Register it only when the list has at least one website (newRouter in main.go):
// gin-contrib/cors panics on an empty list, and with no list the API sends no
// origin headers at all.
func CORSMiddleware(allowedOrigins, allowedMethods, allowedHeaders []string) gin.HandlerFunc {
	return cors.New(cors.Config{
		AllowOrigins:     allowedOrigins,
		AllowMethods:     allowedMethods,
		AllowHeaders:     allowedHeaders,
		ExposeHeaders:    []string{"Content-Length"},
		AllowCredentials: false,
		MaxAge:           12 * time.Hour,
	})
}

// NoStore tells browsers and proxies to keep no copy of any reply, health,
// error and not-found replies included, so no reply is ever served again from a cache.
func NoStore() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Next()
	}
}

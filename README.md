# Marketplace Product ID API Scaffold: Minimal Cloud-native Go Gin API
*Enterprise-grade minimal API scaffold*

A minimal, stateless Go + Gin REST API scaffold with comprehensive secret management, Docker support, and CI/CD integration. Perfect for building lightweight, cloud-native APIs that need no database.

*This scaffold provides enterprise-grade features while leveraging Go best practices and the high-performance Gin HTTP web framework.*

## 🚀 Quick Start

### Prerequisites
- **Go 1.26+** (required for dependencies)
- macOS, Linux, or Windows
- Docker (for containerized deployment)

### 1. Setup Environment (Recommended)
```bash
# Clone and navigate to the project
cd go-gin.api.scaffold.minimal

# Run the comprehensive setup script
./start/setup-environment.sh
```

This script will:
- ✅ Install/verify Go 1.26+
- ✅ Initialize Go modules
- ✅ Fix import paths
- ✅ Download dependencies
- ✅ Test compilation
- ✅ Install development tools

### 2. Manual Setup (Alternative)
```bash
# Initialize Go modules
go mod init RepoUniqueNormalisedIdentifier
go mod tidy

# Test compilation
go build .
```

### 3. Configure Secrets (Optional)
```bash
# Set up your application secrets
./start/setup-secrets.sh
```

### 4. Run the API

**Local Development:**
```bash
# Start the development server
./start/run-local.sh

# Or directly with Go
go run .

# For hot reload during development
air
```

**Docker (Environment Configurable):**
```bash
# Development mode (default)
./start/run-docker.sh

# Production mode
ENVIRONMENT=production ./start/run-docker.sh

# Custom port
PORT=3000 ./start/run-docker.sh

# Custom environment and port
ENVIRONMENT=staging PORT=9000 ./start/run-docker.sh
```

The API will be available at:
- **API:** http://localhost:<port-number>
- **Health Check:** http://localhost:<port-number>/health/startup
- **Sample Endpoint:** http://localhost:<port-number>/v1/hello

## 📋 Features

### ✅ Minimal & Stateless
- **No database needed** - Pure stateless API; with one, the database check says whether it is reached
- **Secret management** - Secure configuration handling
- **Fast startup** - No database initialization delays
- **Hot reload** - Development server with automatic reloading (using `air`)
- **Docker ready** - Containerized deployment support

### ✅ Production Ready
- **Go + Gin Framework** - High-performance HTTP framework
- **Secret management system** - Local file and cloud-ready
- **Health checks** - Startup, liveness, readiness endpoints
- **API description** - a static OpenAPI file (`openapi.yaml`) at the repository root, not served at runtime
- **CORS support** - browsers may call the API only from the websites listed in the config file (none in quality assurance, staging and production)
- **No caching** - every reply says `Cache-Control: no-store`
- **Structured JSON logging** - Production-grade logging
- **Graceful shutdown** - a pod that leaves waits 15 seconds before the app is told to stop (the chart's `preStop` sleep), so the front door stops sending to it first; the app then has 30 seconds to finish the calls it holds, and the pod 120 seconds in all (`terminationGracePeriodSeconds`)
- **Security hardening** - Best practice security measures
- **Docker optimization** - Multi-stage builds, non-root user

### ✅ Development Features
- **Hot reload support** - Auto-restart on file changes (using `air`)
- **Environment-specific configurations** - development, quality assurance, staging and production configs
- **Cross-platform scripts** - Works on macOS, Linux, Windows
- **Comprehensive error handling** - Detailed error responses
- **Development tools** - Integrated gopls, debugging support

### ✅ Enterprise Features
- **CI/CD ready** - GitHub Actions, Azure DevOps pipelines
- **Kubernetes deployment** - Helm charts included
- **Environment variables** - 12-factor app compliance
- **Monitoring ready** - Health endpoints for orchestration
- **Tokenization support** - Template-based configuration

## 🔧 Local Development

### Environment Configuration
```bash
# Set environment variables (optional)
export ENVIRONMENT=development  # development, qualityassurance, staging, production
export PORT=<port-number>               # Server port
export DEBUG=true              # Enable debug logging
export LOG_LEVEL=debug         # Log level
```

### With Hot Reload (Recommended)
```bash
# Hot reload is automatically installed by setup-environment.sh
# Or install manually:
go install github.com/air-verse/air@latest

# Run with hot reload
air
```

### Testing
```bash
# Test individual packages
go build ./config
go build ./handlers
go build ./middleware

# Test main application
go build .

# Run tests
go test ./...
```

## 📁 Project Structure
```
go-gin.api.scaffold.minimal/
├── main.go                       # Application entry point and router
├── main_test.go                  # Router, logging and reply header tests
├── chart_test.go                 # Helm chart tests (checks, sizes, writable /tmp)
├── traces_test.go                # What the app's traces hold, and where they go
├── log_lines_test.go             # What the app's log lines hold, and where they go
├── go.mod                        # Go module definition
├── go.sum                        # Go module checksums
├── Dockerfile                    # Build, unit-test and runtime stages
├── openapi.yaml                  # Static OpenAPI description (not served)
├── secrets.example               # Example of the local secret files
├── config.development.json       # Development settings
├── config.qualityassurance.json  # Quality assurance settings
├── config.staging.json           # Staging settings
├── config.production.json        # Production settings
├── config/                       # Configuration management
│   └── config.go                # Config loading (defaults, config file, environment variables)
├── databasecheck/                # Database check
│   └── check.go                 # Whether the app reaches its database, asked before a move
├── handlers/                     # HTTP request handlers
│   ├── database.go              # Database check endpoint
│   ├── health.go                # Health check endpoints
│   └── hello.go                 # API v1 endpoints
├── health/                       # Health test
│   └── tester.go                # Runs the checks once a minute, keeps the result
├── middleware/                   # HTTP middleware
│   └── middleware.go            # Request name, request logging, panic recovery, no-store, CORS
├── observability/                # Logs, traces and metrics (OpenTelemetry)
├── secrets/                      # Secret management
│   └── secrets.go               # Secret loading (key-per-file mount)
├── acceptance-tests/             # Black-box tests of the running app, a Go module of their own; no part of the app or its image
├── start/                        # Local scripts
│   ├── setup-environment.sh     # Complete environment setup
│   ├── setup-secrets.sh         # Secret management setup
│   ├── run-local.sh             # Local development runner
│   └── run-docker.sh            # Docker deployment runner
├── infrastructure/               # Deployment
│   ├── Helm/                    # Kubernetes Helm chart and one values file per environment
│   ├── aws/secret-provider-class-*.yaml  # The same secrets for an app that runs on AWS
│   ├── azure-containers-pipelines.yml  # Azure DevOps pipeline
│   └── secret-provider-class-*.yaml    # Key Vault mount per environment
└── .github/                      # CI/CD pipelines
    └── workflows/               # GitHub Actions workflows
```

## 🔑 Secret Management

This scaffold reads secrets **key-per-file** from a tmpfs mount — the same pattern in local development and production. No secret is ever stored in this repo, the image, config files, a Kubernetes Secret, or an environment variable.

### Local Development
Run `./start/setup-secrets.sh` to create one file per secret under `~/.pellerex/secrets/RepoUniqueNormalisedIdentifier/` and `export SECRETS_MOUNT_PATH` to point at it (handled automatically by `./start/run-local.sh`). Each file's name is the secret key and its contents are the value:

```
~/.pellerex/secrets/RepoUniqueNormalisedIdentifier/
├── APISecretKey         # your-secret-key-here
├── Environment          # development
└── DbConnectionString   # Server=localhost;Database=...;User Id=sa;Password=...;TrustServerCertificate=True;
```

> **Note:** the scaffold reads `DbConnectionString` only for the database check (see Health Checks). An app made without a database has no such secret, and the check answers that it has none.

### Production
- Azure Key Vault, mounted into the pod by the Secrets Store CSI driver as tmpfs files at `/mnt/secrets-store` (key-per-file) — the Go equivalent of .NET's `AddKeyPerFile`.
- tmpfs only: secrets never touch etcd or the process environment.
- `infrastructure/secret-provider-class-*.yaml` names the vault (tokenised per env) and the secrets the app reads, never their values. EngineeringOps fills in the list of secrets when it makes the app: Environment, a starter secret it puts in every vault, and DbConnectionString when a database is made with the app. An app made without a vault does not mount these files, so it reads no vault secret. The values themselves never appear in the repo or image.
- `infrastructure/aws/secret-provider-class-*.yaml` lists the same secrets for an app that runs on AWS. They come from AWS Secrets Manager, in files with the same names, so the app's code stays the same.

## 🐳 Docker Deployment

### Environment-Aware Docker Deployment
```bash
# Development mode (default)
./start/run-docker.sh

# Production mode  
ENVIRONMENT=production ./start/run-docker.sh

# Custom configuration
ENVIRONMENT=staging PORT=9000 ./start/run-docker.sh
```

### Manual Docker Commands
```bash
# Build the image
docker build -t RepoUniqueNormalisedIdentifier .

# Run the container with environment configuration
docker run -d \
    --name RepoUniqueNormalisedIdentifier-api \
    -p <port-number>:<port-number> \
    -e ENVIRONMENT=development \
    -e PORT=<port-number> \
    -e SECRETS_MOUNT_PATH=/mnt/secrets-store \
    -v ~/.pellerex/secrets/RepoUniqueNormalisedIdentifier:/mnt/secrets-store:ro \
    RepoUniqueNormalisedIdentifier
```

## 🏥 Health Checks

The API runs a health test straight away and then once a minute, and answers three addresses from its last result with one word: `Healthy` (200) or `Unhealthy` (503).

- **Startup:** `GET /health/startup` - `Healthy` once the first test has finished, whatever it found
- **Liveness:** `GET /health/live` - `Healthy` when the last test passed
- **Readiness:** `GET /health/ready` - `Healthy` when the last test passed

Each test writes one log line, for example `Health test passed: database 12 ms` or `Health test failed: database failed after 10000 ms (did not answer within 10000 ms)`. What failed and why is in that line only, never in the answer. Requests to the three addresses write no request line and get no trace span, so they add no request record to Application Insights.

A new app has nothing to test. When it gains something it cannot work without, give the check to the tester `main.go` builds:

```go
healthTester := health.NewTester(logger, health.Check{Name: "database", Test: database.PingContext})
```

The chart's Kubernetes checks act on the test: the pod is taken out of traffic after two failed checks in a row (about two minutes) and restarted after five (about 5 minutes).

### Database check

Before Pellerex moves the app's compute to its other cloud, its move job asks the app's copy there whether it reaches its database, at `GET /health/database`. The answer is one word, in JSON:

- `{"database": "reached"}` (200): the database answered `SELECT 1` within 5 seconds
- `{"database": "not-reached"}` (503): the query failed, or the database did not answer within 5 seconds
- `{"database": "none"}` (200): the app has no `DbConnectionString`, so it has no database

The check reads without saving anything, opens its own connection for each ask and closes it once answered, and holds one connection at most. It works with SQL Server, the database Pellerex makes for an app, and reads `DbConnectionString` in the form Pellerex writes it. The answer never names the server, the database or what went wrong: a failed check writes one warning line saying why, for example `Database check: the database did not answer within 5 seconds`, `Database check: the database was not reached (ECONNREFUSED)` or `Database check: the database was not reached (SQL error 18456)`, and never writes the connection string, the server, the user or the password. Why the driver failed is given in codes alone, because its text names the server and SQL Server's messages can name the user: SQL Server's errors by number, a failure on the way to the server by the system's code (such as `ECONNREFUSED`, or `ENOTFOUND` when the server's name is not found), and `a failure with no code` for anything else.

The check is not part of the health test, and Kubernetes never calls it: a database that is down never restarts the app's copies or takes them out of traffic. Unlike the three health addresses, a call to it keeps its request line and trace span. The app checks no caller here: who may ask it is decided at Pellerex's front door.

## 📚 API Documentation

### Endpoints

#### `GET /v1/hello`
Returns hello message with configuration information.

**Response:**
```json
{
  "message": "Hello from RepoUniqueNormalisedIdentifier!",
  "timestamp": "2024-09-05T10:30:00Z",
  "version": "v1", 
  "environment": "development",
  "score": 110,
  "configuration": {
    "debug": true,
    "log_level": "debug"
  },
  "dbConnectionStringConfigured": false
}
```

### API Description
- **OpenAPI file:** `openapi.yaml` at the repository root, where the Pellerex Standards scan looks for it. Keep it in step with the handlers under `handlers/`.
- **Not served at runtime:** the API has no documentation page and no address that returns this file.

## ⚙️ Configuration

### Configuration Files
- `config.development.json` - Development (your own computer)
- `config.qualityassurance.json` - Quality assurance
- `config.staging.json` - Staging
- `config.production.json` - Production

The files sit at the repository root and are copied into the image. `ENVIRONMENT` picks the file.

### Environment Variables
- `ENVIRONMENT` - Environment name (development, qualityassurance, staging, production)
- `PORT` - API port (default: <port-number>)
- `DEBUG` - Enable debug mode (true/false)
- `LOG_LEVEL` - Logging level (debug, info, warn, error)

### Websites Allowed To Call The API (CORS)
- `cors_allowed_origins` in each config file lists the websites whose browsers may call the API, for example `["https://app.example.com"]`. Each entry starts with `http://` or `https://`.
- The list is empty in quality assurance, staging and production, so the API adds no CORS handling and sends no CORS headers. The development file lists localhost addresses.
- `cors_allowed_methods` and `cors_allowed_headers` beside it set what those websites may send. Credentials (cookies) are never allowed: a caller's token travels in the `Authorization` header.
- No environment variable sets the list: change it in the config file.

### Caching
Every reply carries `Cache-Control: no-store`, health, not-found and error replies included, so no browser or proxy keeps a copy.

## 🚀 Deployment

### Kubernetes Deployment
The chart is in `infrastructure/Helm`, with one values file per environment. The CD workflow deploys it to quality assurance, then staging, then production. By hand:

```bash
# Deploy to quality assurance
helm install RepoUniqueNormalisedIdentifier ./infrastructure/Helm \
    -f ./infrastructure/Helm/values.qualityassurance.yaml

# Deploy to production
helm install RepoUniqueNormalisedIdentifier ./infrastructure/Helm \
    -f ./infrastructure/Helm/values.production.yaml
```

Each values file declares the app container sizes under `resources`: in production it asks for 50m of processor and 384Mi of memory, with a memory limit of 768Mi, and with its collector sidecar's 10m the pod asks for 60m, a sixteenth of a processor core; in quality assurance and staging 10m and 64Mi, with a limit of 256Mi. There is no processor limit. The app runs on a read-only disk with two writable folders: `/var/log/app` for the log files and `/tmp`. The pod carries no Kubernetes service account token (`automountServiceAccountToken: false`): the app and its collector never call the Kubernetes API, and the vault is read with the node's own identity.

### Container Deployment
```bash
# Build and deploy using provided scripts
# Environment-aware Docker deployment included
./start/run-docker.sh

# Or with custom configuration
ENVIRONMENT=production PORT=8080 ./start/run-docker.sh
```

## 🧪 Testing

### Run Tests
```bash
# Run all tests
go test ./...

# Run tests with coverage, counting every line any test runs (as the build does)
go test -v ./... -coverpkg=./... -coverprofile=coverage.out
go tool cover -html=coverage.out -o coverage.html
```

Every build, on GitHub and on Azure DevOps, runs these tests in the Dockerfile's `unit-tests` stage and keeps their results (JUnit XML) and line coverage (Cobertura XML) as the `test-coverage` artifact, which Pellerex shows on the app's Test Coverage tab. A failing test stops the build, so no image is published.

### Acceptance Tests

`acceptance-tests/` holds the app's acceptance tests: black-box tests that call the running app over HTTP, as any client does, and never import its code. They are a Go module of their own, so nothing they use reaches the app or its image, and `go test ./...` at the root still runs the unit tests alone.

- **The machinery is one library.** `cdn.pellerex.com/golang/testing`, Pellerex's testing library for Go, holds in its `acceptance` package the client the tests call the app with, set-up and tear-down, the program that runs the tests, the checks every run makes, and the adapter that writes the result file. `acceptance-tests/go.mod` names its version, so moving to a new version is `go get` with that version in `acceptance-tests/`. It takes no other module.
- **Every test has a type**, and the folder its file is in is the type: `release/`, `acceptance/`, or `shared/` for a test of both. Release tests are the only ones that ever run against a deployed copy, so they must be safe on live: light, and touching only data they create. Acceptance tests run only against a local copy. A test file anywhere else in `acceptance-tests/`, or a test in a file whose name does not end in `_test.go`, makes the run an error.
- **Every test has a name of its own.** The result file keeps a test by its name alone, so two tests with one name, even in different folders, make the run an error. A subtest is a test of its own there.
- **Run a set** against a running copy of the app, with the Go version of `acceptance-tests/go.mod` or a later one installed:
  ```bash
  acceptance-tests/run.sh --type Acceptance --target http://localhost:<port-number> --out result.json
  ```
  It ends with 0 when every test passed, 1 when a test failed, and 2 when the run itself broke. The result file holds every test with every request it sent and every response it got, with secrets taken out. The first run fetches the library from Pellerex's public address, with no sign-in; when it cannot be fetched or built, the run ends with 2 and Go's errors, and no result file. A panic, `os.Exit` or `log.Fatal` in a test ends every test of its folder, so it makes the run an error that names the test.
- **Call the app** with `acceptance.NewClient(t)`, using paths without a leading slash, such as `v1/hello`. When the run has a credential, a folder of files named in `ACCEPTANCE_TESTS_CREDENTIALS`, the client sends it.
- **Set-up and tear-down.** Name each record a test creates with `acceptance.NameRecord(t, "kind")`, create it through the app's API, and register how to remove it with `acceptance.RemoveAfterTest(t, name, ...)`. Tear-down removes it after the test, even when the test fails. A record it could not remove fails the test, and the run's result names it, so it can be found by the run's id and removed by hand.
- **Examples:** one Release test (`release/correlation_id_test.go`), one Acceptance test (`acceptance/health_routes_test.go`), and one of both (`shared/sample_route_test.go`).
- **`standup.yaml`** tells the stand-up tool how to start this app in a container for a local run.

### Manual Testing
```bash
# Test health endpoint
curl http://localhost:<port-number>/health/startup

# Test API endpoint
curl http://localhost:<port-number>/v1/hello
```

### Linting and Code Quality
```bash
# Run linting checks
go vet ./...
go fmt ./...

# Install additional linting tools
go install github.com/golangci/golangci-lint/cmd/golangci-lint@latest
golangci-lint run
```

## 📊 Logging & Observability

Config-as-code plus Serilog-equivalent structured logging — capability parity with the .NET scaffold.

### Configuration (config-as-code)
Precedence: in-code defaults → `config.{ENVIRONMENT}.json` → environment variables. Everything in
the config file (port, debug, `log_level`, CORS, monitoring, logging) takes effect; env vars override
for containers/CI. A missing config file warns and falls back to defaults (non-fatal).

### Logging — three sinks (like .NET Serilog)
Structured logging via Go's stdlib `log/slog`, fanned out to:
1. **Console** — JSON to stdout (always); collected by Kubernetes.
2. **Files** — daily-rolling `log-<date>.log` (text) + `log-<date>.json` (JSON) under
   `logging.file_directory`, pruned after `retention_days`. Under the read-only root filesystem the
   directory is a writable `emptyDir` volume (`/var/log/app`) mounted by the Helm chart.
3. **Azure Application Insights** — every record is bridged to OpenTelemetry logs and exported
   (alongside traces + metrics) to App Insights. On a shard that names its node collector (AWS), the
   same bridge sends the records there instead (see The shard's node collector).

Every record is enriched with `service.name`, `service.version`, `deployment.environment`. The
minimum level is config-driven, and a line below it goes to none of the three. In what is sent to
Application Insights or to the node collector, bytes that are no text (no UTF-8) are replaced, so a
record can always be sent.

**Every request has a correlation id.** A caller's `X-Correlation-Id` is taken as sent when it is at
most 128 characters of ASCII letters, digits, hyphens, underscores and dots. Any other, or none, is
replaced with a new one. The id goes back on the reply in the same header, and every record logged
with the request's context carries it as `CorrelationId`.

**Log inside a request with the request's context.** Use `logger.InfoContext(c.Request.Context(), ...)`
(and `DebugContext`, `WarnContext`, `ErrorContext`), not `logger.Info(...)`. The context carries the
request's trace id and its correlation id, so the record can be read together with its request in
App Insights. A record logged without it reaches App Insights but is tied to no request.

**A panic inside a request is logged, not only printed.** `middleware.RecoveryMiddleware` answers 500
and writes one error record with `exception.type`, `exception.message` and `exception.stacktrace`,
under the request's trace id. It is registered after `LoggingMiddleware` (see `newRouter` in
`main.go`), so the request that crashed still gets its `HTTP request` line, with status 500.

### App Insights delivery (GO-D7)
Go has no in-process App Insights SDK, so telemetry flows **app → OTLP → OpenTelemetry Collector →
Azure Monitor**. The Helm chart runs the Collector as a **sidecar** (`otelCollector.enabled: true`)
configured with the `azure_monitor` exporter and the per-env connection string; the app sends OTLP to
it via `OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318`. An app made without the monitoring step
has a placeholder in place of the connection string, so its collector gets the `nop` exporter instead:
the sidecar stays up and keeps none of what the app sends. The sidecar is one the cluster manages (an
init container with `restartPolicy: Always`), so when a pod stops the collector is told to stop only
after the app has stopped, and the records the app sends as it stops still reach Azure Monitor. To
use a shared cluster gateway instead of a per-pod sidecar, set `otelCollector.enabled: false` and
point `OTEL_EXPORTER_OTLP_ENDPOINT` at the gateway service.

### The shard's node collector (MC-D4)
On a shard that names its node collector (`nodeCollectorEndpoint` in the values files: empty in every
values file here, `http://customer-apps-collector.monitoring:4317` on AWS, the collector for customer
apps), the chart gives the app `OTEL_EXPORTER_OTLP_ENDPOINT` with that address and
`OTEL_EXPORTER_OTLP_PROTOCOL=grpc`, and the app sends its traces and its log lines there over OTLP gRPC
(`observability/nodecollector.go`). The collector writes them to the app's own store, which the
Pellerex portal's Logs page reads. With the address empty, none of this runs: the app sends to the
collector beside it, as above.

**The traces** are the server span of each request, a client span for each call made with
`http.DefaultClient`, and one for the database check's query. A client the app builds itself shows
its calls once its transport is wrapped with `otelhttp.NewTransport`. No span holds query text: each
address is cut at the question mark. The database check's span names SQL Server, the server, its port and the database, which the
dependency map draws the app's edge to its database from, and never the user, the password or the
driver's text: a failed query's span gives the failure's code alone. Every trace is kept.

**The log lines** are the ones the console shows, from `log_level` up, with the same text and names.
They still go to the console and the files too.

**Every record names its request.** The request's own span, each line logged with the request's
context, and the span of each call made out with it carry `RequestOperation`: the method and the
route, such as `GET /v1/orders/{id}`, never the address as it was called. The Logs page finds and
groups records by it. A call that matches no route carries its method alone, and a line written
outside a request carries no name. The console and the files do not hold it.

**What one send holds.** The collector takes at most 4 MB in one call and refuses a larger one whole,
so the app sends at most 50 lines or spans in a call (`observability/sendablerecords.go`). A line's
text and its `exception.stacktrace` are cut at 32,768 bytes, and any other value at 4,096; a cut value
ends in `[cut]`.

**The app never waits for the collector.** Spans and lines wait in queues the requests never wait on.
When the collector does not answer, a full queue drops records. What is still held is sent as the app
stops, within 5 seconds.

### Logging settings
| Setting | config.{env}.json | Env var | Default |
|---|---|---|---|
| Level | `log_level` | `LOG_LEVEL` | info |
| File sink on | `logging.file_enabled` | `LOG_FILE_ENABLED` | true |
| File directory | `logging.file_directory` | `LOG_FILE_DIRECTORY` | `logs` (local) / `/var/log/app` (cluster) |
| Retention (days) | `logging.retention_days` | `LOG_RETENTION_DAYS` | 31 |

## 🛠️ Troubleshooting

### Common Issues

#### Go Version Compatibility
```bash
# Check Go version (requires 1.26+)
go version

# Upgrade Go on macOS
brew upgrade go

# Upgrade Go on Linux
./start/setup-environment.sh
```

#### Import Path Issues
```bash
# Fix tokenized imports automatically
./start/setup-environment.sh

# Or manually check for RepoUniqueNormalisedIdentifier references
grep -r "RepoUniqueNormalisedIdentifier" . --exclude-dir=.git
```

#### Compilation Errors
```bash
# Test individual packages
go build ./config
go build ./handlers
go build ./middleware

# Clean and rebuild
go clean -cache
go mod tidy
go build .
```

#### Docker Issues
```bash
# Build with no cache
docker build --no-cache -t RepoUniqueNormalisedIdentifier .

# Check container logs
docker logs RepoUniqueNormalisedIdentifier

# Environment configuration
ENVIRONMENT=development PORT=<port-number> ./start/run-docker.sh
```

### Performance Monitoring
- **Structured Logging**: JSON-formatted logs with correlation IDs
- **Request Tracking**: HTTP request/response logging middleware
- **Health Metrics**: Built-in health check endpoints

### Health Monitoring
- **Kubernetes-ready**: Health probes for orchestration
- **Custom Implementations**: Configurable health check logic
- **Real-time Monitoring**: Integration-ready endpoints

### No Database Setup Required
This scaffold is **stateless** and requires no database setup. Perfect for:
- **Microservices**: Single-responsibility services
- **API Gateways**: Request routing and transformation
- **Serverless Functions**: Stateless compute workloads
- **Demo Applications**: Quick prototypes and POCs

## 🔧 Scaffold Features Applied

This scaffold provides a **production-ready, minimal API** architecture:

### ✅ What's Included
- **Go + Gin Framework**: High-performance HTTP web framework
- **Stateless Design**: Pure API responses without persistent storage
- **Secret Management**: Local file and cloud-ready secret loading
- **Configuration Management**: Environment-specific JSON configurations
- **Docker Support**: Multi-stage builds with environment configuration
- **Health Endpoints**: Kubernetes-ready health probes
- **CORS Support**: Cross-origin resource sharing middleware
- **Structured Logging**: JSON logging with request correlation
- **Hot Reload**: Development server with automatic restart
- **Comprehensive Setup**: Automated environment configuration

### 🎯 Perfect For
- **Microservices Architecture**: Lightweight, focused services
- **API Gateway Pattern**: Request routing and transformation
- **Cloud-native Applications**: Container-ready deployments
- **Serverless Workloads**: Stateless compute functions
- **Rapid Prototyping**: Quick API development and testing

### 🚀 Getting Started Summary
```bash
# 1. One-command setup
./start/setup-environment.sh

# 2. Run locally
go run .

# 3. Or with Docker
./start/run-docker.sh

# 4. Test endpoints
curl http://localhost:<port-number>/health/startup
curl http://localhost:<port-number>/v1/hello
```

---

## 📋 Quick Reference

| Component | Endpoint | Purpose |
|-----------|----------|---------|
| Health Check | `/health/startup` | Application initialization |
| Health Check | `/health/live` | Liveness probe |
| Health Check | `/health/ready` | Readiness probe |
| Database Check | `/health/database` | Whether the app reaches its database, asked by Pellerex before a move |
| API | `/v1/hello` | Sample API endpoint |

**Environment Configuration:**
- `ENVIRONMENT`: development, qualityassurance, staging, production
- `PORT`: Server port (default: <port-number>)
- `LOG_LEVEL`: debug, info, warn, error

---

*Enterprise-grade Go API scaffold for modern cloud-native applications*

With **pellerex**, it only takes less than 2 minutes for your APIs to be up and running on the Cloud, and you can start building your product straight away.

**pellerex** provides your teams with the below capabilities out of the box:
- API scaffolds built in a variety of languages currently Python and .NET
- Versioning of the APIs
- Route documentation in a static OpenAPI file (`openapi.yaml`) kept in the repository
- Codified configuration management across all different environments
- Secret management backed by secure key-vaults
- Protected endpoints: the Pellerex gateway checks each caller before the call reaches your API (this scaffold has no sign-in check of its own)
- Immediate access to an API route to start consuming your repository endpoints
- Fully automated CI/CD pipelines to build and deploy your models and APIs, which will make them available to your clients within a few minutes
- Access to a database of your choice for your APIs
- Availability of large memory for your APIs running heavy-duty AI models

You can find more information on Pellerex.com

---

*Made with ❤️ by [Pellerex.com](pellerex.com/)*

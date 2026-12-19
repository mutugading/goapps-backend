// Package main is the entry point for the Payroll service.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	payrollv1 "github.com/mutugading/goapps-backend/gen/payroll/v1"
	additionapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/addition"
	attendanceapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/attendance"
	auditlogapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/auditlog"
	calendarapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/calendar"
	distributionapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/distribution"
	empsyncreadapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/empsyncread"
	masterapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/master"
	periodapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/period"
	reconapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/recon"
	reportapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/report"
	rulesetapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/ruleset"
	runapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/run"
	"github.com/mutugading/goapps-backend/services/payroll/internal/application/runprogress"
	subsidyapp "github.com/mutugading/goapps-backend/services/payroll/internal/application/subsidy"
	grpcdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/grpc"
	httpdelivery "github.com/mutugading/goapps-backend/services/payroll/internal/delivery/httpdelivery"
	auditinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/audit"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/config"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/postgres"
	redisinfra "github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/redis"
	"github.com/mutugading/goapps-backend/services/payroll/internal/infrastructure/tracing"
)

// Version is set at build time via -ldflags.
var Version = "dev"

func main() {
	if err := run(); err != nil {
		log.Fatal().Err(err).Msg("Service failed")
	}
}

// run contains the main application logic, separated for cleaner error handling.
func run() error {
	setupLogger()

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	log.Info().
		Str("service", cfg.App.Name).
		Str("version", cfg.App.Version).
		Str("environment", cfg.App.Env).
		Msg("Starting Payroll service")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Setup tracing (optional).
	cleanupTracing := setupTracing(ctx, cfg)
	defer cleanupTracing()

	return startServers(ctx, cfg)
}

// setupLogger configures the application logger.
func setupLogger() {
	zerolog.TimeFieldFormat = time.RFC3339
	if os.Getenv("APP_ENV") == "development" {
		log.Logger = log.Output(zerolog.ConsoleWriter{Out: os.Stderr})
	}
}

// setupTracing initializes tracing and returns a cleanup function.
func setupTracing(ctx context.Context, cfg *config.Config) func() {
	tracingProvider, err := tracing.NewProvider(ctx, &cfg.Tracing, cfg.App.Name, cfg.App.Version)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to setup tracing, continuing without it")
		return func() {}
	}

	if tracingProvider == nil {
		return func() {}
	}

	return func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		if err := tracingProvider.Shutdown(shutdownCtx); err != nil {
			log.Warn().Err(err).Msg("Failed to shutdown tracing provider")
		}
	}
}

// rulesFunc wires the rule set loader (T016a) into the run service.
func rulesFunc(ctx context.Context, tx *sql.Tx, q runapp.Query, ruleSetID int) (runapp.Rules, error) {
	rr, err := postgres.NewRuleSetLoader().Load(ctx, tx, postgres.RuleQuery{RuleSetID: ruleSetID, CompanyID: q.CompanyID,
		Division: q.Division, YYMM: q.YYMM})
	if postgres.IsRuleError(err) {
		return runapp.Rules{}, fmt.Errorf("%w: %w", runapp.ErrRuleIncomplete, err)
	}
	if err != nil {
		return runapp.Rules{}, err
	}
	return runapp.Rules{Set: rr.Rules, Tax: rr.Tax, Subsidy: rr.Subsidy}, nil
}

// bankText loads the company part of the bank file text from PAYROLL_REPORT_* at request time (T030d), so a missing
// setting fails the export with a clear message instead of keeping the server from starting. The division part
// (branch, escrow account, signers) is read from pyr_report_division by the export itself (D-121 (2)).
func bankText(transferDate time.Time) (reportapp.BankText, error) {
	rc, err := config.LoadReport()
	if err != nil {
		return reportapp.BankText{}, err
	}
	return reportapp.NewBankText(rc, transferDate), nil
}

// setupAuthRedis connects to IAM's Redis (token blacklist + permission cache); nil when unreachable.
func setupAuthRedis(cfg *config.Config) *redisinfra.TokenBlacklist {
	bl, err := redisinfra.NewTokenBlacklist(&cfg.AuthRedis)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to connect to auth Redis, continuing without token blacklist and permission cache")
		return nil
	}
	return bl
}

func closeAuthRedis(bl *redisinfra.TokenBlacklist) {
	if err := bl.Close(); err != nil {
		log.Warn().Err(err).Msg("Failed to close auth Redis connection")
	}
}

// startServers starts the gRPC and HTTP servers and handles graceful shutdown.
func startServers(ctx context.Context, cfg *config.Config) error {
	db, err := postgres.NewConnection(&cfg.Database)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := db.Close(); cerr != nil {
			log.Warn().Err(cerr).Msg("Failed to close database")
		}
	}()

	idemStore := postgres.NewIdempotencyStore(db, cfg.PII.EncKey)
	go idemStore.RunPurgeLoop(ctx, time.Hour, 24*time.Hour) // expired Idempotency-Keys (D-19, T007f)

	// Auth Redis is optional (graceful degradation, same as finance): without it no blacklist check and
	// permissions come from the JWT claims only (D-73 (3)).
	var blacklist grpcdelivery.TokenBlacklistChecker
	var permsReader grpcdelivery.PermissionsReader
	if bl := setupAuthRedis(cfg); bl != nil {
		defer closeAuthRedis(bl)
		blacklist, permsReader = bl, bl
	}

	grpcServer, err := grpcdelivery.NewServer(&cfg.Server, &cfg.JWT, postgres.NewScopeResolver(db), idemStore, blacklist, permsReader)
	if err != nil {
		return err
	}

	// T220 (D-122): WatchRunProgress is server-streaming, so the unary chain does not run; the stream gets the same
	// auth → permission → buf.validate checks (fail closed).
	validation, err := grpcdelivery.ValidationInterceptor()
	if err != nil {
		return err
	}
	streamAuth := grpcdelivery.UnaryAsStreamAuth(
		grpcdelivery.AuthInterceptor(&cfg.JWT, postgres.NewScopeResolver(db), blacklist, permsReader),
		grpcdelivery.PermissionInterceptor(), validation)

	masterSvc := masterapp.NewService(db, postgres.NewMasterRepository(), auditinfra.NewWriter(), cfg.PII.EncKey, cfg.PII.HMACKey).WithComponents(postgres.NewComponentRepository()).WithAttachments(postgres.NewAttachmentRepository())
	auditWriter := auditinfra.NewWriter()
	runSvc := runapp.NewService(db, rulesFunc, auditWriter)
	periodSvc := periodapp.NewService(db, auditWriter, runSvc)
	reportSvc := reportapp.NewService(db, auditWriter)
	payrollv1.RegisterPayrollServiceServer(grpcServer.GRPCServer(), grpcdelivery.NewPayrollHandler(
		grpcdelivery.NewMasterHandler(masterSvc),
		grpcdelivery.NewRunHandler(runSvc, periodSvc, postgres.NewRunQuery(db)).
			WithDiff(reconapp.RunDiffSource{DB: db, Rules: rulesFunc}).
			WithReports(reportSvc, cfg.PII.EncKey, bankText).
			WithGL(reportSvc).
			WithGLWriter(reportSvc).
			WithGLLayout(reportSvc).
			WithReportDivisions(reportSvc).
			WithDistribution(distributionapp.NewService(db, auditWriter, nil, config.SMTPConfig{})).
			WithRuleSets(rulesetapp.NewService(db, auditWriter)).
			WithAttendance(attendanceapp.NewService(db, auditWriter)).
			WithAuditLog(auditlogapp.NewService(db)).
			WithEmpSync(empsyncreadapp.NewService(db)).
			WithSubsidy(subsidyapp.NewService(db, auditWriter)).
			WithAddition(additionapp.NewService(db, auditWriter)).
			WithCalendar(calendarapp.NewService(db, auditWriter).WithRules(runSvc)).
			WithProgress(runprogress.New(), streamAuth)))

	// Start gRPC server.
	go func() {
		if err := grpcServer.Start(); err != nil {
			log.Error().Err(err).Msg("gRPC server failed")
		}
	}()

	// Start HTTP server (health, readiness, liveness, metrics) with CORS config.
	httpServer := httpdelivery.NewServer(&cfg.Server,
		httpdelivery.WithCORS(cfg.CORS.AllowedOrigins, cfg.CORS.MaxAge),
	)
	go func() {
		if err := httpServer.Start(ctx); err != nil {
			log.Warn().Err(err).Msg("HTTP server stopped")
		}
	}()

	// Wait for shutdown signal.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Info().Msg("Shutting down servers...")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()

	if err := httpServer.Stop(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("HTTP server shutdown error")
	}

	grpcServer.Stop()

	log.Info().Msg("Server shutdown complete")
	return nil
}

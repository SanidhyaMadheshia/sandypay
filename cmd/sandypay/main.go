package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"sandypay/internal/checkout"
	"sandypay/internal/fakebank"
	"sandypay/internal/httpapi"
	"sandypay/internal/kafka"
	"sandypay/internal/payment"
	"sandypay/internal/postgres"
	"sandypay/internal/webhook"
)

const localAPIKey = "sk_test_sandypay_local_only"

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if len(os.Args) != 2 {
		fmt.Println("usage: sandypay [migrate|seed|serve|relay|reconcile|notify|settle]")
		os.Exit(2)
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, env("DATABASE_URL", "postgres://sandypay:sandypay_local_only@127.0.0.1:55432/sandypay?sslmode=disable"))
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		log.Fatal(err)
	}

	switch os.Args[1] {
	case "migrate":
		err = migrate(ctx, pool)
	case "seed":
		store := postgres.New(pool)
		err = store.Seed(ctx, "m_bookmyshow", "BookMyShow Clone", localAPIKey)
		if err == nil {
			_, err = store.CreateBankAccount(ctx, "sandy@sandypay", "Sandy Demo", "1234", 1_000_000)
			if errors.Is(err, postgres.ErrAccountExists) {
				err = nil
			}
		}
		if err == nil {
			slog.Info("seeded", "merchant_id", "m_bookmyshow", "api_key", localAPIKey,
				"bank_account", "sandy@sandypay", "upi_pin", "1234", "balance", "₹10000.00")
		}
	case "serve":
		err = serve(ctx, pool)
	case "relay":
		err = relay(ctx, pool)
	case "reconcile":
		err = reconcile(ctx, pool)
	case "notify":
		err = notify(ctx, pool)
	case "settle":
		// shortcut: one-shot payout of everything captured so far; schedule with cron for T+1 batches.
		var settlements []postgres.Settlement
		settlements, err = postgres.New(pool).Settle(ctx, time.Now().UTC())
		for _, st := range settlements {
			slog.Info("settled", "settlement_id", st.ID, "merchant_id", st.MerchantID, "amount_minor", st.AmountMinor)
		}
		if err == nil && len(settlements) == 0 {
			slog.Info("nothing to settle")
		}
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if _, err := pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	entries, err := os.ReadDir("migrations")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		var applied bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE name=$1)`, name).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		schema, err := os.ReadFile(filepath.Join("migrations", name))
		if err != nil {
			return err
		}
		quotedName := strings.ReplaceAll(name, "'", "''")
		sql := "BEGIN;\n" + string(schema) + "\nINSERT INTO schema_migrations (name) VALUES ('" + quotedName + "');\nCOMMIT;"
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		_, err = conn.Conn().PgConn().Exec(ctx, sql).ReadAll()
		conn.Release()
		if err != nil {
			return fmt.Errorf("apply %s: %w", name, err)
		}
		slog.Info("migration applied", "name", name)
	}
	return nil
}

func serve(ctx context.Context, pool *pgxpool.Pool) error {
	store := postgres.New(pool)
	service := payment.NewService(store, fakebank.New(store))
	checkoutService := checkout.NewService(store, service)
	metrics := httpapi.NewMetrics(store.Gauges)
	handler := httpapi.New(service, checkoutService, store, slog.Default(), metrics)
	// Metrics live on a separate loopback-only port so they are never exposed with the public API.
	admin := &http.Server{Addr: env("ADMIN_ADDR", "127.0.0.1:9100"), Handler: metrics, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := admin.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("admin server", "error", err)
		}
	}()
	defer admin.Close()
	srv := &http.Server{
		Addr:              env("HTTP_ADDR", "127.0.0.1:8080"),
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	slog.Info("SandyPay API listening", "addr", srv.Addr)
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func relay(ctx context.Context, pool *pgxpool.Pool) error {
	brokers := strings.Split(env("KAFKA_BROKERS", "127.0.0.1:19092"), ",")
	if err := kafka.EnsureTopic(ctx, brokers, kafka.DefaultTopic); err != nil {
		return err
	}
	r := kafka.NewRelay(pool, brokers, kafka.DefaultTopic)
	defer r.Close()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("outbox relay running", "topic", kafka.DefaultTopic)
	return r.Run(ctx)
}

func reconcile(ctx context.Context, pool *pgxpool.Pool) error {
	store := postgres.New(pool)
	service := payment.NewService(store, fakebank.New(store))
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	slog.Info("payment reconciler running")
	for {
		n, err := service.ResolvePending(ctx)
		if err != nil {
			slog.Error("reconcile", "error", err)
		}
		if n > 0 {
			slog.Info("reconciled payments", "count", n)
		}
		if n, err := store.ExpireOrders(ctx, time.Now().UTC()); err != nil {
			slog.Error("expire orders", "error", err)
		} else if n > 0 {
			slog.Info("expired orders", "count", n)
		}
		if n, err := service.ProcessRefunds(ctx); err != nil {
			slog.Error("process refunds", "error", err)
		} else if n > 0 {
			slog.Info("processed refunds", "count", n)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func notify(ctx context.Context, pool *pgxpool.Pool) error {
	store := postgres.New(pool)
	brokers := strings.Split(env("KAFKA_BROKERS", "127.0.0.1:19092"), ",")
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 2)
	go func() { errCh <- webhook.ConsumeEvents(ctx, brokers, kafka.DefaultTopic, store) }()
	go func() { errCh <- webhook.NewDispatcher(store).Run(ctx) }()
	slog.Info("webhook notifier running")
	return <-errCh
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Command worker is the Servd backend's background process (RFC §2c.i, role "worker"). It runs
// off the SAME image as cmd/api, selected by PROCESS_ROLE=worker. Its job is to drain the
// transactional outbox and fan events out to realtime subscribers (SSE), and — in later phases —
// to process webhooks, renewals, payouts, AI-Snap jobs and outbound email. A stopped worker's
// only symptom is silence: no events reach clients even though writes still commit. It connects
// only (never migrates); migrations are the separate pre-start `cmd/migrate up`.
package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"servd/backend/internal/modules/aisnap"
	"servd/backend/internal/modules/order"
	"servd/backend/internal/modules/payment"
	"servd/backend/internal/modules/payout"
	"servd/backend/internal/modules/subscription"
	"servd/backend/internal/modules/wallet"
	"servd/backend/internal/platform/config"
	"servd/backend/internal/platform/exportjob"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/metrics"
	"servd/backend/internal/platform/mongo"
	"servd/backend/internal/platform/outbox"
	"servd/backend/internal/platform/postgres"
	"servd/backend/internal/platform/queue"
	"servd/backend/internal/platform/redis"
	"servd/backend/internal/platform/scheduledemails"
	"servd/backend/internal/platform/sse"
	"servd/backend/internal/server"
)

func main() {
	if err := run(); err != nil {
		logging.New("development").Error("worker startup failed", "err", err.Error())
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := logging.New(cfg.Env).With("role", "worker")
	log.Info("booting worker", "env", cfg.Env)

	bootCtx, cancel := context.WithTimeout(context.Background(), cfg.PostgresTimeout+cfg.RedisTimeout+10*time.Second)
	defer cancel()

	// Postgres — the outbox lives here; connect-only.
	pg, err := postgres.Connect(bootCtx, postgres.Config{
		URL:      cfg.DatabaseURL,
		Timeout:  cfg.PostgresTimeout,
		MaxConns: cfg.PGMaxConns,
		MinConns: cfg.PGMinConns,
	})
	if err != nil {
		return err
	}
	defer pg.Close()
	log.Info("postgres connected")

	// Redis — SSE fan-out channels + backlog + the AI-Snap work queue.
	rc, err := redis.Connect(bootCtx, cfg.RedisURL, cfg.RedisTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	log.Info("redis connected")

	// Mongo — AI-Snap jobs live here; the extraction consumer reads/writes them. Connect-only.
	mc, err := mongo.Connect(bootCtx, cfg.MongoURI, cfg.MongoDB, cfg.MongoTimeout)
	if err != nil {
		return err
	}
	defer func() { _ = mc.Disconnect(context.Background()) }()
	log.Info("mongo connected")

	// Build the realtime pipeline: outbox → SSE dispatcher → Redis channels.
	hub := sse.NewHub(rc.Raw(), log)
	sseDispatcher := sse.NewDispatcher(hub)
	// Provider registry: shared by the OTP mailer (below) and the money-movement schedulers.
	registry := server.BuildWorkerProviders(pg.Pool(), rc.Raw(), cfg, log)
	dispatcher := server.BuildWorkerOutboxDispatcher(pg.Pool(), rc.Raw(), registry, sseDispatcher, cfg, log)
	worker := outbox.NewWorker(pg.Pool(), dispatcher, log)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Report the outbox-lag gauge on a slow tick so a stuck worker/queue is visible on /metrics
	// (scraped from the api process; the gauge is process-global within the image's metric registry
	// — in a split deploy the worker would expose its own /metrics, wired when that lands).
	go reportLag(ctx, worker, log)

	// Order auto-advance (RFC §3d.iv): flip orders still 'incoming' past their 30s window to
	// 'preparing', emitting order.status_changed{reason:"auto"} so the register board + guest
	// tracker move without a human touch. The order service needs only its repo for this path
	// (pricing/tax/token seams are nil — used only by PlaceOrder, which runs in the api process).
	orderSvc := order.NewService(order.NewRepo(pg.Pool()), nil, nil, nil, cfg.Currency, log)
	go autoAdvanceOrders(ctx, orderSvc, log)

	// Ledger-imbalance probe (RFC §6d.iii): the servd_ledger_imbalance gauge must always read 0; any
	// non-zero value is a sev-1 alarm. The worker recomputes it on a slow tick from the live ledger.
	go reportLedgerImbalance(ctx, wallet.NewReader(pg.Pool()), log)

	// Provider registry for the money-movement schedulers (RFC §6e, §6h). Same global selection as
	// the api process, resolved at call time from the config store.

	// Subscription renewals (RFC §6e): Servd is the recurring-billing engine (Payshiga has none), so
	// the worker charges the stored card-auth of every subscription whose period/trial has elapsed,
	// advancing it and writing a paid invoice — or flipping it to past_due on a failed charge.
	subSvc := subscription.NewService(subscription.NewRepo(pg.Pool()), registry, log)
	go runSubscriptionRenewals(ctx, subSvc, log)

	// Payout execution + verification (RFC §6h): execute approved payouts via the provider Transfer
	// (debiting available in the same tx), then verify-before-retry the ones still processing.
	payoutSvc := payout.NewService(payout.NewRepo(pg.Pool()), registry, wallet.NewReader(pg.Pool()), payout.StaticBanks{}, log)
	go runPayouts(ctx, payoutSvc, log)

	// Scheduled transactional emails (sprint 019 F4): trial-ending (04), trial-last-day (08), setup
	// nudge (07). Ticks hourly; the sent-log dedupe keys make repeat ticks within a day idempotent.
	schedEmails := scheduledemails.New(pg.Pool(), server.TxConfig(cfg.Mail), log)
	go runScheduledEmails(ctx, schedEmails, log)

	// Settlement sweep (sprint 015 §8): clear matured card funds from each business `pending` wallet to
	// its `available` wallet, so "In settlement" money becomes withdrawable after its clearing window
	// (card T+1 by default). A stopped worker ⇒ card money never clears to available; the sweep is on
	// the money-availability critical path, like payouts/renewals.
	sweeper := wallet.NewSweeper(pg.Pool(), cfg.Wallet.CardClearingWindow, log)
	go runSettlementSweep(ctx, sweeper, log)

	// Automatic payouts (sprint 015 §8/§9): for every business that turned auto-payout on, create +
	// auto-approve a payout of its cleared balance, which then rides the normal payout execution above.
	go runAutoPayouts(ctx, payoutSvc, log)

	// Payment reconcile (poll-first, RFC §6): the PRIMARY settle channel for order payments — verify
	// pending charges against the provider on a schedule (the on-demand "I've paid" poll + a backstop
	// sweep), independent of whether any webhook arrives. Nil orders/guestOrders/raw: reconcile only
	// touches the payment + ledger + order payment-state, never the order-lookup seams.
	paymentSvc := payment.NewService(payment.NewRepo(pg.Pool()), registry, nil, nil, nil, log).
		WithScheduler(payment.NewRedisPollScheduler(rc.Raw()))
	go runPaymentReconcile(ctx, paymentSvc, log)

	// AI-Snap extraction (RFC-002 §3e/§3f): the ASYNC consumer. CreateJob (api) enqueues a job onto the
	// Redis queue; this loop BRPOPs each, runs extraction through AIService (hard-validated, retry×3),
	// and flips the job to review/failed, emitting the SSE event. A stopped worker ⇒ AI-Snap jobs sit
	// in `extracting` forever (the worker is now on AI-Snap's critical path, like payouts/renewals) —
	// the queue-depth gauge below makes a backlog visible.
	aiSnapSvc := server.BuildWorkerAiSnap(pg.Pool(), mc, registry, cfg, log)
	aiSnapQueue := server.AiSnapQueue(rc.Raw())
	go runAiSnap(ctx, aiSnapQueue, aiSnapSvc, log)
	go reportAiSnapDepth(ctx, aiSnapQueue, log)

	// Export engine (internal/platform/exportjob, note-01 #11): the ASYNC consumer, shared by every
	// export producer (reports today, more later). RequestExport (api) enqueues a job; this loop pops
	// each, the engine renders the artifact (e.g. a report PDF via maroto), stores it to the active
	// object store, presigns a 7-day download URL, and emails the requester. A stopped worker ⇒ export
	// jobs sit in `queued` forever, so the same silence-is-the-symptom caveat applies.
	exportEngine := server.BuildWorkerExport(pg.Pool(), mc, registry, cfg, log)
	exportQueue := server.ExportQueue(rc.Raw())
	go runExport(ctx, exportQueue, exportEngine, log)

	// Drain loop — blocks until the signal cancels ctx.
	worker.Run(ctx)
	log.Info("worker stopped cleanly")
	return nil
}

// reportLag periodically publishes the pending-outbox count to the lag gauge.
func reportLag(ctx context.Context, w *outbox.Worker, log *slog.Logger) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := w.PendingCount(ctx)
			if err != nil {
				log.Warn("outbox lag probe failed", "err", err.Error())
				continue
			}
			metrics.SetOutboxLag(n)
		}
	}
}

// autoAdvanceOrders ticks every 5s, advancing any order past its 30s auto-advance window. A tight
// tick keeps the perceived delay close to the 30s promise without hammering the DB; the query is a
// single indexed scan. Errors are logged and the loop continues — a transient DB blip must not kill
// the worker, whose silence would otherwise strand every guest tracker.
func autoAdvanceOrders(ctx context.Context, svc order.Service, log *slog.Logger) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := svc.AutoAdvanceDue(ctx)
			if err != nil {
				log.Warn("order auto-advance tick failed", "err", err.Error())
				continue
			}
			if n > 0 {
				log.Info("orders auto-advanced to preparing", "count", n)
			}
		}
	}
}

// runSubscriptionRenewals ticks every 60s, charging due subscriptions (RFC §6e). Monthly billing
// doesn't need a tight tick; 60s keeps a renewal within a minute of its due time, which is far
// finer than a billing period. Errors inside a single renewal are handled per-subscription by the
// service; a batch-level error is logged and the loop continues.
func runSubscriptionRenewals(ctx context.Context, svc subscription.Service, log *slog.Logger) {
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := svc.RunDueRenewals(ctx, 100)
			if err != nil {
				log.Warn("subscription renewal tick failed", "err", err.Error())
				continue
			}
			if n > 0 {
				log.Info("subscriptions renewed", "count", n)
			}
		}
	}
}

// runScheduledEmails ticks hourly, firing the time-based transactional emails (trial-ending, trial
// last day, setup nudge). The sent-log dedupe keys make an hourly tick idempotent — the email for a
// given business + day sends at most once. An error in one query is logged inside Tick; the loop goes on.
func runScheduledEmails(ctx context.Context, r *scheduledemails.Runner, log *slog.Logger) {
	t := time.NewTicker(1 * time.Hour)
	defer t.Stop()
	// Run once shortly after boot so a fresh deploy doesn't wait an hour for the first pass.
	first := time.NewTimer(2 * time.Minute)
	defer first.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-first.C:
			if n, _ := r.Tick(ctx); n > 0 {
				log.Info("scheduled emails enqueued", "count", n)
			}
		case <-t.C:
			if n, _ := r.Tick(ctx); n > 0 {
				log.Info("scheduled emails enqueued", "count", n)
			}
		}
	}
}

// runPayouts ticks every 30s: first execute approved payouts, then verify-before-retry the ones
// still processing (RFC §6h). Executing before verifying means a freshly approved payout is sent
// promptly, and the verify pass settles anything the provider reported asynchronously. A payout
// provider failure reverses the hold inside the service; batch errors are logged and the loop goes on.
func runPayouts(ctx context.Context, svc payout.Service, log *slog.Logger) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := svc.RunApproved(ctx, 50); err != nil {
				log.Warn("payout execution tick failed", "err", err.Error())
			} else if n > 0 {
				log.Info("payouts executed", "count", n)
			}
			if n, err := svc.VerifyProcessing(ctx, 50); err != nil {
				log.Warn("payout verify tick failed", "err", err.Error())
			} else if n > 0 {
				log.Info("payouts settled on verify", "count", n)
			}
		}
	}
}

// runSettlementSweep ticks every 60s, clearing matured card funds from each business `pending` wallet
// to its `available` wallet (sprint 015 §8). 60s keeps a cleared sale withdrawable within a minute of
// its window elapsing, which is far finer than the window itself (T+1). The PendingToSweep query nets
// out prior sweeps, so a tick with nothing matured is a cheap no-op. Errors are logged; the loop lives.
func runSettlementSweep(ctx context.Context, sw *wallet.Sweeper, log *slog.Logger) {
	t := time.NewTicker(60 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := sw.RunSweep(ctx, 200)
			if err != nil {
				log.Warn("settlement sweep tick failed", "err", err.Error())
				continue
			}
			if n > 0 {
				log.Info("wallets settled pending→available", "count", n)
			}
		}
	}
}

// runAutoPayouts ticks every 5 minutes, creating + auto-approving a payout for every business that turned
// automatic payouts on whose cleared balance clears its minimum (sprint 015 §8). Each business's scheme
// carries its own Lagos-time schedule (RunAutoPayouts checks due-ness, once per period), so a frequent
// tick lets a payout fire within minutes of the chosen time and a downed worker catch up the same day; a
// created payout rides the normal execution loop. Errors per business are handled inside the service.
func runAutoPayouts(ctx context.Context, svc payout.Service, log *slog.Logger) {
	run := func() {
		n, err := svc.RunAutoPayouts(ctx, 200)
		if err != nil {
			log.Warn("auto-payout tick failed", "err", err.Error())
			return
		}
		if n > 0 {
			log.Info("automatic payouts created", "count", n)
		}
	}
	run() // catch up straight away after a (re)start instead of waiting a whole tick
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			run()
		}
	}
}

// runPaymentReconcile ticks every 10s, running the poll-first settle pass: verify the pending
// payments the on-demand "I've paid" schedule says are due (tight, user-initiated cadence) plus a
// backstop sweep of pending rows older than 30s (self-healing — catches anything a restart dropped).
// This is the PRIMARY way an order payment settles; a provider webhook, if it arrives, only makes it
// happen sooner. A tight tick keeps a just-paid guest's tracker fresh without hammering the provider,
// because the schedule widens per-ref. Errors are logged and the loop continues.
func runPaymentReconcile(ctx context.Context, svc payment.Reconciler, log *slog.Logger) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := svc.ReconcilePending(ctx, 100, 30*time.Second)
			if err != nil {
				log.Warn("payment reconcile tick failed", "err", err.Error())
				continue
			}
			if n > 0 {
				log.Info("payments reconciled", "count", n)
			}
		}
	}
}

// runAiSnap is the AI-Snap extraction consumer (RFC-002). It BRPOPs the queue with a short block, so a
// cancelled ctx is noticed promptly, decodes the job, and runs RunExtraction. A decode error on a
// single payload is logged and skipped (a poison message can't wedge the loop); a RunExtraction error
// is logged — the job's own failJob path already recorded any terminal extraction failure, so a
// returned error here is a transient persist/transport issue the owner can re-run past. The worker
// NEVER dies on a single job.
func runAiSnap(ctx context.Context, q *queue.Queue, svc aisnap.WorkerService, log *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		raw, ok, err := q.Pop(ctx, 2*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Warn("aisnap queue pop failed", "err", err.Error())
			// brief backoff so a Redis blip doesn't spin the loop hot
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		if !ok {
			continue // idle timeout — re-check ctx and block again
		}
		var job aisnap.ExtractionJob
		if err := json.Unmarshal(raw, &job); err != nil {
			log.Warn("aisnap queue: bad payload, skipping", "err", err.Error())
			continue
		}
		if err := svc.RunExtraction(ctx, job); err != nil {
			log.Warn("aisnap extraction run failed", "job", job.JobID, "err", err.Error())
		} else {
			log.Info("aisnap extraction complete", "job", job.JobID)
		}
	}
}

// runExport pops export jobs and drives each through the shared engine (render → store → presign →
// email). Mirrors runAiSnap: a Redis blip backs off briefly rather than spinning the loop hot; a bad
// payload is logged and skipped; a failed render is logged (the job row is marked failed inside Run,
// so the poll surfaces the error) and the loop continues.
func runExport(ctx context.Context, q *queue.Queue, engine *exportjob.Service, log *slog.Logger) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		raw, ok, err := q.Pop(ctx, 2*time.Second)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Warn("export queue pop failed", "err", err.Error())
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}
		if !ok {
			continue // idle timeout — re-check ctx and block again
		}
		var payload exportjob.EnqueuePayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			log.Warn("export queue: bad payload, skipping", "err", err.Error())
			continue
		}
		if err := engine.Run(ctx, payload); err != nil {
			log.Warn("export run failed", "job", payload.JobID, "err", err.Error())
		} else {
			log.Info("export complete", "job", payload.JobID)
		}
	}
}

// reportAiSnapDepth publishes the AI-Snap queue depth to the labeled queue-depth gauge on a 15s tick,
// so a stuck consumer (or a flood of jobs) is visible on /metrics — the AI-Snap analogue of outbox lag.
func reportAiSnapDepth(ctx context.Context, q *queue.Queue, log *slog.Logger) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := q.Depth(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				log.Warn("aisnap queue depth probe failed", "err", err.Error())
				continue
			}
			metrics.SetQueueDepth("aisnap", n)
		}
	}
}

// reportLedgerImbalance recomputes the ledger-imbalance count on a 30s tick and publishes it to the
// gauge. A balanced ledger always reads 0; a non-zero reading means a journal's lines don't sum to
// zero — data corruption, a sev-1 page. The probe is cheap (one grouped aggregate).
func reportLedgerImbalance(ctx context.Context, r *wallet.Reader, log *slog.Logger) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			n, err := r.ImbalanceCount(ctx)
			if err != nil {
				log.Warn("ledger imbalance probe failed", "err", err.Error())
				continue
			}
			metrics.SetLedgerImbalance(n)
			if n != 0 {
				log.Error("LEDGER IMBALANCE DETECTED", "count", n)
			}
		}
	}
}

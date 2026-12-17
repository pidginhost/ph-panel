package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	panelv1 "github.com/pidginhost/ph-panel-agent/gen/proto/panel/v1"

	"github.com/pidginhost/ph-panel/core/appinit"
	"github.com/pidginhost/ph-panel/core/internal/alerts"
	"github.com/pidginhost/ph-panel/core/internal/api"
	"github.com/pidginhost/ph-panel/core/internal/bootstrap"
	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/control"
	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/dbclusterhealth"
	"github.com/pidginhost/ph-panel/core/internal/dnsprobe"
	"github.com/pidginhost/ph-panel/core/internal/grpcsrv"
	"github.com/pidginhost/ph-panel/core/internal/metrics"
	mw "github.com/pidginhost/ph-panel/core/internal/middleware"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/netguard"
	"github.com/pidginhost/ph-panel/core/internal/orphans"
	"github.com/pidginhost/ph-panel/core/internal/provider"
	"github.com/pidginhost/ph-panel/core/internal/provider/pidginhost"
	"github.com/pidginhost/ph-panel/core/internal/redis_store"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/retention"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
	"github.com/pidginhost/ph-panel/core/internal/staticsite"
	"github.com/pidginhost/ph-panel/core/internal/tracing"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
	pkgmetrics "github.com/pidginhost/ph-panel/pkg/metrics"
)

func main() {
	// A node heartbeat older than this was missed by the panel, not lost by
	// the agent; see control.Service.WithRecovery.
	startedAt := time.Now()
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatal(err)
	}
	// Encryption keyring: encrypts with the primary ENCRYPTION_KEY and
	// decrypts with the primary then ENCRYPTION_KEY_PREVIOUS during an
	// online rotation. Validate already proved the pair is well-formed.
	encKeyring, err := cfg.EncryptionKeyring()
	if err != nil {
		log.Fatalf("build encryption keyring: %v", err)
	}
	traceShutdown, tracingEnabled, err := tracing.Setup(context.Background(), tracing.Config{
		Endpoint:    cfg.OTLPEndpoint,
		Insecure:    cfg.OTLPInsecure,
		ServiceName: cfg.OTLPServiceName,
	})
	if err != nil {
		log.Fatalf("tracing setup: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := traceShutdown(ctx); err != nil {
			slog.Warn("tracing shutdown failed", "error", err)
		}
	}()
	if tracingEnabled {
		slog.Info("OTLP tracing enabled", "endpoint", cfg.OTLPEndpoint, "service_name", cfg.OTLPServiceName)
	}

	// Connect to PostgreSQL
	database, err := appinit.ConnectDB(cfg)
	if err != nil {
		log.Fatalf("database connection: %v", err)
	}
	defer database.Close() //nolint:errcheck
	slog.Info("connected to database")

	// Seeding needs hostname validation SQL cannot do, so it runs here
	// after migrations. A failure leaves the setting unconfigured and zone
	// creation reports it; it must not keep the panel from starting.
	if err := service.NewFleetNameserverService(repo.NewSystemSettingsRepo(database), repo.NewNodeRepo(database), nil).EnsureSeeded(context.Background()); err != nil {
		slog.Error("seed fleet nameservers", "error", err)
	}

	// Connect to Redis
	redis, err := redis_store.Connect(cfg.RedisURL)
	if err != nil {
		log.Fatalf("redis connection: %v", err)
	}
	defer redis.Close() //nolint:errcheck
	slog.Info("connected to redis")

	// Load the CA early (if configured) so the admin HTTP surface can
	// wire in the bootstrap endpoints. The same caMgr is reused below
	// by the gRPC server — no second load. When PHPANEL_GRPC_LISTEN is
	// empty the panel runs HTTP-only; admin-side bootstrap endpoints
	// then return 503 with a "CA not configured" message rather than
	// silently 404ing.
	var caMgr *ca.Manager
	if cfg.GRPCListen != "" {
		if cfg.EncryptionKey == "" {
			log.Fatal("ENCRYPTION_KEY is required when PHPANEL_GRPC_LISTEN is set (panel issues mTLS certs)")
		}
		pkiRepo := repo.NewPKIRepo(database, encKeyring)
		caMgr, err = ca.LoadOrGenerate(context.Background(), pkiRepo)
		if err != nil {
			log.Fatalf("load CA: %v", err)
		}
	}

	// Provider registry — register every supported cloud-provider
	// adapter at startup. Operators add credential rows in the DB
	// later; the registry just maps "type slug" → builder.
	provReg := provider.NewRegistry()
	provReg.Register(pidginhost.Type, pidginhost.Builder)

	shutdownHooks := api.NewShutdownHooks()

	// Mirror polling — fetches available agent versions per
	// channel from the agent package mirror so the admin SPA's
	// Updates page can render "promote" choices without
	// round-tripping the CDN on every page view. apt + rpm
	// repos are polled independently; either is optional in
	// case a deployment only manages one distro family.
	mirrorBaseURL := os.Getenv("PHPANEL_MIRROR_BASE_URL")
	if mirrorBaseURL == "" {
		mirrorBaseURL = service.DefaultMirrorBaseURL
	}
	mirrorApt := service.NewMirrorService(mirrorBaseURL, "apt", slog.Default().With("component", "mirror.apt"))
	mirrorRPM := service.NewMirrorService(mirrorBaseURL, "rpm", slog.Default().With("component", "mirror.rpm"))
	mirrorCtx, mirrorCancel := context.WithCancel(context.Background())
	defer mirrorCancel()
	go mirrorApt.Run(mirrorCtx, "stable", "beta")
	go mirrorRPM.Run(mirrorCtx, "stable", "beta")
	slog.Info("mirror pollers started", "base_url", mirrorBaseURL) // #nosec G706 -- slog JSON handler escapes structured values

	// Fleet config pusher — propagates panel-side `ssl.acme.email`
	// (and future fleet-scoped knobs) to every active agent. Tick
	// cadence is 5 minutes by default because the underlying
	// settings change at most once per operator action and an
	// agent that bounced during a save needs to catch up at next
	// tick. caMgr nil means HTTP-only deployment — skip; the
	// pusher's gRPC dial would fail without the panel's mTLS leaf.
	var fleetPusher *service.FleetConfigService
	if caMgr != nil {
		fleetDialTLS, err := caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
		if err != nil {
			log.Fatalf("fleet pusher build TLS: %v", err)
		}
		fleetPusher = service.NewFleetConfigService(
			repo.NewSystemSettingsRepo(database),
			repo.NewNodeRepo(database),
			service.NewApplyChangePusher(database, slog.Default(), fleetDialTLS),
			slog.Default().With("component", "fleet.pusher"),
		)
		fleetCtx, fleetCancel := context.WithCancel(context.Background())
		defer fleetCancel()
		go fleetPusher.Run(fleetCtx)
		slog.Info("fleet config pusher started", "interval", fleetPusher.Interval)
	}

	// Backup scheduler (Phase 3+4): nightly per-account snapshot
	// pass + retention sweep, plus the BackupService instance the
	// admin handler reuses for "run now" / restore / forget. Gated
	// on caMgr + ENCRYPTION_KEY because the service dials agents
	// over mTLS and the BackupConfigRepo round-trips encrypted
	// credential columns. HTTP-only / unconfigured deployments
	// leave all four nil; admin endpoints then return 503.
	var (
		backupConfigs *repo.BackupConfigRepo
		backupCatalog *repo.BackupRepo
		backupSvc     *service.BackupService
		backupSched   *service.BackupScheduler
		// stopBackups cancels the backup pass in progress and waits for
		// the backup it interrupted to record its outcome. Nil when the
		// scheduler is off.
		stopBackups func(context.Context) error
	)
	if caMgr != nil && cfg.EncryptionKey != "" {
		backupDialTLS, err := caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
		if err != nil {
			log.Fatalf("backup scheduler build TLS: %v", err)
		}
		backupConfigs = repo.NewBackupConfigRepo(database, encKeyring)
		backupCatalog = repo.NewBackupRepo(database)
		backupSvc = service.NewBackupService(database, slog.Default().With("component", "backup.service"), backupDialTLS, backupConfigs)
		backupSched = service.NewBackupScheduler(database, backupConfigs, backupSvc, slog.Default().With("component", "backup.scheduler"))
		backupCtx, backupCancel := context.WithCancel(context.Background())
		defer backupCancel()
		backupSched.Run(backupCtx)
		stopBackups = func(ctx context.Context) error {
			backupCancel()
			return backupSched.Shutdown(ctx)
		}
		slog.Info("backup scheduler started",
			"backup_interval", backupSched.BackupInterval,
			"retention_interval", backupSched.RetentionInterval)
	}

	// Fail running backup, restore, and migration rows whose run stopped
	// heartbeating, which is what a panel process that died mid-run leaves
	// behind. Sweeps now and then every heartbeat interval.
	staleSweeper := service.NewStaleJobSweeper(database, slog.Default().With("component", "jobs.sweeper"))
	sweepCtx, sweepCancel := context.WithCancel(context.Background())
	defer sweepCancel()
	sweepDone := make(chan struct{})
	go func() {
		defer close(sweepDone)
		staleSweeper.Run(sweepCtx)
	}()
	shutdownHooks.Add(func() {
		sweepCancel()
		<-sweepDone
	})

	// cPanel account imports. One phase per tick under a lease, so two panel
	// replicas can both run a runner and neither drives a job the other holds.
	// Gated on the CA and an encryption key: the phases dial nodes over mTLS,
	// and the job row seals the operator's source token and the passwords the
	// import generates. Without either, the API still records jobs and they
	// wait -- which is visible -- rather than running half-configured.
	if caMgr != nil && cfg.EncryptionKey != "" {
		migrationDialTLS, err := caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
		if err != nil {
			log.Fatalf("cpanel migration runner build TLS: %v", err)
		}
		migrationPusher := service.NewApplyChangePusher(database, nil, migrationDialTLS)
		// The importer creates the same rows the SPA does, so it pushes
		// through the same hook set rather than a subset of it.
		migrationEvents := service.WireEvents(database, migrationPusher, encKeyring, cfg.PublicURL,
			slog.Default().With("component", "cpanel.migration")).Events
		migrationJobs := repo.NewCpanelMigrationRepo(database)
		migrationSvc := cpanel.NewMigrationRunnerService(database, encKeyring, migrationPusher, migrationEvents,
			service.NewDomainNamePolicy(database, cfg.PanelHostnames()))
		migrationRunner := cpanel.NewMigrationRunner(migrationJobs, migrationSvc, cpanel.MigrationRunnerConfig{
			Claimant: migrationClaimant(),
			Logger:   slog.Default().With("component", "cpanel.migration"),
			OnPanic: func(ctx context.Context, job *models.CpanelMigration, reason string) {
				if err := migrationSvc.FailPhase(ctx, job, reason); err != nil {
					slog.ErrorContext(ctx, "could not record a panicked cpanel migration phase",
						"job_id", job.ID, "error", err)
				}
			},
		})
		migrationCtx, migrationCancel := context.WithCancel(context.Background())
		defer migrationCancel()
		go migrationRunner.Start(migrationCtx)
		slog.Info("cpanel migration runner started")
	}

	caa := service.NewCAAService(database, nil)
	// Fleet nameserver apply jobs, one batch per tick under a lease like the
	// cPanel runner. Gated on the CA: every rewritten zone is pushed to its
	// node over mTLS. Without it a started job waits, visibly.
	if caMgr != nil {
		nsApplyTLS, err := caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
		if err != nil {
			log.Fatalf("nameserver apply runner build TLS: %v", err)
		}
		nsApplyLogger := slog.Default().With("component", "dns.ns_apply")
		dnsWiring := service.WireEvents(database, service.NewApplyChangePusher(database, nil, nsApplyTLS),
			encKeyring, cfg.PublicURL, nsApplyLogger)
		nsApply := service.NewNSApplyService(database, dnsWiring.Events, migrationClaimant(), nsApplyLogger)
		nsApplyCtx, nsApplyCancel := context.WithCancel(context.Background())
		defer nsApplyCancel()
		go nsApply.Run(nsApplyCtx)

		caa = dnsWiring.CAA
	}
	// HTTP-only panels still maintain local records. The next panel with
	// agent TLS can deliver any outstanding publications.
	caaCtx, cancelCAA := context.WithCancel(context.Background())
	var caaDone sync.WaitGroup
	caaDone.Go(func() { caa.Run(caaCtx) })
	shutdownHooks.Add(func() {
		cancelCAA()
		caaDone.Wait()
	})

	// Finished static site deploys, each applied under a database lease so
	// replicas share the work. Gated on the CA: the node unpacks and serves
	// the version, over mTLS. Without it a finished deploy waits, visibly.
	var (
		wakeStaticDeploys   func()
		wakeServiceAccounts func()
		stopStaticDeploys   func(context.Context) error
	)
	if caMgr != nil {
		staticTLS, err := caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
		if err != nil {
			log.Fatalf("static deploy runner build TLS: %v", err)
		}
		staticLogger := slog.Default().With("component", "static.deploy")
		staticPusher := service.NewApplyChangePusher(database, nil, staticTLS)
		staticWiring := service.WireEvents(database, staticPusher, encKeyring, cfg.PublicURL, staticLogger)
		staticSites := staticsite.NewServiceFromPusher(database, staticWiring.Events, service.NewLimitChecker(database),
			staticPusher, cfg.HeartbeatStaleAfter).
			WithRepair(func(accountID uuid.UUID) { staticWiring.Repair.Schedule(accountID) })
		staticRunner := staticsite.NewRunner(staticSites, staticsite.RunnerConfig{
			Claimant: migrationClaimant(),
			Logger:   staticLogger,
		})
		staticCtx, staticCancel := context.WithCancel(context.Background())
		defer staticCancel()
		billingRunner := serviceaccess.NewRunner(database, staticPusher, staticWiring.Replay)
		wakeServiceAccounts = billingRunner.Wake
		staticDone := make(chan struct{})
		go func() {
			defer close(staticDone)
			billingDone := make(chan struct{})
			go func() { defer close(billingDone); billingRunner.Start(staticCtx) }()
			staticRunner.Start(staticCtx)
			<-billingDone
		}()
		wakeStaticDeploys = staticRunner.Wake
		stopStaticDeploys = func(ctx context.Context) error {
			staticCancel()
			select {
			case <-staticDone:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}

	// DNS cluster reconciliation: per-node snapshots and zone publication,
	// each node under a database lease so replicas never apply twice. Gated
	// on the CA (it dials agents over mTLS) and an encryption key (stored
	// snapshots carry sealed transfer secrets). Without either, dirty marks
	// accumulate and are processed once the runner starts.
	if caMgr != nil && cfg.EncryptionKey != "" {
		clusterTLS, err := caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
		if err != nil {
			log.Fatalf("DNS cluster reconciler build TLS: %v", err)
		}
		clusterLogger := slog.Default().With("component", "dns.cluster")
		clusterPusher := service.NewApplyChangePusher(database, nil, clusterTLS)
		clusterWiring := service.WireEvents(database, clusterPusher, encKeyring, cfg.PublicURL, clusterLogger)
		reconciler := service.NewDNSClusterReconciler(database, encKeyring, clusterPusher, clusterWiring.Push,
			cfg.HeartbeatStaleAfter, clusterLogger)
		// Staged nameservers are verified and activated (or their
		// cancellation completed) by a second leased worker.
		stageFleet := service.NewFleetNameserverService(repo.NewSystemSettingsRepo(database), repo.NewNodeRepo(database), clusterLogger).
			WithEvents(clusterWiring.Events).
			WithCapacityCheck(database)
		stages := service.NewNSStageService(database, encKeyring, clusterPusher, stageFleet, cfg.HeartbeatStaleAfter, clusterLogger)
		// Zone health of every publisher and primary, every five minutes,
		// polled by one replica at a time; the alert rules read the result.
		health := service.NewDNSClusterHealthService(database, encKeyring, clusterPusher, clusterLogger)
		clusterCtx, clusterCancel := context.WithCancel(context.Background())
		var clusterDone sync.WaitGroup
		clusterDone.Go(func() { reconciler.Run(clusterCtx, migrationClaimant()) })
		clusterDone.Go(func() { stages.Run(clusterCtx, migrationClaimant()) })
		clusterDone.Go(func() { health.Run(clusterCtx, migrationClaimant()) })
		// Stopping releases every held lease, so another replica resumes
		// the nodes, stages and health poll without waiting for them to expire.
		shutdownHooks.Add(func() {
			clusterCancel()
			clusterDone.Wait()
		})
	}

	// Full restores and account migrations (node and database cluster) run
	// as background jobs so a proxy timeout or a closed tab cannot stop them
	// halfway.
	jobs := service.NewBackgroundJobs(slog.Default().With("component", "jobs"))
	// On shutdown, cancel the jobs, the backup pass and the static deploys
	// and wait, under one deadline, for the work they interrupted to record
	// its outcome. Without that a row stays running until the stale sweep
	// finds it, and the next process skips that tenant's nightly backup.
	shutdownHooks.Add(func() {
		waitCtx, waitCancel := context.WithTimeout(context.Background(), shutdownDrainTimeout)
		defer waitCancel()
		var drain sync.WaitGroup
		drain.Go(func() {
			if err := jobs.Shutdown(waitCtx); err != nil {
				slog.Warn("shutdown: background jobs did not stop in time", "error", err)
			}
		})
		if stopBackups != nil {
			drain.Go(func() {
				if err := stopBackups(waitCtx); err != nil {
					slog.Warn("shutdown: backup scheduler did not stop in time", "error", err)
				}
			})
		}
		if stopStaticDeploys != nil {
			// The deploys it was applying are given back, so another replica
			// or the next process goes on without waiting for their leases.
			drain.Go(func() {
				if err := stopStaticDeploys(waitCtx); err != nil {
					slog.Warn("shutdown: static deploy runner did not stop in time", "error", err)
				}
			})
		}
		drain.Wait()
	})

	// Parent delegation checks for the account API: one worker pool per
	// process. Parent servers are reached only through the production
	// netguard policy (public addresses only).
	delegationChecker := dnsprobe.NewDelegationChecker(nil, netguard.New(netguard.Options{}), nil)
	delegation := service.NewDelegationService(database, delegationChecker,
		slog.Default().With("component", "dns.delegation"))
	// A domain's mail turns on once its owner is verified: its delegation
	// or TXT record is checked on demand and swept in the background. The
	// verification pushes the domain again through the full hook set.
	var ownershipDialTLS *agentclient.NodeTLS
	if caMgr != nil {
		ownershipDialTLS, err = caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
		if err != nil {
			log.Fatalf("domain ownership build TLS: %v", err)
		}
	}
	ownershipEvents := service.WireEvents(database, service.NewApplyChangePusher(database, nil, ownershipDialTLS),
		encKeyring, cfg.PublicURL, slog.Default().With("component", "dns.ownership")).Events
	delegation.WithOwnership(service.NewDomainNamePolicy(database, cfg.PanelHostnames()), delegationChecker, ownershipEvents).
		StartOwnershipSweep()
	shutdownHooks.Add(delegation.Close)

	deps := api.Deps{
		DB:                    database,
		Redis:                 redis,
		Config:                cfg,
		CA:                    caMgr,
		Providers:             provReg,
		AgentBinaryPath:       os.Getenv("AGENT_BINARY_PATH"),
		AgentToolBinaryPath:   os.Getenv("AGENT_TOOL_BINARY_PATH"),
		AgentCgexecBinaryPath: os.Getenv("AGENT_CGEXEC_BINARY_PATH"),
		OnShutdown:            shutdownHooks,
		FleetPusher:           fleetPusher,
		MirrorApt:             mirrorApt,
		MirrorRPM:             mirrorRPM,
		BackupConfigs:         backupConfigs,
		Backups:               backupCatalog,
		BackupService:         backupSvc,
		BackupScheduler:       backupSched,
		Jobs:                  jobs,
		Delegation:            delegation,
		WakeStaticDeploys:     wakeStaticDeploys,
		WakeServiceAccounts:   wakeServiceAccounts,
		ServiceAuth:           mw.ServiceClientAuth(repo.NewServiceClientRepo(database), redis),
	}

	// Sweep nodes that were mid-bootstrapping when the panel
	// went down. Their in-memory tokens are gone and we can't
	// safely auto-resume (would risk re-issuing a cloud Create);
	// flip them to error with a clear message so the operator
	// sees the Retry button on next page load.
	if caMgr != nil {
		nodes := repo.NewNodeRepo(database)
		providers := repo.NewProviderRepo(database)
		tokens := repo.NewBootstrapTokenRepo(database)
		tokenSvc := bootstrap.NewTokenService(tokens, caMgr)
		bootstrapr := bootstrap.NewBootstrapper(nodes, tokens, caMgr, nil)
		sweeper := service.NewNodeProvisioner(service.NodeProvisionerConfig{
			Nodes:             nodes,
			Providers:         providers,
			Tokens:            tokenSvc,
			Bootstrapper:      bootstrapr,
			Registry:          provReg,
			EncryptionKeyring: encKeyring,
			PanelURL:          cfg.PublicURL,
		})
		if err := sweeper.SweepInFlight(context.Background()); err != nil {
			slog.Warn("provisioner: in-flight sweep failed", "error", err)
		}
	}

	// httpServer builds an *http.Server with a conservative
	// ReadHeaderTimeout so a malicious client cannot hold an open TCP
	// connection indefinitely by trickling header bytes (the Slowloris
	// class). 15 s is generous for honest clients (typical header
	// round-trip is <100 ms) and tight enough to bound the attack
	// window. Applied symmetrically to the account + admin servers.
	httpServer := func(addr string, handler http.Handler) *http.Server {
		return &http.Server{
			Addr:              addr,
			Handler:           handler,
			ReadHeaderTimeout: 15 * time.Second,
		}
	}

	// Account panel server (main port — client-facing)
	accountAddr := cfg.Host + ":" + cfg.Port
	accountMux := tracing.HTTPMiddleware(cfg.OTLPServiceName, api.NewMux(deps, existingStaticDir(cfg.AccountStaticDir)))
	accountServer := httpServer(accountAddr, accountMux)

	// Admin panel server (separate port — IP-restricted via firewall)
	adminAddr := cfg.Host + ":" + cfg.AdminPort
	adminMux := tracing.HTTPMiddleware(cfg.OTLPServiceName, api.NewMux(deps, existingStaticDir(cfg.AdminStaticDir)))
	adminServer := httpServer(adminAddr, adminMux)

	go func() {
		slog.Info("starting account server", "addr", accountAddr)
		if err := accountServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	go func() {
		slog.Info("starting admin server", "addr", adminAddr)
		if err := adminServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()

	// Prometheus /metrics endpoint on its own listener so a busy
	// scrape doesn't share the request budget with operator
	// traffic, and so an HTTP-layer block on /api/* doesn't take
	// observability down with it. Default port 9080 mirrors the
	// agent's :9100 pattern; both can be on the same scrape
	// config with a small jitter.
	metricsAddr := os.Getenv("PHPANEL_METRICS_LISTEN")
	if metricsAddr == "" {
		metricsAddr = ":9080"
	}
	metricsMux := http.NewServeMux()
	metricsMux.Handle("/metrics", pkgmetrics.Handler())
	metricsServer := httpServer(metricsAddr, metricsMux)
	go func() {
		slog.Info("starting metrics server", "addr", metricsAddr) // #nosec G706 -- slog JSON handler escapes structured values
		if err := metricsServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Warn("metrics server exited", "error", err)
		}
	}()
	metrics.StartDBPoolPoller(context.Background(), database)

	// Control-plane gRPC server for agent→panel traffic. Optional:
	// when GRPCListen is empty the subsystem is skipped and the panel
	// runs in its previous HTTP-only mode.
	//
	// When enabled the server speaks mTLS: agents authenticate via a
	// CA-signed client cert (the one the panel issued during bootstrap),
	// and the panel presents its own CA-signed leaf so the agent can
	// verify it. Both sides pin the same root CA, stored (private key
	// encrypted at rest) in pki_material.
	var grpcSrv *grpcsrv.Server
	var grpcErrCh <-chan error
	if cfg.GRPCListen != "" {
		// caMgr was loaded above before the HTTP servers so both
		// surfaces share the same CA instance.
		sans := ca.SplitSANs(cfg.GRPCServerAddrs)
		panelCert, err := caMgr.EnsurePanelCert(context.Background(), sans)
		if err != nil {
			log.Fatalf("ensure panel cert: %v", err)
		}
		agentDialTLS, err := caMgr.AgentNodeTLS(context.Background(), sans)
		if err != nil {
			log.Fatalf("build agent client TLS config: %v", err)
		}
		pool := x509.NewCertPool()
		pool.AddCert(caMgr.Cert())
		// TLS 1.3 resumes sessions through session tickets; without
		// SessionTicketsDisabled a resumed session bypasses our
		// VerifyPeerCertificate revocation hook because the peer chain
		// is not re-walked. Disabling tickets forces every reconnect
		// through the full handshake, which is what we want: the cost
		// of a fresh handshake is negligible on a low-churn control
		// channel and the alternative is a revoked agent silently
		// staying connected until its session expires.
		tlsCfg := &tls.Config{
			Certificates:           []tls.Certificate{*panelCert},
			ClientAuth:             tls.RequireAndVerifyClientCert,
			ClientCAs:              pool,
			MinVersion:             tls.VersionTLS13,
			VerifyPeerCertificate:  ca.VerifyPeerCertificateRevoked(repo.NewNodeRepo(database), 2*time.Second, slog.Default()),
			SessionTicketsDisabled: true,
		}

		grpcSrv, err = grpcsrv.NewServer(cfg.GRPCListen, slog.Default(),
			grpcsrv.WithTLSConfig(tlsCfg),
			grpcsrv.WithUnaryInterceptor(tracing.UnaryServerInterceptor(cfg.OTLPServiceName)),
			grpcsrv.WithUnaryInterceptor(control.NodeIdentityUnaryInterceptor(slog.Default())),
		)
		if err != nil {
			log.Fatalf("build grpc server: %v", err)
		}
		slog.Info("grpc server mTLS enabled", "dns_sans", sans.DNSNames, "ip_sans", sans.IPAddresses)

		// Bandwidth suspensions and lifts are tenant status changes like an
		// operator's, so they reach the agent and tenant webhooks through
		// the same hook set.
		usageEvents := service.WireEvents(database, service.NewApplyChangePusher(database, nil, agentDialTLS),
			encKeyring, cfg.PublicURL, slog.Default().With("component", "bandwidth.push_hooks")).Events

		// A node whose agent comes back gets its whole configuration again,
		// as Push Config sends it: changes made while it was offline never
		// reached it.
		resync := service.WireEvents(database, service.NewApplyChangePusher(database, nil, agentDialTLS),
			encKeyring, cfg.PublicURL, slog.Default().With("component", "node.resync")).Resync

		// Register ControlService: agents dial this to heartbeat,
		// report runtime events, and renew their mTLS certs. The CA
		// manager is required for RenewCert; Heartbeat/ReportEvents
		// still work without it (the handler Unimplemented's RenewCert
		// at runtime when nodes/ca are nil).
		ctrlSvc := control.NewService(
			repo.NewNodeHealthRepo(database),
			repo.NewNodeEventRepo(database),
			repo.NewNodeRepo(database),
			caMgr,
			slog.Default(),
		).WithUsageWriter(service.NewBandwidthEnforcingUsageWriter(
			database, usageEvents, slog.Default().With("component", "bandwidth.enforcer"),
		)).
			WithSSLStatusWriter(repo.NewDomainRepo(database)).
			WithMailboxUsageWriter(repo.NewEmailAccountRepo(database)).
			WithMetricWriter(repo.NewNodeMetricRepo(database)).
			WithDNSIdentityWriter(repo.NewNodeDNSIdentityRepo(database).WithReconcileTrigger(repo.MarkDNSClusterPinChanged)).
			WithRecovery(cfg.HeartbeatStaleAfter, startedAt, resync.Schedule)
		panelv1.RegisterControlServiceServer(grpcSrv.GRPC(), ctrlSvc)

		_, grpcErrCh, err = grpcSrv.Start()
		if err != nil {
			log.Fatalf("start grpc server: %v", err)
		}
	}

	// Orphan-reconciliation scanner. Runs independently of the gRPC
	// server direction — it uses an outbound client to call each
	// agent's ListResources, so a panel that hasn't enabled the
	// inbound ControlService listener can still scan its fleet
	// (though in practice both are enabled together).
	if cfg.OrphanScanInterval > 0 {
		// Reuse the same client TLS config the panel uses for ApplyChange
		// pushes — agents are mTLS-only after bootstrap, so plaintext
		// dials would fail with "error reading server preface: EOF".
		// HTTP-only deployments where caMgr is nil still get a working
		// scanner via the Insecure fallback.
		var orphanDialTLS *agentclient.NodeTLS
		if caMgr != nil {
			orphanDialTLS, err = caMgr.AgentNodeTLS(context.Background(), ca.SplitSANs(cfg.GRPCServerAddrs))
			if err != nil {
				log.Fatalf("orphan scanner build TLS: %v", err)
			}
		}
		orphanEvents := repo.NewNodeEventRepo(database)
		// Resources a scan finds missing on a node are re-sent from the
		// panel's current state.
		orphanRepair := service.WireEvents(database, service.NewApplyChangePusher(database, nil, orphanDialTLS),
			encKeyring, cfg.PublicURL, slog.Default().With("component", "orphans.repair")).Repair
		scanner, err := orphans.NewScanner(orphans.ScannerDeps{
			ListNodes:      orphans.BuildListNodesFn(repo.NewNodeRepo(database)),
			PanelResources: orphans.BuildPanelResourcesFn(repo.NewResourceRefRepo(database)),
			IsHealthy:      orphans.BuildIsHealthyFn(repo.NewNodeHealthRepo(database), cfg.HeartbeatStaleAfter),
			Dial:           orphans.BuildDialFn(orphanDialTLS),
			Emit:           orphans.BuildEmitFn(orphanEvents),
			ResolveStale:   orphans.BuildResolveStaleFn(orphanEvents),
			ScanStartedAt:  orphanEvents.ScanStartedAt,
			Repair:         orphanRepair.Schedule,
			Interval:       cfg.OrphanScanInterval,
			Logger:         slog.Default(),
		})
		if err != nil {
			log.Fatalf("build orphan scanner: %v", err)
		}
		scannerCtx, scannerCancel := context.WithCancel(context.Background())
		defer scannerCancel()
		go scanner.Run(scannerCtx)
		slog.Info("orphan scanner started", "interval", cfg.OrphanScanInterval)
	}

	// Alert evaluator + notifier. The evaluator runs each rule on a
	// fixed cadence, reconciles its fact set with the alerts table,
	// and asks the notifier to drain any pending notifications. On by
	// default; a zero interval disables both halves.
	if cfg.AlertEvalInterval > 0 {
		// PKI is optional — when caMgr is nil the panel runs HTTP-only
		// and there is no panel cert to monitor. NewPKIAdapter handles
		// nil through the ErrPKINotConfigured branch.
		var pkiRepo *repo.PKIRepo
		if caMgr != nil {
			pkiRepo = repo.NewPKIRepo(database, encKeyring)
		}
		alertRepo := repo.NewAlertRepo(database)
		alertChannelRepo := repo.NewAlertChannelRepo(database, encKeyring)
		alertDeliveryRepo := repo.NewAlertDeliveryRepo(database)

		notifier, err := alerts.NewNotifier(alerts.NotifierDeps{
			Alerts:        alertRepo,
			Deliveries:    alertDeliveryRepo,
			Channels:      alerts.LoadChannels(alertChannelRepo),
			ReNotifyAfter: cfg.AlertReNotifyAfter,
			PublicURL:     cfg.PublicURL,
			Logger:        slog.Default().With("component", "alerts.notifier"),
		})
		if err != nil {
			log.Fatalf("build alert notifier: %v", err)
		}

		evaluator, err := alerts.NewEvaluator(alerts.EvaluatorDeps{
			Rules: alerts.DefaultRules(
				alerts.NewNodeAdapter(repo.NewNodeRepo(database), repo.NewNodeHealthRepo(database)),
				alerts.NewPKIAdapter(pkiRepo),
				alerts.NewEventAdapter(database),
				repo.NewCSMRepo(database, encKeyring),
				alerts.NewDNSClusterAdapter(database),
				cfg.DocsBaseURL,
			),
			Alerts:   alertRepo,
			Notifier: notifier,
			Interval: cfg.AlertEvalInterval,
			Logger:   slog.Default().With("component", "alerts.evaluator"),
		})
		if err != nil {
			log.Fatalf("build alert evaluator: %v", err)
		}
		alertCtx, alertCancel := context.WithCancel(context.Background())
		defer alertCancel()
		go evaluator.Run(alertCtx)
		slog.Info("alert evaluator started",
			"interval", cfg.AlertEvalInterval, "renotify_after", cfg.AlertReNotifyAfter)
	}

	// node_events / node_metrics retention. Both tables grow with every
	// tick of every node and nothing else deletes from them. The prune
	// generates the daily operational reports first, so the summaries
	// for the days it is about to clear are already written. The same pass
	// clears the passwords a finished cPanel import generated and nobody
	// came back to reveal, and ages out CSM findings and verdicts.
	if cfg.RetentionPruneInterval > 0 {
		policy := retention.DefaultPolicy()
		policy.CSM = cfg.CSMRetention
		pruner, err := retention.NewPruner(retention.Deps{
			Reports:     repo.NewOperationalReportRepo(database),
			Events:      repo.NewNodeEventRepo(database),
			Metrics:     repo.NewNodeMetricRepo(database),
			Credentials: repo.NewCpanelMigrationRepo(database),
			CSM:         repo.NewCSMRepo(database, encKeyring),
			Policy:      policy,
			Interval:    cfg.RetentionPruneInterval,
			Logger:      slog.Default().With("component", "retention"),
		})
		if err != nil {
			log.Fatalf("build retention pruner: %v", err)
		}
		retentionCtx, retentionCancel := context.WithCancel(context.Background())
		defer retentionCancel()
		go pruner.Run(retentionCtx)
		slog.Info("retention pruner started", "interval", cfg.RetentionPruneInterval)
	}

	// PostgreSQL HA cluster health reconciler. Polls each active
	// cluster's Patroni REST /cluster on a cadence and caches per-member
	// role/state/lag for the admin UI. Zero interval disables it — the
	// panel runs fine without cached health (routing relies on the agent
	// leader-guard, not these columns).
	if cfg.DbClusterHealthInterval > 0 {
		dbClusterRepo := repo.NewDbClusterRepo(database)
		patroni := dbclusterhealth.NewPatroniClient(cfg.DbClusterHealthPollTimeout)
		reconciler, err := dbclusterhealth.NewReconciler(dbclusterhealth.ReconcilerDeps{
			ListActive:  dbClusterRepo.ListActive,
			ListMembers: dbClusterRepo.ListMembers,
			Poll:        patroni.Poll,
			Write:       dbClusterRepo.UpdateMemberHealth,
			Interval:    cfg.DbClusterHealthInterval,
			Logger:      slog.Default().With("component", "dbclusterhealth"),
		})
		if err != nil {
			log.Fatalf("build db cluster health reconciler: %v", err)
		}
		dbHealthCtx, dbHealthCancel := context.WithCancel(context.Background())
		defer dbHealthCancel()
		dbHealthDone := make(chan struct{})
		go func() {
			defer close(dbHealthDone)
			reconciler.Run(dbHealthCtx)
		}()
		shutdownHooks.Add(func() {
			dbHealthCancel()
			<-dbHealthDone
		})
		slog.Info("db cluster health reconciler started", "interval", cfg.DbClusterHealthInterval)
	}

	// Wait for interrupt or a fatal gRPC error.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	select {
	case <-quit:
	case err := <-grpcErrCh:
		if err != nil {
			slog.Error("grpc server exited", "error", err)
		}
	}

	// Graceful shutdown sequence:
	//   1. Stop accepting new HTTP connections, drain in-flight
	//      handlers (max 30s — operator-tolerant for long
	//      WordPress install handlers + agent push round-trips).
	//   2. GracefulStop gRPC so in-flight RPCs complete; ctx
	//      timeout coverage, otherwise hard-stop.
	//   3. Close DB + Redis ONLY after HTTP/gRPC have drained,
	//      so handlers don't get yanked mid-query.
	//
	// Each step logs separately for ops visibility — a hung
	// shutdown is a real production smell and the logs let
	// operators pinpoint which phase stalled.
	slog.Info("shutdown: HTTP servers")
	httpShutdownCtx, cancelHTTP := context.WithTimeout(context.Background(), 30*time.Second)
	httpDone := make(chan struct{}, 3)
	go func() {
		_ = accountServer.Shutdown(httpShutdownCtx)
		httpDone <- struct{}{}
	}()
	go func() {
		_ = adminServer.Shutdown(httpShutdownCtx)
		httpDone <- struct{}{}
	}()
	go func() {
		_ = metricsServer.Shutdown(httpShutdownCtx)
		httpDone <- struct{}{}
	}()
	for i := 0; i < 3; i++ {
		<-httpDone
	}
	cancelHTTP()
	slog.Info("shutdown: HTTP servers stopped")

	if grpcSrv != nil {
		slog.Info("shutdown: gRPC server")
		grpcCtx, cancelGRPC := context.WithTimeout(context.Background(), 15*time.Second)
		_ = grpcSrv.Stop(grpcCtx)
		cancelGRPC()
		slog.Info("shutdown: gRPC server stopped")
	}

	// Drain background and handler-owned goroutines (health
	// reconcilers, NodeProvisioner state-machine in-flight runs,
	// etc.) BEFORE closing the DB so they can persist their final
	// state cleanly.
	slog.Info("shutdown: draining background goroutines")
	shutdownHooks.Run()

	if database != nil {
		_ = database.Close()
	}
	if redis != nil {
		_ = redis.Close()
	}
	slog.Info("shutdown: complete")
}

func existingStaticDir(staticDir string) string {
	if staticDir == "" {
		return ""
	}
	if _, err := os.Stat(staticDir); err != nil {
		return ""
	}
	return staticDir
}

// shutdownDrainTimeout bounds how long shutdown waits for interrupted work to
// record its outcome. It fits inside systemd's default 90 s stop timeout
// together with the HTTP and gRPC drains.
const shutdownDrainTimeout = 30 * time.Second

// migrationClaimant names this replica in a migration job's lease. Two panel
// replicas must not share one, or each would reclaim jobs the other is still
// working. A nonce distinguishes replicas that reuse a hostname and PID.
func migrationClaimant() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "phpanel"
	}
	return fmt.Sprintf("%s/%d/%s", host, os.Getpid(), rand.Text())
}

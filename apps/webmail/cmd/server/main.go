// Webmail single-binary entry point.
//
// main wires every webmail subsystem -- config, Postgres pool, domain
// repositories + services, mailclient factory, the JMAP-envelope RPC
// dispatcher, HTTP router, and graceful-shutdown plumbing -- into one
// process. The wiring is intentionally explicit (one assignment per
// collaborator) so a reader can follow the dependency graph top to
// bottom without chasing factory functions across files.
package main

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/audit"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/caldav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/carddav"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/config"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/corefilters"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/davclient"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/identity"
	mailadapter "github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail/adapter"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/mail/openpgpencrypt"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/openpgp"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pref"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/pushsub"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/receipts"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/session"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/smime"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/template"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/domain/thread"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/draftbridge"
	wmhttp "github.com/pidginhost/ph-panel/apps/webmail/internal/http"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/http/methods"
	wmproxy "github.com/pidginhost/ph-panel/apps/webmail/internal/http/proxy"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/index"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/mailclient"
	wmmetrics "github.com/pidginhost/ph-panel/apps/webmail/internal/metrics"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
	postgresstore "github.com/pidginhost/ph-panel/apps/webmail/internal/storage/postgres"
	"github.com/pidginhost/ph-panel/apps/webmail/internal/theme"
)

// shutdownTimeout caps the graceful-shutdown window. Long-running RPC
// calls (Email/send waiting on SMTP) get this much time to finish
// before the listener forces them closed.
const shutdownTimeout = 10 * time.Second

// sessionSweepInterval drives the janitor goroutine that purges expired
// session rows. Sixty seconds keeps the row count bounded without
// burning ticker cycles.
const sessionSweepInterval = 60 * time.Second

// Each store call gets its own budget so a locked expired row cannot starve
// the liveness check, which does not need to wait for deletion to commit.
const sessionSweepQueryTimeout = 5 * time.Second

// failedPushSubscriptionRetention is how long a push subscription the push
// service reported gone stays for diagnostics before the sweeper deletes it.
const failedPushSubscriptionRetention = 7 * 24 * time.Hour

// defaultSessionTTL is the non-Remember-me cookie lifetime.
const defaultSessionTTL = 12 * time.Hour

// threadCacheCapacity caps the entry count of the in-memory thread-build
// cache. The thread package also bounds the cached bytes, in total and
// per account.
const threadCacheCapacity = 1000

func main() {
	// Runs before config.Load so key generation needs no DATABASE_URL or
	// ENCRYPTION_KEY. deploy/bare-vm/install-apps.sh calls it on first
	// install.
	if len(os.Args) > 1 && os.Args[1] == "gen-vapid-keys" {
		if err := runGenVAPIDKeys(os.Stdout); err != nil {
			slog.Error("webmail: generate VAPID keys", "error", err)
			os.Exit(1)
		}
		return
	}

	cfg, err := config.Load()
	if err != nil {
		slog.Error("webmail: load config", "error", err)
		os.Exit(1)
	}
	// Encryption keyring: encrypts at-rest columns (IMAP passwords, S/MIME
	// key material) with the primary ENCRYPTION_KEY and decrypts with the
	// primary then ENCRYPTION_KEY_PREVIOUS during an online rotation.
	encKeyring, err := cfg.EncryptionKeyring()
	if err != nil {
		slog.Error("webmail: build encryption keyring", "error", err)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pool, err := postgresstore.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		slog.Error("webmail: connect postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	sessionRepo := session.NewRepo(pool)
	identityRepo := identity.NewRepo(pool)
	prefRepo := pref.NewRepo(pool)
	auditRepo := audit.NewRepo(pool)
	pushSubRepo := pushsub.NewRepo(pool)
	smimeRepo := smime.NewRepo(pool)
	smimeSignatureRepo := smime.NewSignatureRepo(pool)
	openpgpRepo := openpgp.NewRepo(pool)
	openpgpSvc, err := openpgp.NewService(openpgpRepo)
	if err != nil {
		slog.Error("webmail: build openpgp service", "error", err)
		os.Exit(1)
	}
	templateSvc, err := template.NewService(template.NewRepo(pool))
	if err != nil {
		slog.Error("webmail: build template service", "error", err)
		os.Exit(1)
	}

	sessionSvc := session.NewService(sessionRepo, encKeyring, defaultSessionTTL)
	identitySvc := identity.NewService(identityRepo)
	smimeSvc, err := smime.NewService(smimeRepo, encKeyring, newSmimeIdentityLookup(identitySvc), newSmimeAuditAdapter(auditRepo))
	if err != nil {
		slog.Error("webmail: build smime service", "error", err)
		os.Exit(1)
	}
	threadCache := thread.NewCache(threadCacheCapacity)

	// Phase 8-B: load operator theme manifests once at boot. An invalid
	// file is skipped with a warning so one bad manifest never blocks
	// startup; a missing directory yields an empty catalogue and the SPA
	// keeps the built-in palette.
	themeCatalogue, themeProblems := theme.Load(cfg.WebmailThemesDir)
	for _, p := range themeProblems {
		slog.Warn("webmail: skipping invalid theme manifest", "error", p)
	}

	// Phase 3 SSE: AEAD-sealed tokens authorize GET /api/events
	// without putting the CSRF cookie in the URL. Keyed off the
	// same ENCRYPTION_KEY as cryptobox + session encryption, via
	// HKDF with a purpose-specific info string so the keyspaces
	// stay disjoint.
	streamTokenSealer, err := push.NewStreamTokenSealer(cfg.EncryptionKey)
	if err != nil {
		slog.Error("webmail: derive event stream token key", "error", err)
		os.Exit(1)
	}

	// Phase 3 WebPush: VAPID identifies the push server to push services
	// (FCM, Mozilla autopush, Apple). The keypair is loaded from env and
	// surfaced to the SPA via GET /api/push/public-key. A missing or invalid
	// config is non-fatal -- the endpoint returns 503 and the SPA disables push.
	vapidCfg := push.VAPIDConfig{
		PrivateKey: cfg.VAPIDPrivateKey,
		PublicKey:  cfg.VAPIDPublicKey,
		Subject:    cfg.VAPIDSubject,
		KeyID:      cfg.VAPIDKeyID,
	}
	if err := vapidCfg.Validate(); err != nil {
		if errors.Is(err, push.ErrVAPIDNotConfigured) && vapidCfg.PrivateKey == "" && vapidCfg.PublicKey == "" && vapidCfg.Subject == "" && vapidCfg.KeyID == "" {
			slog.Warn("webmail: VAPID not configured -- background push disabled")
		} else {
			slog.Warn("webmail: invalid VAPID config -- background push disabled", "error", err)
		}
		vapidCfg = push.VAPIDConfig{}
	}

	realIP, err := wmhttp.NewRealIP(cfg.TrustedProxyCIDRs)
	if err != nil {
		slog.Error("webmail: parse trusted proxies", "error", err)
		os.Exit(1)
	}

	mailclientPool := wmhttp.NewMailclientPool()
	mailclientProvider := wmhttp.NewContextMailclientProvider(mailclientPool)
	mailclientHandoff := newMailclientHandoff()

	// Mail adapters. T19 replaces the T18 stubs with the real
	// IMAP/SMTP translation; every adapter takes the per-session
	// mailclient provider plus any auxiliary dependency (identity
	// service, panel pgxpool).
	mailFactory := mailadapter.NewMailclientFactory(cfg.IMAPHost, cfg.IMAPPort, cfg.SMTPHost, cfg.SMTPPort, cfg.InsecureTLS, cfg.MailRootCAFile)
	mailFactory.SMTPImplicitTLS = cfg.SMTPImplicitTLS
	mailFactory.TLSServerName = cfg.MailTLSServerName
	mailFactory.OnDial = mailclientHandoff.Put
	// Recover a session's IMAP connection after a restart instead of
	// stranding it: the pool is in-memory and was filled only at login.
	mailclientProvider.Sessions = sessionSvc
	mailclientProvider.DialClient = func(ctx context.Context, email string, passwordSource mailclient.PasswordSource) (*mailclient.MailClient, error) {
		return mailFactory.DialClient(ctx, email, "", passwordSource)
	}
	if cfg.AgentDAVBaseURL == "" {
		slog.Error("webmail: WEBMAIL_AGENT_DAV_URL is required")
		os.Exit(1)
	}
	agentDAVClient, err := davclient.NewClient(davclient.Config{
		AgentBaseURL:  cfg.AgentDAVBaseURL,
		InsecureTLS:   cfg.AgentDAVInsecureTLS,
		RootCAFile:    cfg.AgentDAVRootCAFile,
		TLSServerName: cfg.AgentDAVTLSServerName,
	})
	if err != nil {
		slog.Error("webmail: agent davclient init", "error", err)
		os.Exit(1)
	}
	smimeSigner, err := smime.NewSigner(smimeSvc, encKeyring)
	if err != nil {
		slog.Error("webmail: build smime signer", "error", err)
		os.Exit(1)
	}
	smimeVerifier := smime.NewVerifier(nil)
	receiptRepo := receipts.NewRepo(pool)
	receiptMatcher, err := receipts.NewMatcher(receiptRepo)
	if err != nil {
		slog.Error("webmail: build receipt matcher", "error", err)
		os.Exit(1)
	}
	senderOpts := []mailadapter.SenderOption{
		mailadapter.WithAgentBlobFetcher(&agentAttachmentBlobFetcher{
			client:   agentDAVClient,
			sessions: sessionSvc,
		}),
		mailadapter.WithSmimeSigner(smimeSigner),
		mailadapter.WithOpenpgpEncryptor(openpgpencrypt.New(openpgpSvc)),
		mailadapter.WithReceiptRecorder(receiptRepo),
	}
	mailboxLister := mailadapter.NewMailboxLister(mailclientProvider)
	mailboxManager := mailadapter.NewMailboxManager(mailclientProvider)
	mailboxState := mailadapter.NewMailboxState(mailclientProvider)
	emailQuerier := mailadapter.NewQuerier(mailclientProvider)
	emailFetcher := mailadapter.NewFetcher(
		mailclientProvider,
		mailadapter.WithSignatureVerifier(&smimeVerifierAdapter{
			verifier: smimeVerifier,
			repo:     smimeSignatureRepo,
		}),
		mailadapter.WithReceiptMatcher(receiptMatcher),
	)
	emailFlagger := mailadapter.NewFlagger(mailclientProvider)
	threadLookup := mailadapter.NewThreadLookup(mailclientProvider)
	sender := mailadapter.NewSender(mailclientProvider, identitySvc, senderOpts...)
	identityGetter := mailadapter.NewIdentityGetter(identitySvc)
	folderLister := mailadapter.NewFolderLister(mailclientProvider)
	accountLookup := mailadapter.NewAccountLookup(pool)

	dispatcher := wmhttp.NewDispatcher()
	rateLimiter := methods.NewMemoryRateLimiter()

	// Live refresh: an open SSE stream puts an IMAP IDLE watcher on the
	// mailbox it streams. The watcher owns a second connection -- IDLE
	// monopolises one, and the pooled connection keeps changing the selected
	// mailbox for RPC calls -- and publishes into the pooled client's broker
	// so the SSE stream and the WebPush bridge both see its events.
	idleWatchers := newIdleWatcherManager(ctx, dialSessionIdleWatcher(sessionSvc, mailFactory), idleWatcherConfig{
		Linger: defaultIdleWatcherLinger,
		Logger: slog.With("subsys", "mail.idle"),
	})
	idleSource := &poolIdleSource{
		pool:     mailclientPool,
		watchers: idleWatchers,
		logger:   slog.With("subsys", "mail.idle"),
		// Recovery for a stream that arrives before any RPC has rebuilt the
		// session's connection: listing mailboxes re-dials through the pool
		// and repopulates the folder slug map, which is exactly what the
		// stream needs and what the SPA's own next call would have done.
		warm: func(ctx context.Context) error {
			_, err := mailboxLister.ListMailboxes(ctx)
			return err
		},
	}

	eventStreamServer := push.NewEventStreamServer(
		streamTokenSealer,
		push.MatcherFunc(func(r *http.Request, c push.StreamClaims) bool {
			s, ok := wmhttp.SessionFromContext(r.Context())
			if !ok {
				return false
			}
			return s.ID == c.SessionID && s.EmailAccountID == c.EmailAccountID
		}),
		push.WithIdleSource(idleSource),
	)

	var deliveryHub *push.DeliveryHub
	if vapidCfg.Configured() {
		sender, err := push.NewSender(push.SenderConfig{VAPID: vapidCfg})
		if err != nil {
			slog.Error("webmail: build WebPush sender", "error", err)
			os.Exit(1)
		}
		hub, err := push.NewDeliveryHub(push.DeliveryHubConfig{
			Store:    pushSubRepo,
			Recorder: pushSubRepo,
			Sender:   sender,
			Active:   eventStreamServer,
			Logger:   slog.With("subsys", "push.delivery"),
		})
		if err != nil {
			slog.Error("webmail: build push delivery hub", "error", err)
			os.Exit(1)
		}
		deliveryHub = hub
	}
	bridge := newPushBridge(deliveryHub)
	// A connection rebuilt for a recovered session needs the same IDLE
	// watcher Session/login starts, or its event stream never fires.
	mailclientProvider.OnRedial = func(watchCtx context.Context, mc *mailclient.MailClient, accountID uuid.UUID) {
		bridge.Watch(watchCtx, mc, accountID)
	}

	sessionAdapter := newSessionServiceAdapter(sessionSvc, mailclientPool, mailclientHandoff, bridge, ctx)
	auditAdapter := newAuditAdapter(auditRepo)

	sessionDeps := methods.SessionDeps{
		Sessions:          sessionAdapter,
		Mailclient:        mailFactory,
		AccountLookup:     accountLookup,
		Audit:             auditAdapter,
		RateLimiter:       rateLimiter,
		IPProvider:        wmhttp.IPProvider(),
		UserAgentProvider: wmhttp.UserAgentProvider(),
		IdentityLister:    newIdentityLister(identitySvc),
		PrefLister:        newPrefLister(prefRepo),
		FolderLister:      folderLister,
	}

	// Mail-filter (Sieve) service: writes through the core panel's
	// service-token internal endpoint so validation and the agent
	// reprovision stay in one place. Left nil (Filter/* report
	// not-configured) when no service token is set.
	var filterService methods.FilterService
	if cfg.CoreServiceToken != "" {
		filterService = newCoreFilterService(corefilters.NewClient(cfg.CoreAPIURL, cfg.CoreServiceToken, nil))
	}

	registerHandlers(dispatcher, sessionDeps, identityGetter,
		mailboxLister, mailboxManager, mailboxState, emailQuerier, emailFetcher, emailFlagger,
		threadLookup, sender, identitySvc,
		prefRepo, threadCache, streamTokenSealer, pushSubRepo, vapidKeyIDFromConfig(&vapidCfg),
		smimeSvc, smimeSignatureRepo, openpgpSvc,
		templateSvc,
		receiptRepo,
		themeCatalogue,
		filterService,
	)

	// Phase 4 CalDAV. The mount uses a verify-only mailclient factory
	// (no OnDial hook) so password-checking the Basic credential does
	// not leak a connection into the session pool. The CalDAV cache
	// turns the cost of an IMAP dial-per-request into an O(1) HMAC
	// lookup for repeat traffic.
	encKeyBytes, err := hex.DecodeString(cfg.EncryptionKey)
	if err != nil {
		slog.Error("webmail: decode ENCRYPTION_KEY for CalDAV", "error", err)
		os.Exit(1)
	}
	caldavCache, err := caldav.NewCredentialCache(encKeyBytes)
	if err != nil {
		slog.Error("webmail: derive CalDAV credential cache", "error", err)
		os.Exit(1)
	}
	caldavVerifyFactory := mailadapter.NewMailclientFactory(cfg.IMAPHost, cfg.IMAPPort, cfg.SMTPHost, cfg.SMTPPort, cfg.InsecureTLS, cfg.MailRootCAFile)
	caldavVerifyFactory.SMTPImplicitTLS = cfg.SMTPImplicitTLS
	caldavVerifyFactory.TLSServerName = cfg.MailTLSServerName
	caldavResolver := caldav.AccountResolverFunc(func(ctx context.Context, email string) (uuid.UUID, string, caldav.AccountStatus, error) {
		id, owner, _, err := accountLookup.FindByEmail(ctx, email)
		if err != nil {
			return uuid.Nil, "", caldav.AccountStatusMissing, err
		}
		if id == uuid.Nil {
			return uuid.Nil, "", caldav.AccountStatusMissing, nil
		}
		return id, owner, caldav.AccountStatusActive, nil
	})
	caldavDAVBackend, err := caldav.NewAgentBackend(cfg.AgentDAVBaseURL, "/dav/calendar",
		caldav.WithAgentInsecureTLS(cfg.AgentDAVInsecureTLS),
		caldav.WithAgentRootCAFile(cfg.AgentDAVRootCAFile),
		caldav.WithAgentTLSServerName(cfg.AgentDAVTLSServerName),
	)
	if err != nil {
		slog.Error("webmail: build caldav agent backend", "error", err)
		os.Exit(1)
	}
	caldavHandlerCfg := caldav.HandlerConfig{
		Backend: caldav.MiddlewareConfig{
			Resolver:    caldavResolver,
			Verifier:    caldav.IMAPVerifierFunc(caldavVerifyFactory.Dial),
			Cache:       caldavCache,
			RateLimiter: rateLimiter,
			IP:          caldav.IPResolverFunc(func(r *http.Request) net.IP { ip, _ := wmhttp.ClientIPFromContext(r.Context()); return ip }),
		},
		Prefix: "/dav/calendar",
		DAV:    caldavDAVBackend,
	}
	caldavHandler := caldav.NewHTTPHandler(caldavHandlerCfg)
	caldavWellKnown := caldav.WellKnownRedirect(caldavHandlerCfg)

	// Calendar RPC facade. Registered here (not in registerHandlers) because
	// the CalDAV backend is constructed after that call. The SPA calendar
	// talks RPC; Calendar/get bridges the session into the DAV backend and
	// seeds a default calendar on first access via the agent's EnsureDAVRoot.
	dispatcher.Register("Calendar/get", caldav.CalendarGet(caldavDAVBackend, sessionSvc, wmhttp.SessionFromContext))
	dispatcher.Register("Event/query", caldav.EventQuery(caldavDAVBackend, sessionSvc, wmhttp.SessionFromContext))
	dispatcher.Register("Event/set", caldav.EventSet(caldavDAVBackend, sessionSvc, wmhttp.SessionFromContext))

	// iMIP RSVP. Calendar/invite parses the VEVENT invitation out of a
	// message; Calendar/rsvp emails a METHOD:REPLY to the organizer and
	// writes the accepted event into the session's default calendar. The
	// reply + raw-message adapters are mail-locality; the calendar write
	// bridges into the same CalDAV backend Event/set uses.
	inviteSource := mailadapter.NewInviteSource(mailclientProvider)
	dispatcher.Register("Calendar/invite", methods.CalendarInvite(inviteSource))
	dispatcher.Register("Calendar/rsvp", methods.CalendarRsvp(methods.CalendarRsvpDeps{
		Source: inviteSource,
		Reply:  mailadapter.NewCalendarReplier(mailclientProvider),
		Writer: caldav.NewInviteWriter(caldavDAVBackend, sessionSvc, wmhttp.SessionFromContext),
	}))

	// Drafts (agent locality). The SPA autosaves and resumes drafts via
	// Draft/get + Draft/set, which bridge to the agent's /api/drafts API
	// (PUT/GET/DELETE) and HEAD-check attachment blobs so the SPA's
	// upload-missing-then-retry loop works.
	dispatcher.Register("Draft/get", draftbridge.DraftGet(agentDAVClient, sessionSvc, wmhttp.SessionFromContext))
	dispatcher.Register("Draft/set", draftbridge.DraftSet(agentDAVClient, sessionSvc, wmhttp.SessionFromContext))

	// Phase 5 CardDAV. Reuses the credential cache + IMAP verifier
	// + rate limiter from the CalDAV side so brute-force lockouts
	// apply across CalDAV + CardDAV + Session/login.
	carddavDAVBackend, err := carddav.NewAgentBackend(cfg.AgentDAVBaseURL, "/dav/contacts",
		carddav.WithAgentInsecureTLS(cfg.AgentDAVInsecureTLS),
		carddav.WithAgentRootCAFile(cfg.AgentDAVRootCAFile),
		carddav.WithAgentTLSServerName(cfg.AgentDAVTLSServerName),
	)
	if err != nil {
		slog.Error("webmail: build carddav agent backend", "error", err)
		os.Exit(1)
	}
	carddavHandlerCfg := carddav.HandlerConfig{
		Auth:   caldavHandlerCfg.Backend,
		Prefix: "/dav/contacts",
		DAV:    carddavDAVBackend,
	}
	carddavHandler := carddav.NewHTTPHandler(carddavHandlerCfg)
	carddavWellKnown := carddav.WellKnownRedirect(carddavHandlerCfg)

	// Contacts RPC facade over the agent-locality CardDAV backend. Like the
	// calendar, the SPA contacts feature talks RPC, not WebDAV.
	dispatcher.Register("Contact/get", carddav.ContactGet(carddavDAVBackend, sessionSvc, wmhttp.SessionFromContext))
	dispatcher.Register("Contact/set", carddav.ContactSet(carddavDAVBackend, sessionSvc, wmhttp.SessionFromContext))

	// Phase 6 DAV proxy. Storage locality is agent-only in this
	// checkpoint, so the session-gated proxy routes are always mounted.
	var davProxyCalendar, davProxyContacts, davProxyBlob http.Handler
	calProxy, err := wmproxy.NewDAVHandler(wmproxy.Config{
		Kind:          wmproxy.KindCalendar,
		MountPath:     "/dav-proxy/calendar",
		Client:        agentDAVClient,
		Sessions:      sessionSvc,
		SessionGetter: wmhttp.SessionFromContext,
		Logger:        slog.Default(),
	})
	if err != nil {
		slog.Error("webmail: dav proxy calendar init", "error", err)
		os.Exit(1)
	}
	contactsProxy, err := wmproxy.NewDAVHandler(wmproxy.Config{
		Kind:          wmproxy.KindContacts,
		MountPath:     "/dav-proxy/contacts",
		Client:        agentDAVClient,
		Sessions:      sessionSvc,
		SessionGetter: wmhttp.SessionFromContext,
		Logger:        slog.Default(),
	})
	if err != nil {
		slog.Error("webmail: dav proxy contacts init", "error", err)
		os.Exit(1)
	}
	blobProxy, err := wmproxy.NewBlobHandler(wmproxy.BlobConfig{
		MountPath:     "/dav-proxy/blob",
		Client:        agentDAVClient,
		Sessions:      sessionSvc,
		SessionGetter: wmhttp.SessionFromContext,
		Logger:        slog.Default(),
	})
	if err != nil {
		slog.Error("webmail: blob proxy init", "error", err)
		os.Exit(1)
	}
	davProxyCalendar = calProxy
	davProxyContacts = contactsProxy
	davProxyBlob = blobProxy

	router := wmhttp.NewRouter(wmhttp.RouterDeps{
		Dispatcher:       dispatcher,
		RealIP:           realIP,
		OriginCheckMW:    wmhttp.OriginCheckWithSameOrigin(allowedOrigins(cfg)),
		SecurityMW:       wmhttp.SecurityHeaders(cfg.PanelOrigin),
		SessionMW:        wmhttp.SessionMiddleware(sessionSvc),
		RPCSessionMW:     wmhttp.OptionalSessionMiddleware(sessionSvc),
		CSRFMW:           wmhttp.CSRFMiddleware(),
		Attachment:       newAttachmentHandler(mailclientProvider),
		ImgProxy:         wmhttp.NewImgProxy().Handle,
		EventStream:      eventStreamServer.Handle,
		PushPublicKey:    push.PublicKeyHandler(vapidCfg),
		CalDAV:           caldavHandler,
		CalDAVWellKnown:  caldavWellKnown,
		CardDAV:          carddavHandler,
		CardDAVWellKnown: carddavWellKnown,
		DAVProxyCalendar: davProxyCalendar,
		DAVProxyContacts: davProxyContacts,
		BlobProxy:        davProxyBlob,
		SPAFallback:      spaFallback(filepath.Join(cfg.WebmailDataDir, "spa")),
	})

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}

	var metricsListener *wmmetrics.Listener
	if cfg.MetricsListenAddr != "" {
		metricsListener, err = wmmetrics.NewListener(wmmetrics.DefaultListenerConfig(cfg.MetricsListenAddr))
		if err != nil {
			slog.Error("webmail: metrics listener init", "error", err)
			os.Exit(1)
		}
	}

	sweeperDone := make(chan struct{})
	go runWorker(ctx, cancel, "session sweeper", sweeperDone, func() {
		startSessionSweeper(ctx, sessionRepo, mailclientPool, pushSubRepo)
	})

	var metricsDone chan struct{}
	if metricsListener != nil {
		metricsDone = make(chan struct{})
		go runWorker(ctx, cancel, "metrics server", metricsDone, func() {
			slog.Info("webmail: metrics listening", "addr", cfg.MetricsListenAddr)
			if err := metricsListener.Run(ctx); err != nil {
				slog.Error("webmail: metrics serve", "error", err)
				cancel()
			}
		})
	}

	// Phase 6.1 C6: under agent locality, run the composer-index
	// pipeline (tailer + snapshotter) in process. The pipeline is
	// nil under panel locality so the existing Phase 5 panel-side
	// repos remain the only read surface there.
	var agentTLS *tls.Config
	if !cfg.AgentGRPCTestInsecure {
		agentTLS, err = buildAgentClientTLSConfig(ctx, pool, encKeyring)
		if err != nil {
			slog.Error("webmail: agent grpc tls config", "error", err)
			os.Exit(1)
		}
	}
	dialer, err := buildIndexNodeDialer(pool, agentTLS, cfg.AgentGRPCTestInsecure)
	if err != nil {
		slog.Error("webmail: index node dialer init", "error", err)
		os.Exit(1)
	}
	indexPipeline, err := index.NewPipeline(buildIndexPipelineConfig(pool, dialer, cfg))
	if err != nil {
		slog.Error("webmail: index pipeline init", "error", err)
		os.Exit(1)
	}
	var indexPipelineDone <-chan struct{}
	if indexPipeline != nil {
		indexPipelineDone = indexPipeline.Run(ctx)
		slog.Info("webmail: composer index pipeline started")
	}

	serverDone := make(chan struct{})
	go runWorker(ctx, cancel, "http server", serverDone, func() {
		slog.Info("webmail: listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("webmail: serve", "error", err)
			cancel()
		}
	})

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	select {
	case sig := <-sigs:
		slog.Info("webmail: shutdown signal", "signal", sig.String())
	case <-ctx.Done():
		slog.Info("webmail: shutdown via context", "reason", ctx.Err())
	}

	shutCtx, shutCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer shutCancel()
	if metricsListener != nil {
		metricsListener.Shutdown()
	}
	// End SSE streams first. They are long-lived HTTP requests, so
	// Shutdown waits for them: one open stream used to burn the entire
	// graceful-shutdown budget on every deploy. RPC requests still drain
	// normally.
	if eventStreamServer != nil {
		eventStreamServer.Close()
	}
	// The streams are gone, so every watcher reference is released. Stop them
	// without waiting out the linger window each one just entered.
	idleWatchers.Close()
	if err := srv.Shutdown(shutCtx); err != nil {
		slog.Error("webmail: graceful shutdown", "error", err)
	}
	if indexPipeline != nil {
		// Its own budget: reusing shutCtx meant a slow HTTP shutdown
		// handed the pipeline an already-expired context, so it never
		// got a chance to stop cleanly.
		indexCtx, indexCancel := context.WithTimeout(context.Background(), shutdownTimeout)
		if err := indexPipeline.Shutdown(indexCtx); err != nil {
			slog.Warn("webmail: index pipeline shutdown", "error", err)
		}
		indexCancel()
	}
	cancel()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer waitCancel()
	waitForWorker(waitCtx, "http server", serverDone)
	if metricsDone != nil {
		waitForWorker(waitCtx, "metrics server", metricsDone)
	}
	if indexPipelineDone != nil {
		select {
		case <-indexPipelineDone:
		case <-waitCtx.Done():
			slog.Warn("webmail: index pipeline did not exit within shutdown window")
		}
	}
	waitForWorker(waitCtx, "session sweeper", sweeperDone)
	mailclientPool.CloseAll()
}

// allowedOrigins returns the extra Origin allowlist the router
// middleware consumes. The webmail app's own origin is accepted
// dynamically from the request host.
func allowedOrigins(cfg *config.Config) []string {
	out := []string{}
	if cfg.PanelOrigin != "" {
		out = append(out, cfg.PanelOrigin)
	}
	return out
}

// newAttachmentHandler composes the received-attachment download route:
// the handler streams parts through the session's own IMAP connection
// via the mail adapter, the same provider the Email/* RPCs use.
func newAttachmentHandler(provider mailadapter.MailclientProvider) http.HandlerFunc {
	return wmhttp.NewAttachmentHandler(mailadapter.NewAttachmentFetcher(provider))
}

// spaFallback serves the static SPA bundle from root with HTML5
// history-mode fallback: route-like misses (e.g. /login, /inbox,
// /inbox/123) return index.html so the client-side React Router can
// pick up the route. API misses and missing static assets stay 404 so
// fetch callers and the service worker never cache the HTML shell as
// an API or asset response.
func spaFallback(root string) http.HandlerFunc {
	fs := http.FileServer(http.Dir(root))
	rootPath := filepath.Clean(root)
	indexPath := filepath.Join(rootPath, "index.html")
	return func(w http.ResponseWriter, r *http.Request) {
		clean := path.Clean("/" + strings.TrimPrefix(r.URL.Path, "/"))
		if isSPAFallbackAPIPath(clean) {
			http.NotFound(w, r)
			return
		}
		if clean == "/" {
			fs.ServeHTTP(w, r)
			return
		}
		full, ok := spaBundlePath(rootPath, clean)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if _, err := os.Stat(full); err == nil {
			fs.ServeHTTP(w, r)
			return
		} else if !os.IsNotExist(err) {
			http.NotFound(w, r)
			return
		}
		if isSPAFallbackAssetPath(clean) {
			http.NotFound(w, r)
			return
		}
		http.ServeFile(w, r, indexPath)
	}
}

func spaBundlePath(root, cleanURLPath string) (string, bool) {
	full := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(cleanURLPath, "/")))
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return full, true
}

func isSPAFallbackAPIPath(cleanURLPath string) bool {
	return cleanURLPath == "/api" || strings.HasPrefix(cleanURLPath, "/api/")
}

func isSPAFallbackAssetPath(cleanURLPath string) bool {
	return cleanURLPath == "/assets" || strings.HasPrefix(cleanURLPath, "/assets/") || path.Ext(cleanURLPath) != ""
}

// registerHandlers binds every Dispatcher method name to its handler
// constructor. The full list lives here (rather than scattered across
// packages) so a reader can see the wire surface in one place.
func registerHandlers(
	d *wmhttp.Dispatcher,
	sessionDeps methods.SessionDeps,
	identityGetter methods.IdentityGetter,
	mailboxLister methods.MailboxLister,
	mailboxManager methods.MailboxManager,
	mailboxState methods.MailboxState,
	emailQuerier methods.EmailQuerier,
	emailFetcher methods.EmailFetcher,
	emailFlagger methods.EmailFlagger,
	threadLookup methods.ThreadLookup,
	sender methods.Sender,
	identitySvc methods.IdentityService,
	prefRepo methods.PrefRepo,
	cache *thread.Cache,
	streamTokenMinter methods.StreamTokenMinter,
	pushStore methods.PushSubscriptionStore,
	vapidKeyID methods.VAPIDKeyIDProvider,
	smimeCerts methods.SmimeCertService,
	smimeSignatures methods.SignatureLookupService,
	openpgpSvc methods.OpenpgpService,
	templateSvc methods.TemplateService,
	receiptLister methods.ReceiptLister,
	themeCatalogue []theme.Manifest,
	filterService methods.FilterService,
) {
	// Session
	d.Register("Session/login", methods.SessionLogin(sessionDeps))
	d.Register("Session/logout", methods.SessionLogout(sessionDeps))
	d.Register("Session/me", methods.SessionMe(sessionDeps))

	// Mailbox
	d.Register("Mailbox/get", methods.MailboxGet(mailboxLister, mailboxState))
	d.Register("Mailbox/set", methods.MailboxSet(mailboxManager))
	d.Register("Mailbox/changes", methods.MailboxChanges(mailboxState))

	// Email
	d.Register("Email/query", methods.EmailQuery(emailQuerier, cache))
	d.Register("Email/get", methods.EmailGet(emailFetcher))
	d.Register("Email/set", methods.EmailSet(emailFlagger))
	d.Register("Email/import", methods.EmailImport())
	d.Register("Email/send", methods.EmailSend(methods.EmailSendDeps{
		Sender:          sender,
		Identities:      identityGetter,
		HashAttachments: true,
	}))

	// Thread
	d.Register("Thread/get", methods.ThreadGet(threadLookup))

	// Identity
	d.Register("Identity/get", methods.IdentityGet(identitySvc))
	d.Register("Identity/set", methods.IdentitySet(identitySvc))

	// Pref
	d.Register("Pref/get", methods.PrefGet(prefRepo))
	d.Register("Pref/set", methods.PrefSet(prefRepo))

	// Phase 8-B theme manifest catalogue (operator allowlist).
	d.Register("Theme/list", methods.ThemeList(themeCatalogue))

	// SavedSearch
	d.Register("SavedSearch/get", methods.SavedSearchGet(prefRepo))
	d.Register("SavedSearch/set", methods.SavedSearchSet(prefRepo))

	// EventStreamToken (Phase 3) — mints AEAD tokens that authorize
	// GET /api/events for one session + mailbox. The /api/events
	// route itself lands in A2; A1 only ships the mint surface.
	d.Register("EventStreamToken/create", methods.EventStreamTokenCreate(streamTokenMinter, mailboxLister))

	// PushSubscription (Phase 3) — registers a browser WebPush endpoint
	// with the server so the IDLE fan-out can deliver background
	// notifications when no SSE consumer is active for the affected
	// mailbox.
	d.Register("PushSubscription/upsert", methods.PushSubscriptionUpsert(pushStore, vapidKeyID))
	d.Register("PushSubscription/delete", methods.PushSubscriptionDelete(pushStore))

	// S/MIME cert storage
	d.Register("Smime/cert/upload", methods.SmimeCertUpload(smimeCerts))
	d.Register("Smime/cert/list", methods.SmimeCertList(smimeCerts))
	d.Register("Smime/cert/delete", methods.SmimeCertDelete(smimeCerts))

	// S/MIME inbound signature lookups (per-message badge)
	d.Register("Signature/get", methods.SignatureGet(smimeSignatures))

	// OpenPGP private-key storage + recipient trust ring. The panel
	// only sees AES-GCM ciphertext + nonce + Argon2id parameters; the
	// plaintext private key never leaves the SPA.
	d.Register("Openpgp/key/upload", methods.OpenpgpKeyUpload(openpgpSvc))
	d.Register("Openpgp/key/list", methods.OpenpgpKeyList(openpgpSvc))
	d.Register("Openpgp/key/delete", methods.OpenpgpKeyDelete(openpgpSvc))
	d.Register("Openpgp/ring/import", methods.OpenpgpRingImport(openpgpSvc))
	d.Register("Openpgp/ring/list", methods.OpenpgpRingList(openpgpSvc))
	d.Register("Openpgp/ring/delete", methods.OpenpgpRingDelete(openpgpSvc))

	// Templates (panel-local store; compose inserts + a settings manager).
	d.Register("Template/get", methods.TemplateGet(templateSvc))
	d.Register("Template/set", methods.TemplateSet(templateSvc))

	// Read receipts (inbound MDNs the fetch-path matcher recorded).
	d.Register("Receipt/list", methods.ReceiptList(receiptLister))

	// Mail filters (Sieve) via the core panel internal endpoint
	d.Register("Filter/get", methods.FilterGet(filterService))
	d.Register("Filter/set", methods.FilterSet(filterService))
}

// vapidKeyIDFromConfig adapts the live VAPIDConfig (which can change
// across deployments via env-driven config Load) into a stable
// VAPIDKeyIDProvider read at request time. Capturing the *config means
// a hot reload of the binary picks up the new key id without the
// handler needing to take a lock.
func vapidKeyIDFromConfig(cfg *push.VAPIDConfig) methods.VAPIDKeyIDProvider {
	return methods.VAPIDKeyIDFunc(func() string {
		if cfg == nil {
			return ""
		}
		return cfg.KeyID
	})
}

// sessionSweepStore is the part of the session repo the sweeper uses.
type sessionSweepStore interface {
	DeleteExpired(ctx context.Context) (int64, error)
	LiveIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]struct{}, error)
}

// failedPushPruner is the part of the push subscription repo the sweeper
// uses.
type failedPushPruner interface {
	DeleteFailedOlderThan(ctx context.Context, cutoff time.Time) (int64, error)
}

// startSessionSweeper purges expired session rows, releases the pooled
// IMAP clients of ended sessions, and deletes long-failed push
// subscriptions on a 60-second tick, and exits when ctx is cancelled.
func startSessionSweeper(ctx context.Context, repo sessionSweepStore, pool *wmhttp.MailclientPool, push failedPushPruner) {
	ticker := time.NewTicker(sessionSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweep(ctx, repo, pool)
			pruneFailedPushSubscriptions(ctx, push)
		}
	}
}

// pruneFailedPushSubscriptions deletes subscriptions that failed more than
// failedPushSubscriptionRetention ago. Failures are logged and retried on
// the next tick.
func pruneFailedPushSubscriptions(ctx context.Context, push failedPushPruner) {
	pruneCtx, cancel := context.WithTimeout(ctx, sessionSweepQueryTimeout)
	defer cancel()
	n, err := push.DeleteFailedOlderThan(pruneCtx, time.Now().Add(-failedPushSubscriptionRetention))
	if err != nil {
		slog.Warn("webmail: prune failed push subscriptions", "error", err)
	} else if n > 0 {
		slog.Info("webmail: pruned failed push subscriptions", "count", n)
	}
}

// sweep runs one cleanup pass: it deletes expired session rows, then
// drops the pooled IMAP client of every session that no longer has a
// live row. Sessions end without a logout all the time (expiry, admin
// revocation, account deletion), and without the second step their
// connection and the push watcher bound to it stayed open until the
// process restarted. Failures are logged but non-fatal so a transient
// Postgres outage does not kill the sweeper goroutine; a failed
// liveness query drops nothing.
func sweep(ctx context.Context, repo sessionSweepStore, pool *wmhttp.MailclientPool) {
	deleteCtx, cancelDelete := context.WithTimeout(ctx, sessionSweepQueryTimeout)
	n, err := repo.DeleteExpired(deleteCtx)
	cancelDelete()
	if err != nil {
		slog.Warn("webmail: sweep expired sessions", "error", err)
	} else if n > 0 {
		slog.Info("webmail: swept expired sessions", "count", n)
	}
	held := pool.SessionIDs()
	if len(held) == 0 {
		return
	}
	liveCtx, cancelLive := context.WithTimeout(ctx, sessionSweepQueryTimeout)
	live, err := repo.LiveIDs(liveCtx, held)
	cancelLive()
	if err != nil {
		slog.Warn("webmail: sweep pooled mail connections", "error", err)
		return
	}
	var dropped int
	for _, id := range held {
		if _, ok := live[id]; !ok {
			pool.Drop(id)
			dropped++
		}
	}
	if dropped > 0 {
		slog.Info("webmail: released mail connections of ended sessions", "count", dropped)
	}
}

func runWorker(ctx context.Context, cancel context.CancelFunc, name string, done chan<- struct{}, fn func()) {
	defer close(done)
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, "webmail: worker panic",
				"worker", name,
				"panic", r,
				"stack", string(debug.Stack()),
			)
			cancel()
		}
	}()
	fn()
}

func waitForWorker(ctx context.Context, name string, done <-chan struct{}) {
	select {
	case <-done:
	case <-ctx.Done():
		slog.Warn("webmail: worker did not stop before shutdown timeout", "worker", name, "error", ctx.Err())
	}
}

// sessionServiceAdapter satisfies methods.SessionService over
// *session.Service. The adapter also clears the mailclient pool entry
// on Logout so the IMAP connection goes away with the session row.
// Living in main keeps the http and methods packages free of a
// transitive dep cycle (methods imports http, http cannot import
// methods).
type sessionServiceAdapter struct {
	inner     *session.Service
	pool      *wmhttp.MailclientPool
	handoff   *mailclientHandoff
	bridge    *pushBridge
	bridgeCtx context.Context
}

func newSessionServiceAdapter(inner *session.Service, pool *wmhttp.MailclientPool, handoff *mailclientHandoff, bridge *pushBridge, bridgeCtx context.Context) *sessionServiceAdapter {
	return &sessionServiceAdapter{
		inner:     inner,
		pool:      pool,
		handoff:   handoff,
		bridge:    bridge,
		bridgeCtx: bridgeCtx,
	}
}

func (a *sessionServiceAdapter) Login(ctx context.Context, in methods.SessionLoginInput) (methods.SessionLoginOutput, error) {
	if a == nil || a.inner == nil {
		return methods.SessionLoginOutput{}, errors.New("webmail: session service adapter not wired")
	}
	out, err := a.inner.Login(ctx, session.LoginInput{
		EmailAccountID: in.EmailAccountID,
		AuthVersion:    in.AuthVersion,
		OwnerEmail:     in.OwnerEmail,
		IMAPPassword:   in.IMAPPassword,
		IP:             in.IP,
		UserAgent:      in.UserAgent,
		Remember:       in.Remember,
	})
	if err != nil {
		if a.handoff != nil {
			a.handoff.Drop(ctx)
		}
		if errors.Is(err, session.ErrNotFound) {
			return methods.SessionLoginOutput{}, methods.ErrLoginRevoked
		}
		return methods.SessionLoginOutput{}, err
	}
	if a.pool != nil && a.handoff != nil {
		if mc, ok := a.handoff.Take(ctx); ok {
			a.pool.Put(out.SessionID, mc)
			if a.bridge != nil && a.bridgeCtx != nil {
				a.bridge.Watch(a.bridgeCtx, mc, in.EmailAccountID)
			}
		}
	}
	return methods.SessionLoginOutput{
		SessionID: out.SessionID,
		CSRFToken: out.CSRFToken,
		ExpiresAt: out.ExpiresAt,
	}, nil
}

func (a *sessionServiceAdapter) Logout(ctx context.Context, id uuid.UUID) error {
	if a == nil || a.inner == nil {
		return errors.New("webmail: session service adapter not wired")
	}
	if err := a.inner.Logout(ctx, id); err != nil {
		return err
	}
	if a.pool != nil {
		a.pool.Drop(id)
	}
	return nil
}

// mailclientHandoff carries the already-authenticated MailClient from
// Session/login's IMAP credential check to the newly persisted session
// id. Session/login stamps a server-generated attempt id that survives
// the context.WithTimeout wrapper around Dial, so both halves share one
// attempt-local key without storing plaintext credentials or matching
// on email addresses.
type mailclientHandoff struct {
	mu      sync.Mutex
	clients map[string]*mailclient.MailClient
}

func newMailclientHandoff() *mailclientHandoff {
	return &mailclientHandoff{clients: map[string]*mailclient.MailClient{}}
}

func (h *mailclientHandoff) Put(ctx context.Context, mc *mailclient.MailClient) error {
	if h == nil || mc == nil {
		return nil
	}
	key := mailclientHandoffKey(ctx)
	if key == "" {
		_ = mc.Close()
		return errors.New("webmail: login attempt id missing for mailclient handoff")
	}
	h.mu.Lock()
	old := h.clients[key]
	h.clients[key] = mc
	h.mu.Unlock()
	if old != nil && old != mc {
		_ = old.Close()
	}
	return nil
}

func (h *mailclientHandoff) Take(ctx context.Context) (*mailclient.MailClient, bool) {
	if h == nil {
		return nil, false
	}
	key := mailclientHandoffKey(ctx)
	if key == "" {
		return nil, false
	}
	h.mu.Lock()
	mc, ok := h.clients[key]
	delete(h.clients, key)
	h.mu.Unlock()
	return mc, ok
}

type agentAttachmentBlobFetcher struct {
	client   *davclient.Client
	sessions interface {
		WithRevealedPassword(ctx context.Context, id uuid.UUID, fn func(session.Session, []byte) error) error
	}
}

func (f *agentAttachmentBlobFetcher) FetchAttachmentBlob(ctx context.Context, sha256Hex string, maxBytes int64) ([]byte, error) {
	if f == nil || f.client == nil || f.sessions == nil {
		return nil, errors.New("agent attachment blob fetcher is not wired")
	}
	if !looksLikeSHA256Hex(sha256Hex) {
		return nil, errors.New("invalid attachment hash")
	}
	sess, ok := wmhttp.SessionFromContext(ctx)
	if !ok {
		return nil, errors.New("missing session")
	}
	mailbox := strings.TrimSpace(sess.OwnerEmail)
	if mailbox == "" {
		return nil, errors.New("session has no mailbox identity")
	}
	var body []byte
	err := f.sessions.WithRevealedPassword(ctx, sess.ID, func(_ session.Session, pw []byte) error {
		callCtx := davclient.ContextWithCredential(ctx, davclient.Credential{
			Mailbox:       mailbox,
			PasswordBytes: pw,
		})
		resp, err := f.client.Do(callCtx, http.MethodGet, "/api/drafts/blob/"+sha256Hex, nil, nil)
		if err != nil {
			return fmt.Errorf("GET agent blob: %w", err)
		}
		defer resp.Body.Close() //nolint:errcheck
		switch resp.StatusCode {
		case http.StatusOK:
			limit := maxBytes + 1
			if limit <= 0 {
				limit = 1
			}
			got, err := io.ReadAll(io.LimitReader(resp.Body, limit))
			if err != nil {
				return fmt.Errorf("read agent blob: %w", err)
			}
			if maxBytes >= 0 && int64(len(got)) > maxBytes {
				return errors.New("agent blob is too large")
			}
			body = got
			return nil
		case http.StatusNotFound:
			return errors.New("agent blob not found")
		case http.StatusUnauthorized, http.StatusForbidden:
			return errors.New("agent rejected attachment credentials")
		default:
			return fmt.Errorf("agent blob status %d", resp.StatusCode)
		}
	})
	if err != nil {
		return nil, err
	}
	return body, nil
}

func looksLikeSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
		case c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

func (h *mailclientHandoff) Drop(ctx context.Context) {
	mc, ok := h.Take(ctx)
	if ok && mc != nil {
		_ = mc.Close()
	}
}

func mailclientHandoffKey(ctx context.Context) string {
	return methods.LoginAttemptID(ctx)
}

// auditAdapter satisfies methods.AuditRecorder over *audit.Repo. The
// types are field-for-field identical; the adapter is a one-line copy.
type auditAdapter struct {
	repo *audit.Repo
}

func newAuditAdapter(repo *audit.Repo) *auditAdapter {
	return &auditAdapter{repo: repo}
}

func (a *auditAdapter) Record(ctx context.Context, ev methods.AuditEvent) error {
	if a == nil || a.repo == nil {
		return errors.New("webmail: audit adapter not wired")
	}
	return a.repo.Record(ctx, audit.Event{
		UserID:       ev.UserID,
		Role:         ev.Role,
		Action:       ev.Action,
		ResourceType: ev.ResourceType,
		ResourceID:   ev.ResourceID,
		IPAddress:    ev.IPAddress,
		Details:      ev.Details,
	})
}

type smimeIdentityLookup struct {
	svc *identity.Service
}

func newSmimeIdentityLookup(svc *identity.Service) *smimeIdentityLookup {
	return &smimeIdentityLookup{svc: svc}
}

func (l *smimeIdentityLookup) LookupByEmail(ctx context.Context, accountID uuid.UUID, email string) (uuid.UUID, bool, error) {
	if l == nil || l.svc == nil {
		return uuid.Nil, false, errors.New("webmail: smime identity lookup not wired")
	}
	want := strings.ToLower(strings.TrimSpace(email))
	if want == "" {
		return uuid.Nil, false, nil
	}
	rows, err := l.svc.List(ctx, accountID)
	if err != nil {
		return uuid.Nil, false, err
	}
	for _, row := range rows {
		if strings.ToLower(strings.TrimSpace(row.FromEmail)) == want {
			return row.ID, true, nil
		}
	}
	return uuid.Nil, false, nil
}

type smimeAuditAdapter struct {
	repo *audit.Repo
}

func newSmimeAuditAdapter(repo *audit.Repo) *smimeAuditAdapter {
	return &smimeAuditAdapter{repo: repo}
}

func (a *smimeAuditAdapter) Record(ctx context.Context, ev smime.AuditEvent) {
	if a == nil || a.repo == nil {
		slog.Warn("webmail: smime audit adapter not wired")
		return
	}
	details := map[string]any{
		"email_account_id": ev.EmailAccountID.String(),
		"outcome":          ev.Outcome,
	}
	if ev.IdentityID != nil {
		details["identity_id"] = ev.IdentityID.String()
	}
	if ev.FingerprintSHA256Hex != "" {
		details["fingerprint_sha256"] = ev.FingerprintSHA256Hex
	}
	resourceID := ev.EmailAccountID.String()
	if ev.FingerprintSHA256Hex != "" {
		resourceID = ev.FingerprintSHA256Hex
	}
	if err := a.repo.Record(ctx, audit.Event{
		Role:         "webmail",
		Action:       "webmail.smime_cert." + strings.TrimSpace(ev.Action),
		ResourceType: "smime_cert",
		ResourceID:   resourceID,
		Details:      details,
	}); err != nil {
		slog.Warn("webmail: smime audit record failed", "error", err)
	}
}

// smimeVerifierAdapter satisfies mailadapter.SignatureVerifier by
// running the inbound multipart/signed body through smime.Verifier
// and persisting the resulting SignatureRecord.
type smimeVerifierAdapter struct {
	verifier *smime.Verifier
	repo     *smime.SignatureRepo
}

func (a *smimeVerifierAdapter) Verify(ctx context.Context, accountID uuid.UUID, mailbox string, uidvalidity, uid uint32, raw []byte) {
	if a == nil || a.verifier == nil || a.repo == nil {
		return
	}
	rec, err := a.verifier.Verify(smime.VerifyInput{
		EmailAccountID: accountID,
		Mailbox:        mailbox,
		UIDValidity:    uidvalidity,
		UID:            uid,
		MIMEBody:       raw,
	})
	if err != nil {
		slog.Warn("webmail: smime verify failed", "error", err, "uid", uid)
		return
	}
	if _, err := a.repo.Create(ctx, rec); err != nil {
		slog.Warn("webmail: smime signature_record persist failed", "error", err, "uid", uid)
	}
}

// identityListerAdapter satisfies methods.IdentityLister by translating
// the typed []identity.Identity into the []any wire-shape that
// Session/me passes through unchanged.
type identityListerAdapter struct {
	svc *identity.Service
}

func newIdentityLister(svc *identity.Service) *identityListerAdapter {
	return &identityListerAdapter{svc: svc}
}

func (a *identityListerAdapter) ListIdentities(ctx context.Context, accountID uuid.UUID) ([]any, error) {
	if a == nil || a.svc == nil {
		return nil, errors.New("webmail: identity lister not wired")
	}
	rows, err := a.svc.List(ctx, accountID)
	if err != nil {
		return nil, err
	}
	out := make([]any, 0, len(rows))
	for _, r := range rows {
		out = append(out, map[string]any{
			"id":             r.ID,
			"display_name":   r.DisplayName,
			"from_email":     r.FromEmail,
			"reply_to":       r.ReplyTo,
			"signature_html": r.SignatureHTML,
			"signature_text": r.SignatureText,
			"is_default":     r.IsDefault,
			"created_at":     r.CreatedAt,
			"updated_at":     r.UpdatedAt,
		})
	}
	return out, nil
}

// prefListerAdapter satisfies methods.PrefLister. The repo returns a
// map[string]json.RawMessage; Session/me expects map[string]any. The
// raw JSON is passed through unmarshalled because the SPA caches it
// verbatim and we don't want to invent a typed schema here.
type prefListerAdapter struct {
	repo *pref.Repo
}

func newPrefLister(repo *pref.Repo) *prefListerAdapter {
	return &prefListerAdapter{repo: repo}
}

func (a *prefListerAdapter) ListPrefs(ctx context.Context, accountID uuid.UUID) (map[string]any, error) {
	if a == nil || a.repo == nil {
		return nil, errors.New("webmail: pref lister not wired")
	}
	got, err := a.repo.Get(ctx, accountID, nil)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(got))
	for k, v := range got {
		out[k] = v
	}
	return out, nil
}

// Compile-time guards: every adapter must satisfy the matching
// methods.* interface. Catches a drift between the methods contracts
// and main's wiring at build time rather than at startup.
var (
	_ methods.SessionService = (*sessionServiceAdapter)(nil)
	_ methods.AuditRecorder  = (*auditAdapter)(nil)
	_ methods.IdentityLister = (*identityListerAdapter)(nil)
	_ methods.PrefLister     = (*prefListerAdapter)(nil)
)

// dialSessionIdleWatcher builds the manager's dialer: reveal the session's
// stored IMAP password just long enough to authenticate a second connection to
// the same server, and hand the watcher back to the manager.
//
// The plaintext stays inside WithRevealedPassword's callback -- it is never
// stored in the Config or logged -- and the watcher publishes into the pooled
// client's broker so the SSE stream and the WebPush bridge share one publisher.
func dialSessionIdleWatcher(sessions *session.Service, factory *mailadapter.MailclientFactory) idleWatcherDialer {
	return func(ctx context.Context, sessionID uuid.UUID, folder string, broker *mailclient.IdleBroker) (idleWatcher, error) {
		// Declared as the interface, not as *mailclient.IdleWatcher: a typed
		// nil pointer returned through an interface is not nil, and the
		// manager would call Done on it.
		var watcher idleWatcher
		err := sessions.WithRevealedPassword(ctx, sessionID, func(sess session.Session, password []byte) error {
			cfg := factory.ClientConfig(sess.OwnerEmail, "", func(_ context.Context, use func(string) error) error {
				return use(string(password))
			})
			dialed, dialErr := mailclient.DialIdleWatcher(ctx, cfg, folder, broker)
			if dialErr != nil {
				return dialErr
			}
			watcher = dialed
			return nil
		})
		if err != nil {
			return nil, err
		}
		return watcher, nil
	}
}

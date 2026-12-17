// phpanelctl is the operator-side CLI for the panel. At the moment it
// only covers the mTLS bootstrap flow; other admin actions stay in the
// web UI until a clear case appears for moving them here.
//
// Commands:
//
//	phpanelctl info
//	    Print the root CA fingerprint (the sha256:<hex> value the admin
//	    pastes into the agent's bootstrap.core_ca_fingerprint key) and
//	    its not-after.
//
//	phpanelctl issue-token <node-id>
//	    Mint a single-use bootstrap token for the given node and print
//	    it along with the CA fingerprint + TTL. Any prior pending
//	    token for the node is invalidated.
//
//	phpanelctl bootstrap <node-id> --token <plaintext>
//	    Dial the agent at its configured agent_url, walk
//	    Initiate → sign → Finalize, and mark the node bootstrapped.
//	    Re-runnable as long as the token has not been consumed and
//	    the agent has not yet completed a prior Finalize.
//
//	phpanelctl verify-agent-mtls <node-id>
//	    Dial an already-bootstrapped agent with the panel's mTLS client
//	    certificate and run ListResources. Used by release smoke tests
//	    to prove the post-bootstrap mTLS channel is usable.
//
//	phpanelctl verify-control-plane --node-id <node-id>
//	    Verify a fresh heartbeat, usable panel-to-agent mTLS, persisted
//	    cert metadata, and a drained control event (cert_renewed by default).
//
//	phpanelctl tenant-lifecycle-smoke --node-id <node-id>
//	    Create a disposable tenant on a bootstrapped node, push an
//	    update, suspend, activate, terminate, and verify each state over
//	    the normal mTLS agent resource API.
//
//	phpanelctl file-app-smoke --account-id <account-id>
//	    Exercise the file-manager's agent backend for one placed tenant:
//	    write, stat, browse, read, search, and delete a disposable file.
//
//	phpanelctl web-runtime-smoke --account-id <account-id> --url <base-url>
//	    Write a disposable PHP probe through the agent file service,
//	    fetch it through the tenant vhost, verify PHP execution, and
//	    remove the probe.
//
//	phpanelctl database-app-smoke --account-id <account-id>
//	    Create a disposable tenant database, exercise db-manager-style
//	    agent RPCs, and delete the database again.
//
//	phpanelctl runtime-switch-smoke --account-id <account-id> --runtime <name> --version <version>
//	    Switch a validation tenant to a target runtime, verify the agent
//	    sees it, then restore the original runtime.
//
//	phpanelctl runtime-catalog-smoke --node-id <node-id>
//	    Create, edit, scope out/in, push, and delete a disposable
//	    runtime catalog entry against one bootstrapped node.
//
//	phpanelctl domain-dns-ssl-smoke --domain-id <domain-id> --dns-node-id <node-id>
//	    Verify an existing validation domain's agent desired state, SSL
//	    metadata, optional ACME renewal event, and DNS zone health.
//
//	phpanelctl dns-record-lifecycle-smoke --domain-id <domain-id> --dns-node-id <node-id>
//	    Create, update, and delete a disposable TXT record in an
//	    existing validation domain's DNS zone, proving the panel-side
//	    record lifecycle reaches the agent desired state.
//
//	phpanelctl dns-zone-lifecycle-smoke --dns-node-id <node-id>
//	    Create a disposable Knot zone on one DNS node, sync/update one
//	    TXT record, verify ZoneHealth, and delete the zone.
//
//	phpanelctl revoke <node-id>
//	    Mark the node's mTLS cert as revoked. The panel's gRPC server
//	    refuses subsequent mTLS connections whose client-cert CN
//	    matches the node id. Existing in-flight connections are not
//	    torn down — the check runs at handshake time — so a compromised
//	    agent may continue on an open connection until it reconnects.
//
//	phpanelctl unrevoke <node-id>
//	    Clear the revocation. The agent's existing cert remains valid
//	    as far as the CA chain is concerned, so reconnection resumes
//	    immediately; no re-bootstrap is required.
//
//	phpanelctl rotate-encryption-key --old-key <hex64> --new-key <hex64>
//	    Re-encrypt every column protected by ENCRYPTION_KEY (PKI
//	    private keys, provider credentials, alert-channel configs,
//	    app credentials) under a fresh key. Single serializable
//	    transaction. The panel binary MUST be stopped first —
//	    concurrent panel writes during rotation will be left
//	    encrypted with the old key and become unreadable after
//	    cutover. See docs/secret-rotation.md for the full runbook.
//
//	phpanelctl migrate-webmail-tenant --tenant <account-id> [--email-account <email-account-id>|--all-active] [--apply]
//	    Dry-run or apply the panel-to-agent webmail data migrator for
//	    placed tenant mailboxes.
//
//	phpanelctl backup-panel-db
//	    Dump the panel's own Postgres database (DATABASE_URL) and store
//	    the dump in the restic repository (RESTIC_REPOSITORY) under the
//	    scope=panel-node tag. The per-tenant backup system does not cover
//	    the panel's control-plane database; this command does. Safe to
//	    run on a live panel.
//
//	phpanelctl list-panel-db-backups
//	    List the panel-db snapshots in the restic repository so an
//	    operator can pick one to restore.
//
//	phpanelctl restore-panel-db --snapshot <id> [--yes]
//	    Restore the panel database from a snapshot. pg_restore --clean
//	    drops and reloads every object, so the panel binary MUST be
//	    stopped first; the command prompts for confirmation unless --yes
//	    is given. See docs/panel-db-backup.md for the full runbook.
//
//	phpanelctl verify-panel-db-backup
//	    Prove the latest panel-db backup is restorable: restic check for
//	    repository integrity, then restore the newest snapshot into a
//	    throwaway database that is dropped afterwards. Never touches the
//	    live panel database, so it is safe to run on a schedule.
//
// All commands read DATABASE_URL and ENCRYPTION_KEY from the
// environment, matching the main panel binary.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	neturl "net/url"
	"os"
	"os/signal"
	pathpkg "path"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	agentv1 "github.com/pidginhost/ph-panel-agent/gen/proto/agent/v1"
	"github.com/pidginhost/ph-panel/core/internal/bootstrap"
	"github.com/pidginhost/ph-panel/core/internal/ca"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/cpanel"
	"github.com/pidginhost/ph-panel/core/internal/crypto"
	"github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
	"github.com/pidginhost/ph-panel/core/internal/service"
	"github.com/pidginhost/ph-panel/pkg/agentclient"
)

// tokenTTL is the operator-facing default. 15 minutes is long enough for
// a distracted admin to paste the token and start the agent, short
// enough that a leaked token has minimal window to be replayed.
const tokenTTL = 15 * time.Minute

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	if err := dispatch(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(exitCodeForError(err))
	}
}

func exitCodeForError(err error) int {
	if err == nil {
		return 0
	}
	var withExitCode interface {
		ExitCode() int
	}
	if errors.As(err, &withExitCode) {
		if code := withExitCode.ExitCode(); code > 0 {
			return code
		}
	}
	return 1
}

func dispatch(cmd string, args []string) error {
	switch cmd {
	case "service-client":
		return runServiceClient(args)
	case "info":
		return runInfo(args)
	case "issue-token":
		return runIssueToken(args)
	case "create-owner":
		return runCreateOwner(args)
	case "bootstrap":
		return runBootstrap(args)
	case "verify-agent-mtls":
		return runVerifyAgentMTLS(args)
	case "verify-control-plane":
		return runVerifyControlPlane(args)
	case "tenant-lifecycle-smoke":
		return runTenantLifecycleSmoke(args)
	case "file-app-smoke":
		return runFileAppSmoke(args)
	case "web-runtime-smoke":
		return runWebRuntimeSmoke(args)
	case "database-app-smoke":
		return runDatabaseAppSmoke(args)
	case "runtime-switch-smoke":
		return runRuntimeSwitchSmoke(args)
	case "runtime-catalog-smoke":
		return runRuntimeCatalogSmoke(args)
	case "domain-dns-ssl-smoke":
		return runDomainDNSSSLSmoke(args)
	case "custom-ssl-fixture":
		return runCustomSSLFixture(args)
	case "mail-smoke-fixture":
		return runMailSmokeFixture(args)
	case "dns-record-lifecycle-smoke":
		return runDNSRecordLifecycleSmoke(args)
	case "dns-zone-lifecycle-smoke":
		return runDNSZoneLifecycleSmoke(args)
	case "revoke":
		return runRevoke(args)
	case "unrevoke":
		return runUnrevoke(args)
	case "rotate-encryption-key":
		return runRotateEncryptionKey(args)
	case "migrate-webmail-tenant":
		return runMigrateWebmailTenant(args)
	case "audit-webmail-migration":
		return runAuditWebmailMigration(args)
	case "migrate-account":
		return runMigrateAccount(args)
	case "backup-panel-db":
		return runBackupPanelDB(args)
	case "restore-panel-db":
		return runRestorePanelDB(args)
	case "list-panel-db-backups":
		return runListPanelDBBackups(args)
	case "verify-panel-db-backup":
		return runVerifyPanelDB(args)
	case "import-cpanel":
		return runImportCpanel(args)
	case "-h", "--help", "help":
		usage()
		return nil
	default:
		usage()
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `phpanelctl — PH Panel operator CLI

Usage:
  phpanelctl info
  phpanelctl issue-token <node-id>
  phpanelctl create-owner --email <email> (--password-stdin | --password <pw>) [--username admin] [--force]
  phpanelctl bootstrap <node-id> --token <plaintext>
  phpanelctl service-client create --name NAME --plan UUID (--owner UUID --node UUID | --reseller UUID)
  phpanelctl service-client list|issue|pause|resume|revoke [options]
  phpanelctl verify-agent-mtls <node-id>
  phpanelctl verify-control-plane --node-id <node-id> [--heartbeat-window 5m] [--require-event cert_renewed]
  phpanelctl tenant-lifecycle-smoke --node-id <node-id> [--owner-id <user-id>] [--plan-id <plan-id>] [--keep] [--yes]
  phpanelctl file-app-smoke --account-id <account-id> [--path <basename>]
  phpanelctl web-runtime-smoke --account-id <account-id> --url <base-url> [--host-header <domain>]
  phpanelctl database-app-smoke --account-id <account-id> [--engine mariadb] [--name-prefix phsmoke]
  phpanelctl runtime-switch-smoke --account-id <account-id> --runtime <name> --version <version>
  phpanelctl runtime-catalog-smoke --node-id <node-id> [--name phsmoke-*] [--label phsmoke-*]
  phpanelctl domain-dns-ssl-smoke --domain-id <domain-id> --dns-node-id <node-id> [--require-dns=true] [--require-ssl=true] [--require-renewal-event=false]
  phpanelctl custom-ssl-fixture --domain-id <domain-id>
  phpanelctl mail-smoke-fixture --domain-id <domain-id> [--local-part __smoketest] [--password <password>] [--env-file <path>]
  phpanelctl dns-record-lifecycle-smoke --domain-id <domain-id> --dns-node-id <node-id> [--require-zone-health=true]
  phpanelctl dns-zone-lifecycle-smoke --dns-node-id <node-id> [--zone phpanel-smoke-*.test]
  phpanelctl revoke <node-id>
  phpanelctl unrevoke <node-id>
  phpanelctl rotate-encryption-key --old-key <hex64> --new-key <hex64>
  phpanelctl migrate-webmail-tenant --tenant <account-id> [--email-account <email-account-id>|--all-active] [--apply]
  phpanelctl audit-webmail-migration [--json]
  phpanelctl migrate-account <account-id> --to-node <node-id> [--yes]
  phpanelctl backup-panel-db
  phpanelctl list-panel-db-backups
  phpanelctl restore-panel-db --snapshot <id> [--yes]
  phpanelctl verify-panel-db-backup
  phpanelctl import-cpanel --archive <cpmove-USER.tar.gz> [--json]
  phpanelctl import-cpanel --archive <cpmove-USER.tar.gz> [--apply --reseller-id <uuid>] [--transfer-data] [--node-id <uuid>] [--plan-id <uuid>] [--json]

Environment:
  DATABASE_URL            Postgres connection string
  ENCRYPTION_KEY          32-byte hex key protecting PKI private keys
  RESTIC_REPOSITORY       restic repo for panel-db backups (s3:..., sftp:..., /path)
  RESTIC_PASSWORD         restic repo passphrase (or RESTIC_PASSWORD_FILE)
  AWS_ACCESS_KEY_ID       S3 credentials when RESTIC_REPOSITORY is an s3: repo
  AWS_SECRET_ACCESS_KEY
  AWS_DEFAULT_REGION
  AWS_S3_ENDPOINT
  PANEL_BACKUP_STAGE_DIR  staging dir for the dump (default /var/lib/phpanel/panel-backup-stage)`)
}

// cliDeps bundles the collaborators all three commands need so each
// command stays short and focused on its own logic.
type cliDeps struct {
	cfg     *config.Config
	keyring *crypto.Keyring
	ca      *ca.Manager
	db      *sql.DB
}

func openDeps(ctx context.Context) (*cliDeps, error) {
	cfg := config.Load()
	if cfg.EncryptionKey == "" {
		return nil, fmt.Errorf("ENCRYPTION_KEY is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	keyring, err := cfg.EncryptionKeyring()
	if err != nil {
		return nil, fmt.Errorf("build encryption keyring: %w", err)
	}
	database, err := db.Connect(cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect database: %w", err)
	}
	pkiRepo := repo.NewPKIRepo(database, keyring)
	caMgr, err := ca.LoadOrGenerate(ctx, pkiRepo)
	if err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("load CA: %w", err)
	}
	return &cliDeps{cfg: cfg, keyring: keyring, ca: caMgr, db: database}, nil
}

func runInfo(args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("info takes no arguments")
	}
	ctx := context.Background()
	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	cert := deps.ca.Cert()
	fmt.Printf("CA fingerprint : %s\n", deps.ca.Fingerprint())
	fmt.Printf("CA not-after   : %s\n", cert.NotAfter.Format(time.RFC3339))
	fmt.Printf("CA subject     : %s\n", cert.Subject.CommonName)
	return nil
}

func runIssueToken(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("issue-token requires exactly one argument: <node-id>")
	}
	nodeID, err := uuid.Parse(args[0])
	if err != nil {
		return fmt.Errorf("parse node-id: %w", err)
	}

	ctx := context.Background()
	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	tokenRepo := repo.NewBootstrapTokenRepo(deps.db)
	svc := bootstrap.NewTokenService(tokenRepo, deps.ca)

	token, fingerprint, err := svc.Issue(ctx, nodeID, tokenTTL)
	if err != nil {
		return fmt.Errorf("issue token: %w", err)
	}
	fmt.Printf(`Bootstrap token issued for node %s (expires in %s).

Paste these two values into the agent's config (usually /etc/phpanel/agent.yaml):

bootstrap:
  token: %q
  core_ca_fingerprint: %q

Then start the agent and run:
  phpanelctl bootstrap %s --token %s
`, nodeID, tokenTTL, token, fingerprint, nodeID, token)
	return nil
}

func runBootstrap(args []string) error {
	nodeArg, token, err := parseBootstrapArgs(args)
	if err != nil {
		return err
	}
	if nodeArg == "" {
		return fmt.Errorf("bootstrap requires exactly one positional argument: <node-id>")
	}
	if token == "" {
		return fmt.Errorf("--token is required")
	}
	nodeID, err := uuid.Parse(nodeArg)
	if err != nil {
		return fmt.Errorf("parse node-id: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	nodes := repo.NewNodeRepo(deps.db)
	tokens := repo.NewBootstrapTokenRepo(deps.db)
	b := bootstrap.NewBootstrapper(nodes, tokens, deps.ca, nil)

	if err := b.Bootstrap(ctx, nodeID, token); err != nil {
		return err
	}
	slog.Info("bootstrap complete", "node_id", nodeID) // #nosec G706 -- slog structured fields escape values; node_id is an operator-supplied flag
	return nil
}

func parseBootstrapArgs(args []string) (nodeID string, token string, err error) {
	var positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--token":
			if i+1 >= len(args) {
				return "", "", fmt.Errorf("--token requires a value")
			}
			i++
			token = args[i]
		case strings.HasPrefix(arg, "--token="):
			token = strings.TrimPrefix(arg, "--token=")
		case strings.HasPrefix(arg, "-"):
			return "", "", fmt.Errorf("unknown bootstrap flag %q", arg)
		default:
			positional = append(positional, arg)
		}
	}
	if len(positional) != 1 {
		return "", "", fmt.Errorf("bootstrap requires exactly one positional argument: <node-id>")
	}
	return positional[0], token, nil
}

func runVerifyAgentMTLS(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("verify-agent-mtls requires exactly one argument: <node-id>")
	}
	nodeID, err := uuid.Parse(args[0])
	if err != nil {
		return fmt.Errorf("parse node-id: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	node, err := repo.NewNodeRepo(deps.db).FindByID(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("lookup node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("node %s has no agent_url", nodeID)
	}
	if node.BootstrappedAt == nil {
		return fmt.Errorf("node %s is not bootstrapped", nodeID)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	client, err := agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(node.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	resp, err := client.ListResources(ctx)
	if err != nil {
		return fmt.Errorf("mTLS ListResources: %w", err)
	}
	fmt.Printf("Node %s mTLS verified via ListResources (%d resources)\n", nodeID, len(resp.GetResources()))
	return nil
}

func runVerifyControlPlane(args []string) error {
	fs := flag.NewFlagSet("verify-control-plane", flag.ContinueOnError)
	nodeFlag := fs.String("node-id", "", "bootstrapped node UUID")
	heartbeatWindow := fs.Duration("heartbeat-window", 5*time.Minute, "maximum accepted heartbeat age")
	requiredEvent := fs.String("require-event", "cert_renewed", "node event type required since --event-since; mailbox_usage checks row activity only; use 'none' to skip")
	eventSince := fs.Duration("event-since", 24*time.Hour, "lookback window for --require-event")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *nodeFlag == "" {
		return fmt.Errorf("--node-id <node-id> is required")
	}
	nodeID, err := uuid.Parse(*nodeFlag)
	if err != nil {
		return fmt.Errorf("parse node-id: %w", err)
	}
	if *heartbeatWindow <= 0 {
		return fmt.Errorf("--heartbeat-window must be positive")
	}

	eventType := strings.TrimSpace(*requiredEvent)
	requiresEvent := eventType != "" && !strings.EqualFold(eventType, "none")
	if requiresEvent && *eventSince <= 0 {
		return fmt.Errorf("--event-since must be positive")
	}
	now := time.Now()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	nodes := repo.NewNodeRepo(deps.db)
	node, err := nodes.FindByID(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("lookup node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", nodeID)
	}
	if node.BootstrappedAt == nil {
		return fmt.Errorf("node %s is not bootstrapped", nodeID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("node %s has no agent_url", nodeID)
	}
	if node.AgentCertFP == nil || *node.AgentCertFP == "" || node.AgentCertNotAfter == nil || node.AgentCertIssuedAt == nil {
		return fmt.Errorf("node %s is missing persisted agent certificate metadata", nodeID)
	}
	if !node.AgentCertNotAfter.After(now) {
		return fmt.Errorf("node %s agent certificate is expired at %s", nodeID, node.AgentCertNotAfter.Format(time.RFC3339))
	}

	health, err := repo.NewNodeHealthRepo(deps.db).Get(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("lookup node health: %w", err)
	}
	if health == nil {
		return fmt.Errorf("node %s has no heartbeat row", nodeID)
	}
	if health.IsStale(now, *heartbeatWindow) {
		return fmt.Errorf("node %s heartbeat is stale: received_at=%s window=%s", nodeID, health.ReceivedAt.Format(time.RFC3339), heartbeatWindow.String())
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	client, err := agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(node.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	resources, err := client.ListResources(ctx)
	if err != nil {
		return fmt.Errorf("mTLS ListResources: %w", err)
	}

	if requiresEvent && eventType == "mailbox_usage" {
		// mailbox_usage leaves no event receipt. Row activity is a weaker
		// signal because mailbox creation and unrelated edits also count.
		since := now.Add(-*eventSince)
		count, err := repo.NewEmailAccountRepo(deps.db).CountUpdatedOnNode(ctx, nodeID, since)
		if err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("node %s has no live mailbox row updated within %s", nodeID, eventSince.String())
		}
		fmt.Printf("mailbox_usage: %d live mailbox row(s) updated within %s (activity only; report delivery is not proven)\n", count, eventSince.String())
	} else if requiresEvent {
		since := now.Add(-*eventSince)
		count, err := repo.NewNodeEventRepo(deps.db).CountByType(ctx, nodeID, eventType, since)
		if err != nil {
			return err
		}
		if count == 0 {
			return fmt.Errorf("node %s has no %q event received within %s", nodeID, eventType, eventSince.String())
		}
		fmt.Printf("event: %s seen within %s (%d row(s))\n", eventType, eventSince.String(), count)
	} else {
		fmt.Println("event: skipped")
	}

	fmt.Printf("heartbeat: received_at=%s agent_version=%s\n", health.ReceivedAt.Format(time.RFC3339), health.AgentVersion)
	fmt.Printf("certificate: fingerprint=%s not_after=%s issued_at=%s\n",
		*node.AgentCertFP,
		node.AgentCertNotAfter.Format(time.RFC3339),
		node.AgentCertIssuedAt.Format(time.RFC3339),
	)
	fmt.Printf("mTLS: ListResources returned %d resources\n", len(resources.GetResources()))
	fmt.Println("control-plane verification complete")
	return nil
}

func runFileAppSmoke(args []string) error {
	fs := flag.NewFlagSet("file-app-smoke", flag.ContinueOnError)
	accountFlag := fs.String("account-id", "", "placed tenant account UUID")
	smokePath := fs.String("path", ".phpanel-file-smoke-"+uuid.NewString()+".txt", "relative basename for the disposable smoke file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *accountFlag == "" {
		return fmt.Errorf("--account-id <account-id> is required")
	}
	accountID, err := uuid.Parse(*accountFlag)
	if err != nil {
		return fmt.Errorf("parse account-id: %w", err)
	}
	if err := validateFileSmokePath(*smokePath); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	account, err := repo.NewAccountRepo(deps.db).FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("account %s not found", accountID)
	}
	if account.Status != models.StatusActive {
		return fmt.Errorf("account %s is not active: %s", accountID, account.Status)
	}
	if account.NodeID == nil {
		return fmt.Errorf("account %s is not placed on a node", accountID)
	}

	node, err := repo.NewNodeRepo(deps.db).FindByID(ctx, *account.NodeID)
	if err != nil {
		return fmt.Errorf("lookup node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", account.NodeID.String())
	}
	if node.BootstrappedAt == nil {
		return fmt.Errorf("node %s is not bootstrapped", node.ID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("node %s has no agent_url", node.ID)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	client, err := agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(node.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	files := client.Files()
	tenantID := accountID.String()
	content := []byte(fmt.Sprintf("phpanel file app smoke\naccount=%s\nnonce=%s\n", tenantID, uuid.NewString()))
	archivePath := strings.TrimSuffix(*smokePath, pathpkg.Ext(*smokePath)) + ".zip"
	extractDir := strings.TrimSuffix(*smokePath, pathpkg.Ext(*smokePath)) + "-extract"

	if err := writeAgentSmokeFile(ctx, files, tenantID, *smokePath, content); err != nil {
		return fmt.Errorf("write smoke file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cleanupCancel()
			for _, path := range []string{extractDir, archivePath, *smokePath} {
				_, _ = files.Delete(cleanupCtx, &agentv1.DeleteRequest{TenantId: tenantID, Path: path})
			}
		}
	}()
	fmt.Printf("write: %s (%d bytes)\n", *smokePath, len(content))

	stat, err := files.Stat(ctx, &agentv1.StatRequest{TenantId: tenantID, Path: *smokePath})
	if err != nil {
		return fmt.Errorf("stat smoke file: %w", err)
	}
	if stat.GetEntry() == nil || stat.GetEntry().GetSize() != int64(len(content)) {
		return fmt.Errorf("stat smoke file: expected %d bytes, got %d", len(content), stat.GetEntry().GetSize())
	}
	fmt.Printf("stat: %s size=%d\n", stat.GetEntry().GetName(), stat.GetEntry().GetSize())

	browse, err := files.Browse(ctx, &agentv1.BrowseRequest{TenantId: tenantID, Path: "", Limit: 500})
	if err != nil {
		return fmt.Errorf("browse tenant root: %w", err)
	}
	fmt.Printf("browse: root returned %d entries\n", len(browse.GetEntries()))

	got, err := readAgentSmokeFile(ctx, files, tenantID, *smokePath)
	if err != nil {
		return fmt.Errorf("read smoke file: %w", err)
	}
	if !bytes.Equal(got, content) {
		return fmt.Errorf("read smoke file: content mismatch")
	}
	fmt.Printf("read: %d bytes verified\n", len(got))

	search, err := files.Search(ctx, &agentv1.SearchRequest{TenantId: tenantID, Path: "", Pattern: *smokePath, MaxResults: 20})
	if err != nil {
		return fmt.Errorf("search smoke file: %w", err)
	}
	if !fileEntriesContainPath(search.GetEntries(), *smokePath) {
		return fmt.Errorf("search smoke file: %q not found", *smokePath)
	}
	fmt.Printf("search: found %s\n", *smokePath)

	if _, err := files.Stat(ctx, &agentv1.StatRequest{TenantId: tenantID, Path: "../etc/passwd"}); err == nil {
		return fmt.Errorf("path confinement: parent traversal stat unexpectedly succeeded")
	}
	fmt.Println("confine: parent traversal rejected")

	archive, err := files.CreateArchive(ctx, &agentv1.CreateArchiveRequest{
		TenantId:    tenantID,
		Paths:       []string{*smokePath},
		Destination: archivePath,
		Format:      "zip",
	})
	if err != nil {
		return fmt.Errorf("create archive: %w", err)
	}
	if !archive.GetSuccess() {
		return fmt.Errorf("create archive: agent returned success=false")
	}
	fmt.Printf("archive: created %s\n", archivePath)

	extract, err := files.ExtractArchive(ctx, &agentv1.ExtractArchiveRequest{
		TenantId:    tenantID,
		ArchivePath: archivePath,
		Destination: extractDir,
	})
	if err != nil {
		return fmt.Errorf("extract archive: %w", err)
	}
	if !extract.GetSuccess() {
		return fmt.Errorf("extract archive: agent returned success=false")
	}
	extractedPath := pathpkg.Join(extractDir, *smokePath)
	extracted, err := readAgentSmokeFile(ctx, files, tenantID, extractedPath)
	if err != nil {
		return fmt.Errorf("read extracted smoke file: %w", err)
	}
	if !bytes.Equal(extracted, content) {
		return fmt.Errorf("read extracted smoke file: content mismatch")
	}
	fmt.Printf("extract: verified %s\n", extractedPath)

	if del, err := files.Delete(ctx, &agentv1.DeleteRequest{TenantId: tenantID, Path: extractDir}); err != nil {
		return fmt.Errorf("delete extracted smoke dir: %w", err)
	} else if !del.GetSuccess() {
		return fmt.Errorf("delete extracted smoke dir: agent returned success=false")
	}
	if del, err := files.Delete(ctx, &agentv1.DeleteRequest{TenantId: tenantID, Path: archivePath}); err != nil {
		return fmt.Errorf("delete archive smoke file: %w", err)
	} else if !del.GetSuccess() {
		return fmt.Errorf("delete archive smoke file: agent returned success=false")
	}

	del, err := files.Delete(ctx, &agentv1.DeleteRequest{TenantId: tenantID, Path: *smokePath})
	if err != nil {
		return fmt.Errorf("delete smoke file: %w", err)
	}
	if !del.GetSuccess() {
		return fmt.Errorf("delete smoke file: agent returned success=false")
	}
	cleanup = false
	fmt.Printf("delete: removed %s\n", *smokePath)
	fmt.Println("file app smoke complete")
	return nil
}

func validateFileSmokePath(p string) error {
	if p == "" {
		return fmt.Errorf("--path must not be empty")
	}
	if p == "." || p == ".." || strings.Contains(p, "/") || strings.Contains(p, `\`) || pathpkg.Base(p) != p {
		return fmt.Errorf("--path must be a relative basename")
	}
	return nil
}

func writeAgentSmokeFile(ctx context.Context, files agentv1.FileServiceClient, tenantID, path string, content []byte) error {
	stream, err := files.Write(ctx)
	if err != nil {
		return err
	}
	if err := stream.Send(&agentv1.FileChunk{TenantId: tenantID, Path: path, Data: content, Eof: true}); err != nil {
		return err
	}
	resp, err := stream.CloseAndRecv()
	if err != nil {
		return err
	}
	if !resp.GetSuccess() {
		return fmt.Errorf("agent returned success=false: %s", resp.GetMessage())
	}
	return nil
}

func readAgentSmokeFile(ctx context.Context, files agentv1.FileServiceClient, tenantID, path string) ([]byte, error) {
	stream, err := files.Read(ctx, &agentv1.FileReadRequest{TenantId: tenantID, Path: path})
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return out.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
		if _, err := out.Write(chunk.GetData()); err != nil {
			return nil, err
		}
		if chunk.GetEof() {
			return out.Bytes(), nil
		}
	}
}

func fileEntriesContainPath(entries []*agentv1.FileEntry, filePath string) bool {
	name := pathpkg.Base(filePath)
	for _, entry := range entries {
		if entry.GetPath() == filePath || entry.GetName() == name {
			return true
		}
	}
	return false
}

func runWebRuntimeSmoke(args []string) error {
	fs := flag.NewFlagSet("web-runtime-smoke", flag.ContinueOnError)
	accountFlag := fs.String("account-id", "", "placed tenant account UUID")
	baseURLFlag := fs.String("url", "", "base URL for the tenant vhost, for example http://127.0.0.1")
	hostHeaderFlag := fs.String("host-header", "", "optional Host header; defaults to the account main domain")
	smokePath := fs.String("path", "phpanel-web-runtime-"+uuid.NewString()+".php", "relative PHP basename for the disposable web probe")
	insecureTLS := fs.Bool("insecure-skip-verify", false, "skip HTTPS certificate verification for local vhost probes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *accountFlag == "" {
		return fmt.Errorf("--account-id <account-id> is required")
	}
	accountID, err := uuid.Parse(*accountFlag)
	if err != nil {
		return fmt.Errorf("parse account-id: %w", err)
	}
	baseURL, err := validateWebRuntimeBaseURL(*baseURLFlag)
	if err != nil {
		return err
	}
	if err := validateFileSmokePath(*smokePath); err != nil {
		return err
	}
	if pathpkg.Ext(*smokePath) != ".php" {
		return fmt.Errorf("--path must use a .php basename")
	}
	// Tenant vhosts deny every dotfile, so a dot-prefixed probe can only
	// ever answer 403.
	if strings.HasPrefix(*smokePath, ".") {
		return fmt.Errorf("--path must not start with a dot: tenant vhosts deny dotfiles")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	account, err := repo.NewAccountRepo(deps.db).FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("account %s not found", accountID)
	}
	if account.Status != models.StatusActive {
		return fmt.Errorf("account %s is not active: %s", accountID, account.Status)
	}
	if account.NodeID == nil {
		return fmt.Errorf("account %s is not placed on a node", accountID)
	}

	domain, err := selectWebRuntimeSmokeDomain(ctx, repo.NewDomainRepo(deps.db), account)
	if err != nil {
		return err
	}
	hostHeader := strings.TrimSpace(*hostHeaderFlag)
	if hostHeader == "" {
		hostHeader = domain.Name
	}
	agentPath, err := webRuntimeSmokeAgentPath(account.HomeDir, domain.DocumentRoot, *smokePath)
	if err != nil {
		return err
	}

	node, err := repo.NewNodeRepo(deps.db).FindByID(ctx, *account.NodeID)
	if err != nil {
		return fmt.Errorf("lookup node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", account.NodeID.String())
	}
	if node.BootstrappedAt == nil {
		return fmt.Errorf("node %s is not bootstrapped", node.ID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("node %s has no agent_url", node.ID)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	client, err := agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(node.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	files := client.Files()
	tenantID := accountID.String()
	nonce := uuid.NewString()
	content := []byte(fmt.Sprintf(`<?php
header('Content-Type: text/plain');
echo "phpanel-web-runtime\n";
echo "nonce=%s\n";
echo "php-version=".PHP_VERSION."\n";
`, nonce))
	if err := writeAgentSmokeFile(ctx, files, tenantID, agentPath, content); err != nil {
		return fmt.Errorf("write PHP probe: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cleanupCancel()
			_, _ = files.Delete(cleanupCtx, &agentv1.DeleteRequest{TenantId: tenantID, Path: agentPath})
		}
	}()
	fmt.Printf("write: %s (%d bytes)\n", agentPath, len(content))

	probeURL := webRuntimeProbeURL(baseURL, *smokePath)
	body, err := fetchWebRuntimeProbe(ctx, probeURL, hostHeader, *insecureTLS)
	if err != nil {
		return err
	}
	if !strings.Contains(body, "phpanel-web-runtime") || !strings.Contains(body, "nonce="+nonce) || !strings.Contains(body, "php-version=") {
		return fmt.Errorf("web runtime probe did not execute PHP; response=%q", truncateForError(body, 512))
	}
	if strings.Contains(body, "<?php") {
		return fmt.Errorf("web runtime probe was served as source, not executed")
	}
	fmt.Printf("http: %s host=%s executed PHP probe\n", probeURL, hostHeader)

	del, err := files.Delete(ctx, &agentv1.DeleteRequest{TenantId: tenantID, Path: agentPath})
	if err != nil {
		return fmt.Errorf("delete PHP probe: %w", err)
	}
	if !del.GetSuccess() {
		return fmt.Errorf("delete PHP probe: agent returned success=false")
	}
	cleanup = false
	fmt.Println("web runtime smoke complete")
	return nil
}

func validateWebRuntimeBaseURL(raw string) (*neturl.URL, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("--url <base-url> is required")
	}
	parsed, err := neturl.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("--url must be an absolute http or https URL")
	}
	switch parsed.Scheme {
	case "http", "https":
		return parsed, nil
	default:
		return nil, fmt.Errorf("--url must use http or https")
	}
}

func selectWebRuntimeSmokeDomain(ctx context.Context, domains *repo.DomainRepo, account *models.Account) (*models.Domain, error) {
	list, err := domains.ListByAccount(ctx, account.ID)
	if err != nil {
		return nil, fmt.Errorf("lookup account domains: %w", err)
	}
	for _, domain := range list {
		if domain.Status == models.DomainStatusActive && domain.Name == account.MainDomain {
			return &domain, nil
		}
	}
	for _, domain := range list {
		if domain.Status == models.DomainStatusActive && domain.Type == models.DomainTypeMain {
			return &domain, nil
		}
	}
	for _, domain := range list {
		if domain.Status == models.DomainStatusActive {
			return &domain, nil
		}
	}
	return nil, fmt.Errorf("account %s has no active domain for web runtime smoke", account.ID)
}

func webRuntimeSmokeAgentPath(accountHome, documentRoot, basename string) (string, error) {
	root := strings.TrimSpace(documentRoot)
	if root == "" {
		root = "public_html"
	}
	root = pathpkg.Clean(root)
	if pathpkg.IsAbs(root) {
		home := pathpkg.Clean(accountHome)
		switch {
		case home != "" && root == home:
			root = "."
		case home != "" && strings.HasPrefix(root, home+"/"):
			root = strings.TrimPrefix(root, home+"/")
		default:
			return "", fmt.Errorf("domain document_root %q is not under account home", documentRoot)
		}
	}
	if root == "." {
		return basename, nil
	}
	if root == ".." || strings.HasPrefix(root, "../") || strings.Contains(root, "/../") {
		return "", fmt.Errorf("domain document_root %q is not tenant-relative", documentRoot)
	}
	return pathpkg.Join(root, basename), nil
}

func webRuntimeProbeURL(base *neturl.URL, basename string) string {
	probe := *base
	basePath := strings.TrimRight(probe.EscapedPath(), "/")
	probe.Path = basePath + "/" + neturl.PathEscape(basename)
	probe.RawQuery = ""
	probe.Fragment = ""
	return probe.String()
}

func fetchWebRuntimeProbe(ctx context.Context, probeURL, hostHeader string, insecureTLS bool) (string, error) {
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if insecureTLS {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} // #nosec G402 -- explicit operator smoke flag for local vhost probes
		client.Transport = transport
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return "", fmt.Errorf("build web runtime request: %w", err)
	}
	if hostHeader != "" {
		req.Host = hostHeader
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch web runtime probe: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", fmt.Errorf("read web runtime response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("web runtime probe returned %s: %s", resp.Status, truncateForError(string(body), 512))
	}
	return string(body), nil
}

func truncateForError(value string, max int) string {
	if len(value) <= max {
		return value
	}
	return value[:max] + "..."
}

func runDatabaseAppSmoke(args []string) error {
	fs := flag.NewFlagSet("database-app-smoke", flag.ContinueOnError)
	accountFlag := fs.String("account-id", "", "placed tenant account UUID")
	engineFlag := fs.String("engine", "mariadb", "database engine: mariadb, mysql, or postgresql")
	namePrefix := fs.String("name-prefix", "phsmoke", "identifier-safe prefix for disposable database/user names")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *accountFlag == "" {
		return fmt.Errorf("--account-id <account-id> is required")
	}
	accountID, err := uuid.Parse(*accountFlag)
	if err != nil {
		return fmt.Errorf("parse account-id: %w", err)
	}
	engine, err := validateDatabaseSmokeEngine(*engineFlag)
	if err != nil {
		return err
	}
	if err := validateDatabaseSmokeNamePrefix(*namePrefix); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	account, err := repo.NewAccountRepo(deps.db).FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("account %s not found", accountID)
	}
	if account.Status != models.StatusActive {
		return fmt.Errorf("account %s is not active: %s", accountID, account.Status)
	}
	if account.NodeID == nil {
		return fmt.Errorf("account %s is not placed on a node", accountID)
	}

	node, err := repo.NewNodeRepo(deps.db).FindByID(ctx, *account.NodeID)
	if err != nil {
		return fmt.Errorf("lookup node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", account.NodeID.String())
	}
	if node.BootstrappedAt == nil {
		return fmt.Errorf("node %s is not bootstrapped", node.ID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("node %s has no agent_url", node.ID)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	client, err := agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(node.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	events := service.NewEventDispatcher()
	applyPusher := service.NewApplyChangePusher(deps.db, nil, tlsCfg)
	hooks := service.NewAgentPushHooks(applyPusher, deps.db, deps.keyring, nil)
	hooks.WithSpawn(service.InlineSpawn(nil))
	service.RegisterAgentPushHooks(events, hooks)

	suffix := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	dbName := *namePrefix + suffix
	dbRow := &models.Database{
		AccountID: accountID,
		Name:      dbName,
		Engine:    engine,
		Username:  dbName,
	}
	password := uuid.NewString() + "Aa1!"
	databases := repo.NewDatabaseRepo(deps.db)
	if err := databases.Create(ctx, dbRow); err != nil {
		return fmt.Errorf("create smoke database row: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cleanupCancel()
			_ = databases.Delete(cleanupCtx, dbRow.ID)
			events.Emit(cleanupCtx, service.Event{Type: service.EventDatabaseDeleted, AccountID: accountID, Database: dbRow})
		}
	}()

	events.Emit(ctx, service.Event{
		Type:             service.EventDatabaseCreated,
		AccountID:        accountID,
		Database:         dbRow,
		DatabasePassword: password,
	})
	fmt.Printf("create: database %s (%s)\n", dbName, engine)

	dbClient := client.Databases()
	list, err := dbClient.ListAccessibleDatabases(ctx, &agentv1.ListAccessibleDatabasesRequest{TenantId: accountID.String()})
	if err != nil {
		return fmt.Errorf("list accessible databases: %w", err)
	}
	if !accessibleDatabaseExists(list.GetDatabases(), dbName) {
		return fmt.Errorf("database %s not returned by ListAccessibleDatabases", dbName)
	}
	fmt.Printf("list: database %s visible to db-manager\n", dbName)

	const tableName = "phpanel_smoke"
	if _, err := dbClient.ExecuteSQL(ctx, &agentv1.ExecuteSQLRequest{TenantId: accountID.String(), Database: dbName, Sql: "DROP TABLE IF EXISTS " + tableName}); err != nil {
		return fmt.Errorf("drop stale smoke table: %w", err)
	}
	if _, err := dbClient.ExecuteSQL(ctx, &agentv1.ExecuteSQLRequest{TenantId: accountID.String(), Database: dbName, Sql: "CREATE TABLE " + tableName + " (id INTEGER PRIMARY KEY, note VARCHAR(64))"}); err != nil {
		return fmt.Errorf("create smoke table: %w", err)
	}
	fmt.Printf("execute: created table %s\n", tableName)
	if _, err := dbClient.ExecuteSQL(ctx, &agentv1.ExecuteSQLRequest{TenantId: accountID.String(), Database: dbName, Sql: "INSERT INTO " + tableName + " (id, note) VALUES (1, 'ok')"}); err != nil {
		return fmt.Errorf("insert smoke row: %w", err)
	}

	selected, err := dbClient.ExecuteSQL(ctx, &agentv1.ExecuteSQLRequest{TenantId: accountID.String(), Database: dbName, Sql: "SELECT note FROM " + tableName + " WHERE id = 1"})
	if err != nil {
		return fmt.Errorf("select smoke row: %w", err)
	}
	if !sqlResponseContainsValue(selected, "ok") {
		return fmt.Errorf("select smoke row: expected value %q", "ok")
	}
	fmt.Println("execute: selected inserted row")

	tables, err := dbClient.ListTables(ctx, &agentv1.ListTablesRequest{TenantId: accountID.String(), Database: dbName})
	if err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	if !databaseTableExists(tables.GetTables(), tableName) {
		return fmt.Errorf("list tables: %s not found", tableName)
	}
	fmt.Printf("tables: found %s\n", tableName)

	columns, err := dbClient.ListColumns(ctx, &agentv1.ListColumnsRequest{TenantId: accountID.String(), Database: dbName, Table: tableName})
	if err != nil {
		return fmt.Errorf("list columns: %w", err)
	}
	if !databaseColumnExists(columns.GetColumns(), "id") || !databaseColumnExists(columns.GetColumns(), "note") {
		return fmt.Errorf("list columns: expected id and note columns")
	}
	fmt.Println("columns: id and note present")

	tableData, err := dbClient.GetTableData(ctx, &agentv1.GetTableDataRequest{
		TenantId: accountID.String(),
		Database: dbName,
		Table:    tableName,
		Limit:    10,
	})
	if err != nil {
		return fmt.Errorf("get table data: %w", err)
	}
	if !sqlResponseContainsValue(&agentv1.ExecuteSQLResponse{Rows: tableData.GetRows()}, "ok") {
		return fmt.Errorf("get table data: expected inserted row")
	}
	fmt.Println("table-data: inserted row visible")

	if _, err := dbClient.ExecuteSQL(ctx, &agentv1.ExecuteSQLRequest{TenantId: accountID.String(), Database: dbName, Sql: "DROP TABLE IF EXISTS " + tableName}); err != nil {
		return fmt.Errorf("drop smoke table: %w", err)
	}
	fmt.Printf("execute: dropped table %s\n", tableName)

	if err := databases.Delete(ctx, dbRow.ID); err != nil {
		return fmt.Errorf("delete smoke database row: %w", err)
	}
	events.Emit(ctx, service.Event{Type: service.EventDatabaseDeleted, AccountID: accountID, Database: dbRow})
	list, err = dbClient.ListAccessibleDatabases(ctx, &agentv1.ListAccessibleDatabasesRequest{TenantId: accountID.String()})
	if err != nil {
		return fmt.Errorf("list accessible databases after delete: %w", err)
	}
	if accessibleDatabaseExists(list.GetDatabases(), dbName) {
		return fmt.Errorf("database %s still visible after delete", dbName)
	}
	cleanup = false
	fmt.Printf("delete: database %s removed\n", dbName)
	fmt.Println("database app smoke complete")
	return nil
}

func validateDatabaseSmokeEngine(engine string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(engine))
	switch normalized {
	case "mariadb", "mysql", "postgresql":
		return normalized, nil
	default:
		return "", fmt.Errorf("--engine must be one of: mariadb, mysql, postgresql")
	}
}

func validateDatabaseSmokeNamePrefix(prefix string) error {
	if prefix == "" {
		return fmt.Errorf("--name-prefix must not be empty")
	}
	if len(prefix) > 20 {
		return fmt.Errorf("--name-prefix must be at most 20 characters")
	}
	for i, r := range prefix {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if i == 0 && !isLetter {
			return fmt.Errorf("--name-prefix must start with a letter")
		}
		if !isLetter && !isDigit && r != '_' {
			return fmt.Errorf("--name-prefix must contain only letters, digits, and underscore")
		}
	}
	return nil
}

func accessibleDatabaseExists(databases []*agentv1.AccessibleDatabase, name string) bool {
	for _, database := range databases {
		if database.GetName() == name {
			return true
		}
	}
	return false
}

func databaseTableExists(tables []*agentv1.DatabaseTable, name string) bool {
	for _, table := range tables {
		if table.GetName() == name {
			return true
		}
	}
	return false
}

func databaseColumnExists(columns []*agentv1.DatabaseColumn, name string) bool {
	for _, column := range columns {
		if column.GetName() == name {
			return true
		}
	}
	return false
}

func sqlResponseContainsValue(resp *agentv1.ExecuteSQLResponse, value string) bool {
	if resp == nil {
		return false
	}
	for _, row := range resp.GetRows() {
		for _, cell := range row.GetValues() {
			if !cell.GetIsNull() && cell.GetValue() == value {
				return true
			}
		}
	}
	return false
}

func runRuntimeSwitchSmoke(args []string) error {
	fs := flag.NewFlagSet("runtime-switch-smoke", flag.ContinueOnError)
	accountFlag := fs.String("account-id", "", "placed tenant account UUID")
	runtimeName := fs.String("runtime", "", "target runtime name")
	runtimeVersion := fs.String("version", "", "target runtime version")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *accountFlag == "" {
		return fmt.Errorf("--account-id <account-id> is required")
	}
	accountID, err := uuid.Parse(*accountFlag)
	if err != nil {
		return fmt.Errorf("parse account-id: %w", err)
	}
	*runtimeName = strings.TrimSpace(*runtimeName)
	*runtimeVersion = strings.TrimSpace(*runtimeVersion)
	if *runtimeName == "" {
		return fmt.Errorf("--runtime <name> is required")
	}
	if *runtimeVersion == "" {
		return fmt.Errorf("--version <version> is required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	return runRuntimeSwitchSmokeWithDeps(ctx, deps, accountID, *runtimeName, *runtimeVersion)
}

func runRuntimeSwitchSmokeWithDeps(ctx context.Context, deps *cliDeps, accountID uuid.UUID, runtimeName, runtimeVersion string) error {
	accounts := repo.NewAccountRepo(deps.db)
	users := repo.NewUserRepo(deps.db)
	account, err := accounts.FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("account %s not found", accountID)
	}
	if account.Status != models.StatusActive {
		return fmt.Errorf("account %s is not active: %s", accountID, account.Status)
	}
	if account.NodeID == nil {
		return fmt.Errorf("account %s is not placed on a node", accountID)
	}
	if account.PlanID == nil {
		return fmt.Errorf("account %s has no plan; runtime update pushes require plan limits", accountID)
	}
	originalName, originalVersion := effectiveAccountRuntime(account)
	if originalName == runtimeName && originalVersion == runtimeVersion {
		return fmt.Errorf("target runtime %s/%s already matches account; choose a different validation runtime", runtimeName, runtimeVersion)
	}

	node, err := repo.NewNodeRepo(deps.db).FindByID(ctx, *account.NodeID)
	if err != nil {
		return fmt.Errorf("lookup node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", account.NodeID.String())
	}
	if node.BootstrappedAt == nil {
		return fmt.Errorf("node %s is not bootstrapped", node.ID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("node %s has no agent_url", node.ID)
	}

	runtimes := repo.NewRuntimeRepo(deps.db)
	runtimeRow, err := runtimes.FindByNameVersion(ctx, runtimeName, runtimeVersion)
	if err != nil {
		return fmt.Errorf("lookup runtime: %w", err)
	}
	if runtimeRow == nil {
		rows, err := runtimes.List(ctx)
		if err != nil {
			return fmt.Errorf("list runtime catalog: %w", err)
		}
		if !service.RuntimeChoiceValid(service.RuntimeChoicesFromCatalog(rows), runtimeName, runtimeVersion) {
			return fmt.Errorf("runtime %s/%s not found in panel catalog or built-in runtime choices", runtimeName, runtimeVersion)
		}
		fmt.Printf("runtime: using built-in %s/%s\n", runtimeName, runtimeVersion)
	} else if len(runtimeRow.Scope) > 0 && !service.ScopeMatchesLabels(runtimeRow.Scope, node.Labels) {
		return fmt.Errorf("runtime %s/%s is not available on node %s labels %v", runtimeName, runtimeVersion, node.ID, node.Labels)
	}
	// The same gate the account API applies: a node that reports its
	// installed runtimes cannot launch any other version.
	capabilities, err := repo.NewNodeHealthRepo(deps.db).Capabilities(ctx, node.ID)
	if err != nil {
		return fmt.Errorf("lookup node capabilities: %w", err)
	}
	if !service.RuntimeInstalledOnNode(capabilities, runtimeName, runtimeVersion) {
		return fmt.Errorf("runtime %s/%s is not installed on node %s", runtimeName, runtimeVersion, node.ID)
	}

	// The smoke must restore the original runtime, so reject a round trip
	// that the node already reports it cannot complete.
	if !service.RuntimeInstalledOnNode(capabilities, originalName, originalVersion) {
		return fmt.Errorf("original runtime %s/%s is not installed on node %s; cannot restore after smoke", originalName, originalVersion, node.ID)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	client, err := agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(node.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	events := service.NewEventDispatcher()
	applyPusher := service.NewApplyChangePusher(deps.db, nil, tlsCfg)
	hooks := service.NewAgentPushHooks(applyPusher, deps.db, deps.keyring, nil)
	hooks.WithSpawn(service.InlineSpawn(nil))
	service.RegisterAgentPushHooks(events, hooks)

	user, err := users.FindByID(ctx, account.UserID)
	if err != nil {
		return fmt.Errorf("lookup account user: %w", err)
	}
	setRuntime := func(stepCtx context.Context, name, version string) error {
		return setAccountRuntimeAndEmit(stepCtx, accounts.Update, events, account, user, name, version)
	}
	verifyRuntime := func(stepCtx context.Context, name, version string) error {
		return waitForAgentTenantRuntime(stepCtx, client, accountID, name, version)
	}
	if err := switchRuntimeAndRestore(ctx, account, runtimeName, runtimeVersion, setRuntime, verifyRuntime); err != nil {
		return err
	}
	fmt.Println("runtime switch smoke complete")
	return nil
}

func switchRuntimeAndRestore(ctx context.Context, account *models.Account, name, version string, setRuntime, verifyRuntime func(context.Context, string, string) error) (retErr error) {
	originalName, originalVersion := effectiveAccountRuntime(account)
	defer func() {
		// A rejected or timed-out push may already have changed desired
		// state. Restore and verify even when the switch context expired.
		restoreCtx, restoreCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer restoreCancel()
		if err := setRuntime(restoreCtx, originalName, originalVersion); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("restore runtime: %w", err))
			return
		}
		if err := verifyRuntime(restoreCtx, originalName, originalVersion); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("verify restored runtime: %w", err))
			return
		}
		fmt.Printf("restore: account %s restored to %s/%s\n", account.ID, originalName, originalVersion)
	}()

	if err := setRuntime(ctx, name, version); err != nil {
		return fmt.Errorf("switch runtime: %w", err)
	}
	if err := verifyRuntime(ctx, name, version); err != nil {
		return fmt.Errorf("verify target runtime: %w", err)
	}
	fmt.Printf("switch: account %s now uses %s/%s on agent\n", account.ID, name, version)
	return nil
}

func effectiveAccountRuntime(account *models.Account) (string, string) {
	name := account.RuntimeName
	if name == "" {
		name = service.DefaultRuntime
	}
	version := account.RuntimeVersion
	if version == "" {
		version = service.DefaultRuntimeVersion
	}
	return name, version
}

// setAccountRuntimeAndEmit stores the runtime and waits for the agent to
// apply it. A runtime stage the agent rejects (a version the node cannot
// install, a pool that never answers its health check) fails the switch:
// the agent-visible desired runtime alone does not prove the site runs.
func setAccountRuntimeAndEmit(ctx context.Context, updateAccount func(context.Context, *models.Account) error, events *service.EventDispatcher, account *models.Account, user *models.User, name, version string) error {
	account.RuntimeName = name
	account.RuntimeVersion = version
	if err := updateAccount(ctx, account); err != nil {
		return err
	}
	pushCtx, pushResult := service.SynchronousAgentPushes(ctx)
	events.Emit(pushCtx, service.Event{
		Type:      service.EventAccountUpdated,
		AccountID: account.ID,
		Account:   account,
		User:      user,
	})
	return pushResult()
}

func waitForAgentTenantRuntime(ctx context.Context, client *agentclient.Client, accountID uuid.UUID, wantName, wantVersion string) error {
	deadline, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var last string
	for {
		rpcCtx, rpcCancel := context.WithTimeout(deadline, 5*time.Second)
		resp, err := client.GetResource(rpcCtx, accountID.String(), "tenant", accountID.String())
		rpcCancel()
		if err == nil {
			tenant := resp.GetTenant()
			if tenant != nil && tenant.GetRuntime().GetRuntime() == wantName && tenant.GetRuntime().GetVersion() == wantVersion {
				return nil
			}
			if tenant == nil {
				last = "agent returned non-tenant resource"
			} else if tenant.GetRuntime() == nil {
				last = "agent returned tenant without runtime"
			} else {
				last = fmt.Sprintf("agent runtime %s/%s", tenant.GetRuntime().GetRuntime(), tenant.GetRuntime().GetVersion())
			}
		} else {
			last = err.Error()
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("tenant %s did not reach runtime %s/%s: %s", accountID, wantName, wantVersion, last)
		case <-time.After(time.Second):
		}
	}
}

const runtimeCatalogSmokePrefix = "phsmoke-"

func runRuntimeCatalogSmoke(args []string) error {
	fs := flag.NewFlagSet("runtime-catalog-smoke", flag.ContinueOnError)
	nodeFlag := fs.String("node-id", "", "bootstrapped node UUID to receive runtime catalog pushes")
	nameFlag := fs.String("name", "", "optional disposable runtime name; must start with phsmoke-")
	labelFlag := fs.String("label", "", "optional disposable node/runtime label; must start with phsmoke-")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *nodeFlag == "" {
		return fmt.Errorf("--node-id <node-id> is required")
	}
	nodeID, err := uuid.Parse(*nodeFlag)
	if err != nil {
		return fmt.Errorf("parse node-id: %w", err)
	}
	suffix := strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	name := strings.TrimSpace(*nameFlag)
	if name == "" {
		name = runtimeCatalogSmokePrefix + suffix
	}
	if err := validateRuntimeCatalogSmokeToken("--name", name); err != nil {
		return err
	}
	label := strings.TrimSpace(*labelFlag)
	if label == "" {
		label = runtimeCatalogSmokePrefix + suffix
	}
	if err := validateRuntimeCatalogSmokeToken("--label", label); err != nil {
		return err
	}
	scopedOutLabel := label + "-off"
	if len(scopedOutLabel) > 63 {
		return fmt.Errorf("--label is too long to derive scoped-out label")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	nodes := repo.NewNodeRepo(deps.db)
	node, err := nodes.FindByID(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("lookup node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", nodeID)
	}
	if node.BootstrappedAt == nil {
		return fmt.Errorf("node %s is not bootstrapped", node.ID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("node %s has no agent_url", node.ID)
	}

	runtimes := repo.NewRuntimeRepo(deps.db)
	const version = "1"
	existing, err := runtimes.FindByNameVersion(ctx, name, version)
	if err != nil {
		return fmt.Errorf("lookup runtime: %w", err)
	}
	if existing != nil {
		return fmt.Errorf("runtime %s/%s already exists", name, version)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	pusher := service.NewApplyChangePusher(deps.db, nil, tlsCfg)
	runtimePush := service.NewRuntimePushService(runtimes, nodes, pusher, nil)
	push := func(pushCtx context.Context, label string) error {
		if err := runtimePush.PushNode(pushCtx, node.ID); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		return nil
	}

	originalLabels := append([]string(nil), node.Labels...)
	cleanupRuntime := false
	var smokeRuntimeID uuid.UUID
	cleanup := func(cleanupCtx context.Context) {
		if cleanupRuntime && smokeRuntimeID != uuid.Nil {
			_ = runtimes.Delete(cleanupCtx, smokeRuntimeID)
		}
		_ = nodes.UpdateLabels(cleanupCtx, node.ID, originalLabels)
		_ = push(cleanupCtx, "cleanup runtime catalog push")
	}
	cleaned := false
	defer func() {
		if cleaned {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cleanupCancel()
		cleanup(cleanupCtx)
	}()

	if !stringSliceContains(originalLabels, label) {
		nextLabels := append(append([]string(nil), originalLabels...), label)
		if err := nodes.UpdateLabels(ctx, node.ID, nextLabels); err != nil {
			return fmt.Errorf("add disposable node label: %w", err)
		}
		fmt.Printf("runtime-catalog: added disposable node label %s\n", label)
	}

	rt := &models.Runtime{
		Name:        name,
		Version:     version,
		SocketType:  "none",
		HealthCheck: models.RuntimeHealthCheckSpec{Type: "none"},
		Scope:       []string{label},
		Env:         map[string]string{"PHPANEL_SMOKE": "created"},
	}
	if err := runtimes.Create(ctx, rt); err != nil {
		return fmt.Errorf("create disposable runtime: %w", err)
	}
	cleanupRuntime = true
	smokeRuntimeID = rt.ID
	if err := push(ctx, "push created runtime"); err != nil {
		return err
	}
	fmt.Printf("runtime-catalog: pushed created runtime %s/%s scoped to %s\n", name, version, label)

	rt.Scope = []string{scopedOutLabel}
	rt.Env = map[string]string{"PHPANEL_SMOKE": "scoped_out"}
	if err := runtimes.Update(ctx, rt); err != nil {
		return fmt.Errorf("scope out disposable runtime: %w", err)
	}
	if err := push(ctx, "push scoped-out runtime"); err != nil {
		return err
	}
	fmt.Printf("runtime-catalog: pushed scoped-out runtime %s/%s\n", name, version)

	rt.Scope = []string{label}
	rt.Env = map[string]string{"PHPANEL_SMOKE": "updated"}
	if err := runtimes.Update(ctx, rt); err != nil {
		return fmt.Errorf("edit disposable runtime: %w", err)
	}
	if err := push(ctx, "push edited runtime"); err != nil {
		return err
	}
	fmt.Printf("runtime-catalog: pushed edited runtime %s/%s\n", name, version)

	if err := runtimes.Delete(ctx, rt.ID); err != nil {
		return fmt.Errorf("delete disposable runtime: %w", err)
	}
	cleanupRuntime = false
	if err := push(ctx, "push deleted runtime"); err != nil {
		return err
	}
	if err := nodes.UpdateLabels(ctx, node.ID, originalLabels); err != nil {
		return fmt.Errorf("restore node labels: %w", err)
	}
	if err := push(ctx, "push restored node labels"); err != nil {
		return err
	}
	cleaned = true
	fmt.Printf("runtime-catalog: deleted runtime %s/%s and restored node labels\n", name, version)
	fmt.Println("runtime catalog smoke complete")
	return nil
}

func validateRuntimeCatalogSmokeToken(flagName, value string) error {
	if !strings.HasPrefix(value, runtimeCatalogSmokePrefix) {
		return fmt.Errorf("%s must start with %s", flagName, runtimeCatalogSmokePrefix)
	}
	if len(value) > 63 {
		return fmt.Errorf("%s must be no longer than 63 bytes", flagName)
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return fmt.Errorf("%s may only contain lowercase ASCII letters, digits, and hyphen", flagName)
	}
	if value[len(value)-1] == '-' {
		return fmt.Errorf("%s may not end with hyphen", flagName)
	}
	return nil
}

func stringSliceContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func runDomainDNSSSLSmoke(args []string) error {
	fs := flag.NewFlagSet("domain-dns-ssl-smoke", flag.ContinueOnError)
	domainFlag := fs.String("domain-id", "", "domain UUID to verify")
	dnsNodeFlag := fs.String("dns-node-id", "", "DNS-enabled node UUID to query for zone health")
	requireDNS := fs.Bool("require-dns", true, "require panel DNS zone plus agent ZoneHealth")
	requireSSL := fs.Bool("require-ssl", true, "require enabled SSL with current certificate metadata")
	requireSSLMode := fs.String("require-ssl-mode", "", "optional SSL mode to require: acme or custom")
	requireRenewalEvent := fs.Bool("require-renewal-event", false, "require a recent ACME cert_renewed event for this domain")
	renewalEventSince := fs.Duration("renewal-event-since", 24*time.Hour, "lookback window for --require-renewal-event")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *domainFlag == "" {
		return fmt.Errorf("--domain-id <domain-id> is required")
	}
	domainID, err := uuid.Parse(*domainFlag)
	if err != nil {
		return fmt.Errorf("parse domain-id: %w", err)
	}
	sslMode, err := validateDomainSSLMode(*requireSSLMode)
	if err != nil {
		return err
	}
	var dnsNodeID uuid.UUID
	if *requireDNS {
		if *dnsNodeFlag == "" {
			return fmt.Errorf("--dns-node-id <node-id> is required when --require-dns=true")
		}
		dnsNodeID, err = uuid.Parse(*dnsNodeFlag)
		if err != nil {
			return fmt.Errorf("parse dns-node-id: %w", err)
		}
	}
	if *requireRenewalEvent {
		if *renewalEventSince <= 0 {
			return fmt.Errorf("--renewal-event-since must be positive")
		}
		if sslMode == "custom" {
			return fmt.Errorf("--require-renewal-event requires an ACME SSL domain")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	now := time.Now()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	domain, err := repo.NewDomainRepo(deps.db).FindByID(ctx, domainID)
	if err != nil {
		return fmt.Errorf("lookup domain: %w", err)
	}
	if domain == nil {
		return fmt.Errorf("domain %s not found", domainID)
	}
	if domain.Status != models.DomainStatusActive {
		return fmt.Errorf("domain %s is not active: %s", domain.Name, domain.Status)
	}
	accounts := repo.NewAccountRepo(deps.db)
	account, err := accounts.FindByID(ctx, domain.AccountID)
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("account %s not found", domain.AccountID)
	}
	if account.NodeID == nil {
		return fmt.Errorf("account %s is not placed on a node", account.ID)
	}
	nodes := repo.NewNodeRepo(deps.db)
	hostNode, err := nodes.FindByID(ctx, *account.NodeID)
	if err != nil {
		return fmt.Errorf("lookup hosting node: %w", err)
	}
	if hostNode == nil {
		return fmt.Errorf("hosting node %s not found", account.NodeID.String())
	}
	if hostNode.BootstrappedAt == nil {
		return fmt.Errorf("hosting node %s is not bootstrapped", hostNode.ID)
	}
	if hostNode.AgentURL == "" {
		return fmt.Errorf("hosting node %s has no agent_url", hostNode.ID)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	hostClient, err := agentclient.Dial(hostNode.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(hostNode.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = hostClient.Close() }()
	resource, err := hostClient.GetResource(ctx, account.ID.String(), "domain", domain.Name)
	if err != nil {
		return fmt.Errorf("agent domain resource: %w", err)
	}
	agentDomain := resource.GetDomain()
	if agentDomain == nil {
		return fmt.Errorf("agent returned non-domain resource for %s", domain.Name)
	}
	if agentDomain.GetName() != domain.Name {
		return fmt.Errorf("agent domain mismatch: got %s, want %s", agentDomain.GetName(), domain.Name)
	}
	fmt.Printf("domain: %s visible on hosting node %s\n", domain.Name, hostNode.ID)

	if *requireSSL {
		if !domain.SSLEnabled {
			return fmt.Errorf("domain %s does not have SSL enabled", domain.Name)
		}
		if !agentDomain.GetSslEnabled() {
			return fmt.Errorf("agent domain %s does not have SSL enabled", domain.Name)
		}
		if domain.SSLExpiresAt == nil || !domain.SSLExpiresAt.After(now) {
			return fmt.Errorf("domain %s has no current SSL expiry metadata", domain.Name)
		}
		if domain.SSLFingerprint == "" {
			return fmt.Errorf("domain %s has no SSL fingerprint metadata", domain.Name)
		}
		if sslMode != "" && effectiveDomainSSLMode(domain.SSLMode) != sslMode {
			return fmt.Errorf("domain %s ssl_mode=%q, want %q", domain.Name, effectiveDomainSSLMode(domain.SSLMode), sslMode)
		}
		fmt.Printf("ssl: mode=%s issuer=%s expires_at=%s\n", domain.SSLMode, domain.SSLIssuer, domain.SSLExpiresAt.Format(time.RFC3339))
	} else {
		fmt.Println("ssl: skipped")
	}

	if *requireRenewalEvent {
		if effectiveDomainSSLMode(domain.SSLMode) == "custom" {
			return fmt.Errorf("domain %s uses custom SSL; --require-renewal-event requires ACME SSL", domain.Name)
		}
		since := now.Add(-*renewalEventSince)
		matches, err := countDomainRenewalEvents(ctx, repo.NewNodeEventRepo(deps.db), hostNode.ID, domain.Name, since, now)
		if err != nil {
			return err
		}
		if matches == 0 {
			return fmt.Errorf("domain %s has no matching ACME cert_renewed event received within %s", domain.Name, renewalEventSince.String())
		}
		fmt.Printf("renewal_event: cert_renewed for %s seen within %s (%d row(s))\n", domain.Name, renewalEventSince.String(), matches)
	} else {
		fmt.Println("renewal_event: skipped")
	}

	if *requireDNS {
		zone, err := repo.NewDnsZoneRepo(deps.db).FindByDomainID(ctx, domain.ID)
		if err != nil {
			return fmt.Errorf("lookup DNS zone: %w", err)
		}
		if zone == nil {
			return fmt.Errorf("domain %s has no panel DNS zone", domain.Name)
		}
		if zone.Status != models.DnsZoneStatusActive {
			return fmt.Errorf("domain %s DNS zone is not active: %s", domain.Name, zone.Status)
		}
		dnsNode, err := nodes.FindByID(ctx, dnsNodeID)
		if err != nil {
			return fmt.Errorf("lookup DNS node: %w", err)
		}
		if dnsNode == nil {
			return fmt.Errorf("DNS node %s not found", dnsNodeID)
		}
		if dnsNode.BootstrappedAt == nil {
			return fmt.Errorf("DNS node %s is not bootstrapped", dnsNode.ID)
		}
		if dnsNode.AgentURL == "" {
			return fmt.Errorf("DNS node %s has no agent_url", dnsNode.ID)
		}
		dnsClient, err := agentclient.Dial(dnsNode.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(dnsNode.ID.String())})
		if err != nil {
			return err
		}
		defer func() { _ = dnsClient.Close() }()
		health, err := dnsClient.DNS().ZoneHealth(ctx, &agentv1.ZoneHealthRequest{})
		if err != nil {
			return fmt.Errorf("DNS ZoneHealth: %w", err)
		}
		zoneHealth, ok := zoneHealthForName(health.GetZones(), domain.Name)
		if !ok {
			return fmt.Errorf("DNS ZoneHealth did not include %s", domain.Name)
		}
		fmt.Printf("dns: zone=%s type=%s serial=%d\n", zoneHealth.GetZone(), zoneHealth.GetType(), zoneHealth.GetSerial())
	} else {
		fmt.Println("dns: skipped")
	}
	fmt.Println("domain DNS SSL smoke complete")
	return nil
}

func validateDomainSSLMode(mode string) (string, error) {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	switch normalized {
	case "", "acme", "custom":
		return normalized, nil
	default:
		return "", fmt.Errorf("--require-ssl-mode must be one of: acme, custom")
	}
}

func effectiveDomainSSLMode(mode string) string {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	if normalized == "" {
		return "acme"
	}
	return normalized
}

type domainRenewalEvent struct {
	metadata map[string]string
}

func countDomainRenewalEvents(ctx context.Context, events *repo.NodeEventRepo, nodeID uuid.UUID, domainName string, since, now time.Time) (int, error) {
	rows, _, err := events.ListFiltered(ctx, repo.EventFilter{
		NodeID:    nodeID,
		EventType: "cert_renewed",
		Since:     since,
		Limit:     1000,
	})
	if err != nil {
		return 0, fmt.Errorf("lookup cert_renewed events: %w", err)
	}
	matches := 0
	for _, row := range rows {
		if domainRenewalEventMatches(domainRenewalEventFromNodeEvent(row), domainName, now) {
			matches++
		}
	}
	return matches, nil
}

func domainRenewalEventFromNodeEvent(row models.NodeEvent) domainRenewalEvent {
	var metadata map[string]string
	if len(row.Metadata) > 0 {
		_ = json.Unmarshal(row.Metadata, &metadata)
	}
	if metadata == nil {
		metadata = map[string]string{}
	}
	return domainRenewalEvent{metadata: metadata}
}

func domainRenewalEventMatches(event domainRenewalEvent, domainName string, now time.Time) bool {
	if !domainListContains(event.metadata["domains"], domainName) {
		return false
	}
	expiresAt, err := time.Parse(time.RFC3339, event.metadata["expires_at"])
	if err != nil {
		return false
	}
	return expiresAt.After(now)
}

func domainListContains(raw, domainName string) bool {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	for _, value := range strings.Fields(trimmed) {
		if value == domainName {
			return true
		}
	}
	return false
}

func zoneHealthForName(zones []*agentv1.ZoneHealthStatus, name string) (*agentv1.ZoneHealthStatus, bool) {
	for _, zone := range zones {
		if zone.GetZone() == name {
			return zone, true
		}
	}
	return nil, false
}

func runCustomSSLFixture(args []string) error {
	fs := flag.NewFlagSet("custom-ssl-fixture", flag.ContinueOnError)
	domainFlag := fs.String("domain-id", "", "domain UUID to receive a disposable custom certificate")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *domainFlag == "" {
		return fmt.Errorf("--domain-id <domain-id> is required")
	}
	domainID, err := uuid.Parse(*domainFlag)
	if err != nil {
		return fmt.Errorf("parse domain-id: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	domains := repo.NewDomainRepo(deps.db)
	domain, err := domains.FindByID(ctx, domainID)
	if err != nil {
		return fmt.Errorf("lookup domain: %w", err)
	}
	if domain == nil {
		return fmt.Errorf("domain %s not found", domainID)
	}
	if domain.Status != models.DomainStatusActive {
		return fmt.Errorf("domain %s is not active: %s", domain.Name, domain.Status)
	}

	certPEM, keyPEM, expiresAt, issuer, fingerprint, err := generateSelfSignedDomainCert(domain.Name, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("generate custom certificate: %w", err)
	}
	certEnc, err := crypto.Encrypt(certPEM, deps.cfg.EncryptionKey)
	if err != nil {
		return fmt.Errorf("encrypt custom certificate: %w", err)
	}
	keyEnc, err := crypto.Encrypt(keyPEM, deps.cfg.EncryptionKey)
	if err != nil {
		return fmt.Errorf("encrypt custom key: %w", err)
	}
	if err := domains.SetCustomSSL(ctx, domain.ID, certEnc, keyEnc, expiresAt, issuer, fingerprint); err != nil {
		return fmt.Errorf("store custom SSL: %w", err)
	}
	domain, err = domains.FindByID(ctx, domain.ID)
	if err != nil {
		return fmt.Errorf("reload domain: %w", err)
	}
	if domain == nil {
		return fmt.Errorf("domain %s disappeared after custom SSL update", domainID)
	}

	events, err := releaseSmokeEventDispatcher(ctx, deps, domains)
	if err != nil {
		return err
	}
	events.Emit(ctx, service.Event{
		Type:      service.EventDomainSSLChanged,
		AccountID: domain.AccountID,
		Domain:    domain,
	})

	fmt.Printf("custom-ssl: installed disposable certificate for %s\n", domain.Name)
	fmt.Printf("custom-ssl: fingerprint=%s expires_at=%s\n", fingerprint, expiresAt.Format(time.RFC3339))
	return nil
}

func generateSelfSignedDomainCert(domain string, now time.Time) (certPEM, keyPEM []byte, expiresAt time.Time, issuer, fingerprint string, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, time.Time{}, "", "", err
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return nil, nil, time.Time{}, "", "", err
	}
	expiresAt = now.Add(90 * 24 * time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   domain,
			Organization: []string{"PHPanel release smoke"},
		},
		NotBefore:             now.Add(-1 * time.Minute),
		NotAfter:              expiresAt,
		DNSNames:              []string{domain},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, time.Time{}, "", "", err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, nil, time.Time{}, "", "", err
	}
	sum := sha256.Sum256(der)
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return certPEM, keyPEM, expiresAt, cert.Issuer.String(), "sha256:" + hex.EncodeToString(sum[:]), nil
}

func runMailSmokeFixture(args []string) error {
	fs := flag.NewFlagSet("mail-smoke-fixture", flag.ContinueOnError)
	domainFlag := fs.String("domain-id", "", "domain UUID that should receive the disposable mailbox")
	localPartFlag := fs.String("local-part", "__smoketest", "mailbox local part")
	passwordFlag := fs.String("password", "", "mailbox plaintext password; generated when empty")
	quotaMBFlag := fs.Int("quota-mb", 256, "mailbox quota in MB")
	envFileFlag := fs.String("env-file", "", "write the shell exports to this file (0600) instead of stdout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *domainFlag == "" {
		return fmt.Errorf("--domain-id <domain-id> is required")
	}
	domainID, err := uuid.Parse(*domainFlag)
	if err != nil {
		return fmt.Errorf("parse domain-id: %w", err)
	}
	localPart := strings.TrimSpace(*localPartFlag)
	if err := validateMailSmokeLocalPart(localPart); err != nil {
		return err
	}
	if *quotaMBFlag < 0 {
		return fmt.Errorf("--quota-mb must not be negative")
	}
	password := strings.TrimSpace(*passwordFlag)
	if password == "" {
		password = uuid.NewString() + "Aa1!"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	domains := repo.NewDomainRepo(deps.db)
	domain, err := domains.FindByID(ctx, domainID)
	if err != nil {
		return fmt.Errorf("lookup domain: %w", err)
	}
	if domain == nil {
		return fmt.Errorf("domain %s not found", domainID)
	}
	if domain.Status != models.DomainStatusActive {
		return fmt.Errorf("domain %s is not active: %s", domain.Name, domain.Status)
	}
	accounts := repo.NewAccountRepo(deps.db)
	account, err := accounts.FindByID(ctx, domain.AccountID)
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("account %s not found", domain.AccountID)
	}
	if account.NodeID == nil {
		return fmt.Errorf("account %s is not placed on a node", account.ID)
	}
	email := &models.EmailAccount{
		AccountID:    domain.AccountID,
		DomainID:     domain.ID,
		LocalPart:    localPart,
		PasswordHash: "{PLAIN}" + password,
		QuotaMB:      *quotaMBFlag,
		Status:       models.EmailStatusActive,
		DomainName:   domain.Name,
	}
	emails := repo.NewEmailAccountRepo(deps.db)
	existing, err := emails.ListByDomain(ctx, domain.ID)
	if err != nil {
		return fmt.Errorf("list mailboxes: %w", err)
	}
	for _, row := range existing {
		if row.LocalPart == localPart && row.Status != models.EmailStatusDeleted {
			email.ID = row.ID
			email.CreatedAt = row.CreatedAt
			if err := emails.UpdatePassword(ctx, row.ID, email.PasswordHash); err != nil {
				return fmt.Errorf("update mailbox password: %w", err)
			}
			if err := emails.Update(ctx, email); err != nil {
				return fmt.Errorf("update mailbox: %w", err)
			}
			break
		}
	}
	if email.ID == uuid.Nil {
		if err := emails.Create(ctx, email); err != nil {
			return fmt.Errorf("create mailbox: %w", err)
		}
	}

	events, err := releaseSmokeEventDispatcher(ctx, deps, domains)
	if err != nil {
		return err
	}
	events.Emit(ctx, service.Event{
		Type:      service.EventEmailCreated,
		AccountID: domain.AccountID,
		Email:     email,
	})

	address := email.Address(domain.Name)
	exports := mailSmokeExports(address, account.NodeID.String(), domain.Name, password)

	// The exports carry a live mailbox password. Writing them to a file
	// keeps them out of terminal scrollback, shell history and any
	// transcript the operator is capturing. Stdout remains the default
	// for existing smoke-fixture workflows.
	if path := strings.TrimSpace(*envFileFlag); path != "" {
		if err := writeMailSmokeEnv(path, exports); err != nil {
			return fmt.Errorf("write env file: %w", err)
		}
		fmt.Printf("mail-fixture: mailbox=%s\n", address)
		fmt.Printf("mail-fixture: node_id=%s\n", account.NodeID.String())
		fmt.Printf("mail-fixture: exports written to %s (contains the mailbox password)\n", path)
		return nil
	}

	fmt.Printf("mail-fixture: mailbox=%s\n", address)
	fmt.Printf("mail-fixture: node_id=%s\n", account.NodeID.String())
	fmt.Print(exports)
	return nil
}

// mailSmokeExports renders the shell exports the mail/webmail smoke
// scripts read. Kept separate from the printing so a test can assert the
// contents without a database behind it.
func mailSmokeExports(address, nodeID, domainName, password string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "export PHPANEL_SMOKE_MAILBOX=%s\n", shellQuote(address))
	fmt.Fprintf(&b, "export PHPANEL_SMOKE_MAIL_PASSWORD=%s\n", shellQuote(password))
	fmt.Fprintf(&b, "export PHPANEL_MAIL_DNS_DOMAIN=%s\n", shellQuote(domainName))
	fmt.Fprintf(&b, "export PHPANEL_MAIL_DNS_RESOLVER=%s\n", shellQuote("127.0.0.1"))
	fmt.Fprintf(&b, "export PHPANEL_MAILBOX_USAGE_NODE_ID=%s\n", shellQuote(nodeID))
	fmt.Fprintf(&b, "export PHPANEL_WEBMAIL_MAILBOX=%s\n", shellQuote(address))
	fmt.Fprintf(&b, "export PHPANEL_WEBMAIL_PASSWORD=%s\n", shellQuote(password))
	return b.String()
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func writeMailSmokeEnv(path, exports string) (retErr error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary env file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if retErr != nil {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("set temporary env file mode: %w", err)
	}
	if _, err := io.WriteString(tmp, exports); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temporary env file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temporary env file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary env file: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("replace env file: %w", err)
	}
	return nil
}

func validateMailSmokeLocalPart(localPart string) error {
	if localPart == "" {
		return fmt.Errorf("--local-part must not be empty")
	}
	if len(localPart) > 64 {
		return fmt.Errorf("--local-part must be at most 64 characters")
	}
	for _, r := range localPart {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isLetter && !isDigit && r != '_' && r != '-' && r != '.' {
			return fmt.Errorf("--local-part contains unsupported character %q", r)
		}
	}
	return nil
}

func releaseSmokeEventDispatcher(ctx context.Context, deps *cliDeps, domains *repo.DomainRepo) (*service.EventDispatcher, error) {
	events, _, err := agentEventDispatcherWithPusher(ctx, deps, domains)
	return events, err
}

// agentEventDispatcherWithPusher shares DNS and agent wiring between CLI
// migrations and smoke checks. Callers can reuse the pusher for data transfer.
func agentEventDispatcherWithPusher(ctx context.Context, deps *cliDeps, domains *repo.DomainRepo) (*service.EventDispatcher, *service.ApplyChangePusher, error) {
	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return nil, nil, fmt.Errorf("build agent client TLS config: %w", err)
	}
	events := service.NewEventDispatcher()
	accounts := repo.NewAccountRepo(deps.db)
	dnsZones := repo.NewDnsZoneRepo(deps.db)
	dnsRecords := repo.NewDnsRecordRepo(deps.db)
	nodes := repo.NewNodeRepo(deps.db)
	applyPusher := service.NewApplyChangePusher(deps.db, nil, tlsCfg)
	dnsHooks := service.RegisterDNSHooks(events, dnsZones, dnsRecords, domains, nodes, accounts, service.NewZoneCreator(deps.db))
	hooks := service.NewAgentPushHooks(applyPusher, deps.db, deps.keyring, nil)
	hooks.WithSpawn(service.InlineSpawn(nil))
	mailDNS := service.NewMailDNSAutoConfig(
		applyPusher,
		domains,
		accounts,
		dnsZones,
		dnsRecords,
		nodes,
		events,
		nil,
		deps.cfg.PublicURL,
	)
	hooks.WithMailDNS(mailDNS)
	dnsHooks.WithMailDNS(mailDNS)
	dnsHooks.WithCAA(service.NewCAAService(deps.db, events))
	service.RegisterAgentPushHooks(events, hooks)
	return events, applyPusher, nil
}

const dnsLifecycleSmokeRecordPrefix = "_phpanel-smoke-"

func runDNSRecordLifecycleSmoke(args []string) error {
	fs := flag.NewFlagSet("dns-record-lifecycle-smoke", flag.ContinueOnError)
	domainFlag := fs.String("domain-id", "", "domain UUID whose DNS zone should be exercised")
	dnsNodeFlag := fs.String("dns-node-id", "", "DNS-enabled node UUID to query for zone health")
	requireZoneHealth := fs.Bool("require-zone-health", true, "require agent DNS ZoneHealth to include the domain")
	recordNameFlag := fs.String("record-name", "", "optional disposable TXT owner; must start with _phpanel-smoke-")
	ttlFlag := fs.Int("ttl", 300, "TTL for the disposable TXT record")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *domainFlag == "" {
		return fmt.Errorf("--domain-id <domain-id> is required")
	}
	domainID, err := uuid.Parse(*domainFlag)
	if err != nil {
		return fmt.Errorf("parse domain-id: %w", err)
	}
	recordName := strings.TrimSpace(*recordNameFlag)
	if recordName == "" {
		recordName = dnsLifecycleSmokeRecordPrefix + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	}
	if err := validateDNSLifecycleSmokeRecordName(recordName); err != nil {
		return err
	}
	if *ttlFlag <= 0 {
		return fmt.Errorf("--ttl must be greater than zero")
	}
	var dnsNodeID uuid.UUID
	if *requireZoneHealth {
		if *dnsNodeFlag == "" {
			return fmt.Errorf("--dns-node-id <node-id> is required when --require-zone-health=true")
		}
		dnsNodeID, err = uuid.Parse(*dnsNodeFlag)
		if err != nil {
			return fmt.Errorf("parse dns-node-id: %w", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	domains := repo.NewDomainRepo(deps.db)
	domain, err := domains.FindByID(ctx, domainID)
	if err != nil {
		return fmt.Errorf("lookup domain: %w", err)
	}
	if domain == nil {
		return fmt.Errorf("domain %s not found", domainID)
	}
	if domain.Status != models.DomainStatusActive {
		return fmt.Errorf("domain %s is not active: %s", domain.Name, domain.Status)
	}

	accounts := repo.NewAccountRepo(deps.db)
	account, err := accounts.FindByID(ctx, domain.AccountID)
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("account %s not found", domain.AccountID)
	}
	if account.NodeID == nil {
		return fmt.Errorf("account %s is not placed on a node", account.ID)
	}

	nodes := repo.NewNodeRepo(deps.db)
	hostNode, err := nodes.FindByID(ctx, *account.NodeID)
	if err != nil {
		return fmt.Errorf("lookup hosting node: %w", err)
	}
	if hostNode == nil {
		return fmt.Errorf("hosting node %s not found", account.NodeID.String())
	}
	if hostNode.BootstrappedAt == nil {
		return fmt.Errorf("hosting node %s is not bootstrapped", hostNode.ID)
	}
	if hostNode.AgentURL == "" {
		return fmt.Errorf("hosting node %s has no agent_url", hostNode.ID)
	}

	zones := repo.NewDnsZoneRepo(deps.db)
	zone, err := zones.FindByDomainID(ctx, domain.ID)
	if err != nil {
		return fmt.Errorf("lookup DNS zone: %w", err)
	}
	if zone == nil {
		return fmt.Errorf("domain %s has no panel DNS zone", domain.Name)
	}
	if zone.Status != models.DnsZoneStatusActive {
		return fmt.Errorf("domain %s DNS zone is not active: %s", domain.Name, zone.Status)
	}

	records := repo.NewDnsRecordRepo(deps.db)
	existing, err := records.ListByZone(ctx, zone.ID)
	if err != nil {
		return fmt.Errorf("list DNS records: %w", err)
	}
	if dnsRecordExists(existing, recordName, "TXT") {
		return fmt.Errorf("disposable DNS record %s TXT already exists", recordName)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	hostClient, err := agentclient.Dial(hostNode.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(hostNode.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = hostClient.Close() }()

	events := service.NewEventDispatcher()
	applyPusher := service.NewApplyChangePusher(deps.db, nil, tlsCfg)
	hooks := service.NewAgentPushHooks(applyPusher, deps.db, deps.keyring, nil)
	hooks.WithSpawn(service.InlineSpawn(nil))
	service.RegisterAgentPushHooks(events, hooks)

	emitDNSChanged := func(pushCtx context.Context) {
		events.Emit(pushCtx, service.Event{
			Type: service.EventDomainDnsChanged, AccountID: account.ID,
			Domain: domain,
		})
	}

	created := false
	var smokeRecordID uuid.UUID
	defer func() {
		if !created || smokeRecordID == uuid.Nil {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_ = records.Delete(cleanupCtx, smokeRecordID)
		_ = zones.IncrementSerial(cleanupCtx, zone.ID)
		emitDNSChanged(cleanupCtx)
	}()

	firstContent := "phpanel-smoke-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	updatedContent := firstContent + "-updated"
	rec := &models.DnsRecord{
		ZoneID:  zone.ID,
		Type:    "TXT",
		Name:    recordName,
		Content: firstContent,
		TTL:     *ttlFlag,
		Comment: "phpanel release smoke",
	}
	if err := records.Create(ctx, rec); err != nil {
		return fmt.Errorf("create disposable DNS record: %w", err)
	}
	created = true
	smokeRecordID = rec.ID
	if err := zones.IncrementSerial(ctx, zone.ID); err != nil {
		return fmt.Errorf("increment DNS serial after create: %w", err)
	}
	emitDNSChanged(ctx)
	if err := waitForAgentDNSRecord(ctx, hostClient, account.ID, domain.Name, recordName, "TXT", firstContent, uint32(*ttlFlag)); err != nil { // #nosec G115 -- operator-supplied CLI flag with documented bounds
		return fmt.Errorf("verify agent DNS create: %w", err)
	}
	fmt.Printf("dns-record: created %s TXT\n", recordName)

	rec.Content = updatedContent
	if err := records.Update(ctx, rec); err != nil {
		return fmt.Errorf("update disposable DNS record: %w", err)
	}
	if err := zones.IncrementSerial(ctx, zone.ID); err != nil {
		return fmt.Errorf("increment DNS serial after update: %w", err)
	}
	emitDNSChanged(ctx)
	if err := waitForAgentDNSRecord(ctx, hostClient, account.ID, domain.Name, recordName, "TXT", updatedContent, uint32(*ttlFlag)); err != nil { // #nosec G115 -- operator-supplied CLI flag with documented bounds
		return fmt.Errorf("verify agent DNS update: %w", err)
	}
	fmt.Printf("dns-record: updated %s TXT\n", recordName)

	if err := records.Delete(ctx, rec.ID); err != nil {
		return fmt.Errorf("delete disposable DNS record: %w", err)
	}
	if err := zones.IncrementSerial(ctx, zone.ID); err != nil {
		return fmt.Errorf("increment DNS serial after delete: %w", err)
	}
	emitDNSChanged(ctx)
	if err := waitForAgentDNSRecordAbsent(ctx, hostClient, account.ID, domain.Name, recordName, "TXT"); err != nil {
		return fmt.Errorf("verify agent DNS delete: %w", err)
	}
	created = false
	fmt.Printf("dns-record: deleted %s TXT\n", recordName)

	if *requireZoneHealth {
		if err := verifyDNSZoneHealth(ctx, nodes, dnsNodeID, tlsCfg, domain.Name); err != nil {
			return err
		}
	} else {
		fmt.Println("dns-zone-health: skipped")
	}
	fmt.Println("DNS record lifecycle smoke complete")
	return nil
}

func validateDNSLifecycleSmokeRecordName(name string) error {
	if !strings.HasPrefix(name, dnsLifecycleSmokeRecordPrefix) {
		return fmt.Errorf("--record-name must start with %s", dnsLifecycleSmokeRecordPrefix)
	}
	if len(name) > 63 {
		return fmt.Errorf("--record-name must be no longer than 63 bytes")
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return fmt.Errorf("--record-name may only contain ASCII letters, digits, hyphen, and underscore")
	}
	return nil
}

func dnsRecordExists(records []models.DnsRecord, name, recordType string) bool {
	for _, record := range records {
		if record.Name == name && strings.EqualFold(record.Type, recordType) {
			return true
		}
	}
	return false
}

func waitForAgentDNSRecord(ctx context.Context, client *agentclient.Client, accountID uuid.UUID, domainName, name, recordType, data string, ttl uint32) error {
	return waitForAgentDNSState(ctx, client, accountID, domainName, func(records []*agentv1.DNSRecord) (bool, string) {
		matches := 0
		var mismatches []string
		for _, record := range records {
			if record.GetName() == name && strings.EqualFold(record.GetType(), recordType) {
				if record.GetData() == data && record.GetTtl() == ttl {
					matches++
				} else {
					mismatches = append(mismatches, fmt.Sprintf("data=%q ttl=%d", record.GetData(), record.GetTtl()))
				}
			}
		}
		if matches == 1 && len(mismatches) == 0 {
			return true, ""
		}
		if matches > 0 || len(mismatches) > 0 {
			return false, fmt.Sprintf("record %s %s matches=%d mismatches=[%s]", name, recordType, matches, strings.Join(mismatches, ", "))
		}
		return false, fmt.Sprintf("record %s %s not present", name, recordType)
	})
}

func waitForAgentDNSRecordAbsent(ctx context.Context, client *agentclient.Client, accountID uuid.UUID, domainName, name, recordType string) error {
	return waitForAgentDNSState(ctx, client, accountID, domainName, func(records []*agentv1.DNSRecord) (bool, string) {
		for _, record := range records {
			if record.GetName() == name && strings.EqualFold(record.GetType(), recordType) {
				return false, fmt.Sprintf("record %s %s still present", name, recordType)
			}
		}
		return true, ""
	})
}

func waitForAgentDNSState(ctx context.Context, client *agentclient.Client, accountID uuid.UUID, domainName string, check func([]*agentv1.DNSRecord) (bool, string)) error {
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	last := "agent state not checked"
	for {
		rpcCtx, rpcCancel := context.WithTimeout(deadline, 5*time.Second)
		resp, err := client.GetResource(rpcCtx, accountID.String(), "domain", domainName)
		rpcCancel()
		if err == nil && resp.GetDomain() != nil {
			if ok, detail := check(resp.GetDomain().GetDnsRecords()); ok {
				return nil
			} else if detail != "" {
				last = detail
			}
		} else if err != nil {
			last = err.Error()
		} else {
			last = "agent returned non-domain resource"
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("timed out waiting for agent DNS state: %s", last)
		case <-time.After(time.Second):
		}
	}
}

func verifyDNSZoneHealth(ctx context.Context, nodes *repo.NodeRepo, dnsNodeID uuid.UUID, tlsCfg *agentclient.NodeTLS, domainName string) error {
	dnsNode, err := nodes.FindByID(ctx, dnsNodeID)
	if err != nil {
		return fmt.Errorf("lookup DNS node: %w", err)
	}
	if dnsNode == nil {
		return fmt.Errorf("DNS node %s not found", dnsNodeID)
	}
	if dnsNode.BootstrappedAt == nil {
		return fmt.Errorf("DNS node %s is not bootstrapped", dnsNode.ID)
	}
	if dnsNode.AgentURL == "" {
		return fmt.Errorf("DNS node %s has no agent_url", dnsNode.ID)
	}
	dnsClient, err := agentclient.Dial(dnsNode.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(dnsNode.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = dnsClient.Close() }()
	health, err := dnsClient.DNS().ZoneHealth(ctx, &agentv1.ZoneHealthRequest{})
	if err != nil {
		return fmt.Errorf("DNS ZoneHealth: %w", err)
	}
	zoneHealth, ok := zoneHealthForName(health.GetZones(), domainName)
	if !ok {
		return fmt.Errorf("DNS ZoneHealth did not include %s", domainName)
	}
	fmt.Printf("dns-zone-health: zone=%s type=%s serial=%d\n", zoneHealth.GetZone(), zoneHealth.GetType(), zoneHealth.GetSerial())
	return nil
}

func runDNSZoneLifecycleSmoke(args []string) error {
	fs := flag.NewFlagSet("dns-zone-lifecycle-smoke", flag.ContinueOnError)
	dnsNodeFlag := fs.String("dns-node-id", "", "DNS-enabled node UUID")
	zoneFlag := fs.String("zone", "", "optional disposable zone; must match phpanel-smoke-*.test")
	ttlFlag := fs.Int("ttl", 300, "TTL for the disposable TXT record")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dnsNodeFlag == "" {
		return fmt.Errorf("--dns-node-id <node-id> is required")
	}
	dnsNodeID, err := uuid.Parse(*dnsNodeFlag)
	if err != nil {
		return fmt.Errorf("parse dns-node-id: %w", err)
	}
	zoneName := strings.TrimSpace(*zoneFlag)
	if zoneName == "" {
		zoneName = "phpanel-smoke-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "") + ".test"
	}
	if err := validateDNSZoneLifecycleSmokeName(zoneName); err != nil {
		return err
	}
	if *ttlFlag <= 0 {
		return fmt.Errorf("--ttl must be greater than zero")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	nodes := repo.NewNodeRepo(deps.db)
	dnsNode, err := nodes.FindByID(ctx, dnsNodeID)
	if err != nil {
		return fmt.Errorf("lookup DNS node: %w", err)
	}
	if dnsNode == nil {
		return fmt.Errorf("DNS node %s not found", dnsNodeID)
	}
	if !dnsNode.DNSEnabled {
		return fmt.Errorf("node %s is not DNS-enabled", dnsNode.ID)
	}
	if dnsNode.BootstrappedAt == nil {
		return fmt.Errorf("DNS node %s is not bootstrapped", dnsNode.ID)
	}
	if dnsNode.AgentURL == "" {
		return fmt.Errorf("DNS node %s has no agent_url", dnsNode.ID)
	}

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	client, err := agentclient.Dial(dnsNode.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(dnsNode.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	dnsClient := client.DNS()

	zoneCreated := false
	defer func() {
		if !zoneCreated {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, _ = dnsClient.ManageZone(cleanupCtx, &agentv1.ManageZoneRequest{
			Zone:   zoneName,
			Action: agentv1.ZoneAction_ZONE_DELETE,
		})
	}()

	if err := runDNSManageZone(ctx, dnsClient, zoneName, agentv1.ZoneAction_ZONE_CREATE, "create DNS zone"); err != nil {
		return err
	}
	zoneCreated = true
	if err := waitForDNSZoneHealth(ctx, dnsClient, zoneName, true); err != nil {
		return fmt.Errorf("verify DNS zone create: %w", err)
	}
	fmt.Printf("dns-zone: created %s\n", zoneName)

	firstContent := "phpanel-smoke-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	updatedContent := firstContent + "-updated"
	if err := runDNSSyncZoneRecords(ctx, dnsClient, zoneName, []*agentv1.DNSRecord{{
		Name: "probe", Type: "TXT", Data: firstContent, Ttl: uint32(*ttlFlag), // #nosec G115 -- operator-supplied CLI flag with documented bounds
	}}, "sync initial DNS records"); err != nil {
		return err
	}
	if err := waitForDNSZoneHealth(ctx, dnsClient, zoneName, true); err != nil {
		return fmt.Errorf("verify DNS zone after initial record sync: %w", err)
	}
	fmt.Printf("dns-zone: synced initial TXT record in %s\n", zoneName)

	if err := runDNSSyncZoneRecords(ctx, dnsClient, zoneName, []*agentv1.DNSRecord{{
		Name: "probe", Type: "TXT", Data: updatedContent, Ttl: uint32(*ttlFlag), // #nosec G115 -- operator-supplied CLI flag with documented bounds
	}}, "sync updated DNS records"); err != nil {
		return err
	}
	if err := waitForDNSZoneHealth(ctx, dnsClient, zoneName, true); err != nil {
		return fmt.Errorf("verify DNS zone after updated record sync: %w", err)
	}
	fmt.Printf("dns-zone: updated TXT record in %s\n", zoneName)

	if err := runDNSManageZone(ctx, dnsClient, zoneName, agentv1.ZoneAction_ZONE_DELETE, "delete DNS zone"); err != nil {
		return err
	}
	zoneCreated = false
	if err := waitForDNSZoneHealth(ctx, dnsClient, zoneName, false); err != nil {
		return fmt.Errorf("verify DNS zone delete: %w", err)
	}
	fmt.Printf("dns-zone: deleted %s\n", zoneName)
	fmt.Println("DNS zone lifecycle smoke complete")
	return nil
}

func validateDNSZoneLifecycleSmokeName(name string) error {
	if !strings.HasPrefix(name, "phpanel-smoke-") || !strings.HasSuffix(name, ".test") {
		return fmt.Errorf("--zone must match phpanel-smoke-*.test")
	}
	if len(name) > 253 {
		return fmt.Errorf("--zone must be no longer than 253 bytes")
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 {
			return fmt.Errorf("--zone contains an invalid DNS label")
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
				continue
			}
			return fmt.Errorf("--zone may only contain lowercase ASCII letters, digits, hyphen, and dot")
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("--zone labels may not start or end with hyphen")
		}
	}
	return nil
}

func runDNSManageZone(ctx context.Context, dnsClient agentv1.DNSServiceClient, zone string, action agentv1.ZoneAction, label string) error {
	resp, err := dnsClient.ManageZone(ctx, &agentv1.ManageZoneRequest{Zone: zone, Action: action})
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if resp == nil || !resp.GetSuccess() {
		return fmt.Errorf("%s failed: %s", label, resp.GetMessage())
	}
	return nil
}

func runDNSSyncZoneRecords(ctx context.Context, dnsClient agentv1.DNSServiceClient, zone string, records []*agentv1.DNSRecord, label string) error {
	resp, err := dnsClient.SyncZoneRecords(ctx, &agentv1.SyncZoneRecordsRequest{Zone: zone, Records: records})
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if resp == nil || !resp.GetSuccess() {
		return fmt.Errorf("%s failed: %s", label, resp.GetMessage())
	}
	return nil
}

func waitForDNSZoneHealth(ctx context.Context, dnsClient agentv1.DNSServiceClient, zone string, wantPresent bool) error {
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	last := "zone health not checked"
	for {
		select {
		case <-deadline.Done():
			return fmt.Errorf("timed out waiting for DNS ZoneHealth: %s", last)
		default:
		}

		rpcCtx, rpcCancel := context.WithTimeout(deadline, 5*time.Second)
		health, err := dnsClient.ZoneHealth(rpcCtx, &agentv1.ZoneHealthRequest{})
		rpcCancel()
		if err == nil {
			_, present := zoneHealthForName(health.GetZones(), zone)
			if present == wantPresent {
				return nil
			}
			if wantPresent {
				last = "zone not present in ZoneHealth"
			} else {
				last = "zone still present in ZoneHealth"
			}
		} else {
			last = err.Error()
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("timed out waiting for DNS ZoneHealth: %s", last)
		case <-time.After(time.Second):
		}
	}
}

func runTenantLifecycleSmoke(args []string) error {
	fs := flag.NewFlagSet("tenant-lifecycle-smoke", flag.ContinueOnError)
	nodeFlag := fs.String("node-id", "", "bootstrapped target node UUID")
	ownerFlag := fs.String("owner-id", "", "owner/reseller UUID for the disposable account; defaults to first active owner")
	planFlag := fs.String("plan-id", "", "plan UUID for the disposable account; defaults to a temporary smoke plan")
	domainSuffix := fs.String("domain-suffix", "smoke.test", "domain suffix for the disposable tenant")
	usernamePrefix := fs.String("username-prefix", "phsmoke", "Linux-safe username prefix for the disposable tenant")
	keep := fs.Bool("keep", false, "leave the created tenant active and print release fixture exports")
	yes := fs.Bool("yes", false, "skip the interactive confirmation")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *nodeFlag == "" {
		return fmt.Errorf("--node-id <node-id> is required")
	}
	nodeID, err := uuid.Parse(*nodeFlag)
	if err != nil {
		return fmt.Errorf("parse node-id: %w", err)
	}

	var ownerID uuid.UUID
	if *ownerFlag != "" {
		ownerID, err = uuid.Parse(*ownerFlag)
		if err != nil {
			return fmt.Errorf("parse owner-id: %w", err)
		}
	}

	var planID uuid.UUID
	if *planFlag != "" {
		planID, err = uuid.Parse(*planFlag)
		if err != nil {
			return fmt.Errorf("parse plan-id: %w", err)
		}
	}

	if !*yes {
		fmt.Fprintf(os.Stderr, "About to create, update, suspend, activate, and terminate a disposable tenant on node %s.\n", nodeID)
		fmt.Fprintln(os.Stderr, "Continue? [y/N]")
		var resp string
		_, _ = fmt.Scanln(&resp)
		if resp != "y" && resp != "Y" {
			return fmt.Errorf("aborted")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	node, err := repo.NewNodeRepo(deps.db).FindByID(ctx, nodeID)
	if err != nil {
		return fmt.Errorf("lookup node: %w", err)
	}
	if node == nil {
		return fmt.Errorf("node %s not found", nodeID)
	}
	if node.AgentURL == "" {
		return fmt.Errorf("node %s has no agent_url", nodeID)
	}
	if node.BootstrappedAt == nil {
		return fmt.Errorf("node %s is not bootstrapped", nodeID)
	}

	if ownerID == uuid.Nil {
		ownerID, err = firstActiveOwnerID(ctx, deps.db)
		if err != nil {
			return err
		}
	}

	plans := repo.NewPlanRepo(deps.db)
	createdPlanID := uuid.Nil
	suffix := uuid.New().String()[:8]
	if planID == uuid.Nil {
		plan := smokePlan(ownerID, suffix)
		if err := plans.Create(ctx, plan); err != nil {
			return fmt.Errorf("create smoke plan: %w", err)
		}
		planID = plan.ID
		createdPlanID = plan.ID
	}

	events := service.NewEventDispatcher()
	accountSvc := service.NewAccountService(deps.db, nil, events)
	createdAccountID := uuid.Nil
	defer func() {
		cleanupTenantLifecycleSmoke(deps.db, accountSvc, plans, createdAccountID, createdPlanID)
	}()

	tlsCfg, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	client, err := agentclient.Dial(node.AgentURL, agentclient.DialOptions{TLSConfig: tlsCfg.ForNode(node.ID.String())})
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	accounts := repo.NewAccountRepo(deps.db)
	domains := repo.NewDomainRepo(deps.db)
	dnsZones := repo.NewDnsZoneRepo(deps.db)
	dnsRecords := repo.NewDnsRecordRepo(deps.db)
	nodes := repo.NewNodeRepo(deps.db)
	applyPusher := service.NewApplyChangePusher(deps.db, nil, tlsCfg)
	dnsHooks := service.RegisterDNSHooks(events,
		dnsZones,
		dnsRecords,
		domains,
		nodes,
		accounts,
		service.NewZoneCreator(deps.db),
	)
	hooks := service.NewAgentPushHooks(applyPusher, deps.db, deps.keyring, nil)
	hooks.WithSpawn(service.InlineSpawn(nil))
	mailDNS := service.NewMailDNSAutoConfig(
		applyPusher,
		domains,
		accounts,
		dnsZones,
		dnsRecords,
		nodes,
		events,
		nil,
		deps.cfg.PublicURL,
	)
	hooks.WithMailDNS(mailDNS)
	dnsHooks.WithMailDNS(mailDNS)
	dnsHooks.WithCAA(service.NewCAAService(deps.db, events))
	service.RegisterAgentPushHooks(events, hooks)

	users := repo.NewUserRepo(deps.db)

	username := *usernamePrefix + suffix
	domain := username + "." + *domainSuffix
	planPtr := planID
	account, user, err := accountSvc.CreateAccount(ctx, service.CreateAccountInput{
		Username:    username,
		Email:       username + "@" + *domainSuffix,
		Password:    uuid.NewString() + "Aa1!",
		DisplayName: "Release smoke " + suffix,
		PlanID:      &planPtr,
		NodeID:      &nodeID,
		ResellerID:  ownerID,
		MainDomain:  domain,
	})
	if err != nil {
		return fmt.Errorf("create account: %w", err)
	}
	createdAccountID = account.ID

	if err := waitForAgentTenantStatus(ctx, client, account.ID, models.StatusActive); err != nil {
		return fmt.Errorf("verify create: %w", err)
	}
	fmt.Printf("create: account %s active on node %s\n", account.ID, nodeID)
	if *keep {
		domainRow, err := repo.NewDomainRepo(deps.db).FindByName(ctx, domain)
		if err != nil {
			return fmt.Errorf("lookup smoke domain: %w", err)
		}
		if domainRow == nil {
			return fmt.Errorf("lookup smoke domain: %s not found", domain)
		}
		createdAccountID = uuid.Nil
		createdPlanID = uuid.Nil
		fmt.Printf("export PHPANEL_SMOKE_ACCOUNT_ID=%q\n", account.ID.String())
		fmt.Printf("export PHPANEL_SMOKE_DOMAIN_ID=%q\n", domainRow.ID.String())
		fmt.Printf("export PHPANEL_SMOKE_DOMAIN=%q\n", domainRow.Name)
		fmt.Printf("export PHPANEL_SMOKE_USERNAME=%q\n", username)
		fmt.Println("tenant fixture smoke complete")
		return nil
	}

	accountID := account.ID
	account, err = accounts.FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("reload smoke account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("reload smoke account: account %s not found", accountID)
	}
	user, err = users.FindByID(ctx, user.ID)
	if err != nil {
		return fmt.Errorf("reload smoke user: %w", err)
	}
	if user == nil {
		return fmt.Errorf("reload smoke user: user not found")
	}

	user.DisplayName = "Release smoke updated " + suffix
	if err := users.Update(ctx, user); err != nil {
		return fmt.Errorf("update smoke user: %w", err)
	}
	maxDomains := 2
	account.OverrideMaxDomains = &maxDomains
	if err := accounts.Update(ctx, account); err != nil {
		return fmt.Errorf("update smoke account: %w", err)
	}
	events.Emit(ctx, service.Event{
		Type:      service.EventAccountUpdated,
		AccountID: account.ID,
		Account:   account,
		User:      user,
	})
	if err := waitForAgentTenantStatus(ctx, client, account.ID, models.StatusActive); err != nil {
		return fmt.Errorf("verify update: %w", err)
	}
	fmt.Printf("update: account %s pushed\n", account.ID)

	if err := accountSvc.SuspendAccount(ctx, account.ID); err != nil {
		return fmt.Errorf("suspend account: %w", err)
	}
	if err := waitForAgentTenantStatus(ctx, client, account.ID, models.StatusSuspended); err != nil {
		return fmt.Errorf("verify suspend: %w", err)
	}
	fmt.Printf("suspend: account %s suspended\n", account.ID)

	if err := accountSvc.ActivateAccount(ctx, account.ID); err != nil {
		return fmt.Errorf("activate account: %w", err)
	}
	if err := waitForAgentTenantStatus(ctx, client, account.ID, models.StatusActive); err != nil {
		return fmt.Errorf("verify activate: %w", err)
	}
	fmt.Printf("activate: account %s active\n", account.ID)

	if err := accountSvc.TerminateAccount(ctx, account.ID); err != nil {
		return fmt.Errorf("terminate account: %w", err)
	}
	if err := waitForAgentTenantDeleted(ctx, client, account.ID); err != nil {
		return fmt.Errorf("verify terminate: %w", err)
	}
	fmt.Printf("terminate: account %s removed from agent\n", account.ID)

	if createdPlanID != uuid.Nil {
		if err := clearDeletedAccountPlan(ctx, deps.db, createdAccountID, createdPlanID); err != nil {
			return fmt.Errorf("clear smoke account plan: %w", err)
		}
		if err := plans.Delete(ctx, createdPlanID); err != nil {
			return fmt.Errorf("delete smoke plan: %w", err)
		}
		createdPlanID = uuid.Nil
	}
	fmt.Println("tenant lifecycle smoke complete")
	return nil
}

func firstActiveOwnerID(ctx context.Context, database *sql.DB) (uuid.UUID, error) {
	var id uuid.UUID
	err := database.QueryRowContext(ctx,
		`SELECT id FROM users WHERE role = $1 AND status = $2 ORDER BY created_at LIMIT 1`,
		models.RoleOwner, models.StatusActive,
	).Scan(&id)
	if err == sql.ErrNoRows {
		return uuid.Nil, fmt.Errorf("no active owner user found; pass --owner-id")
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("lookup owner user: %w", err)
	}
	return id, nil
}

func smokePlan(ownerID uuid.UUID, suffix string) *models.Plan {
	createdBy := ownerID
	return &models.Plan{
		Name:                "release-smoke-" + suffix,
		Description:         "Temporary plan created by phpanelctl tenant-lifecycle-smoke",
		DiskSpaceMB:         1024,
		BandwidthMB:         1024,
		MemoryMB:            256,
		CPUCores:            1,
		MaxDomains:          2,
		MaxSubdomains:       2,
		MaxParkedDomains:    1,
		MaxEmailAccounts:    1,
		MaxEmailForwarders:  1,
		MaxEmailLists:       0,
		EmailQuotaMB:        128,
		OutboundMailPerHour: 25,
		MaxDatabases:        1,
		MaxDatabaseUsers:    1,
		AppsEnabled:         []string{},
		CPULimit:            100,
		PmemMB:              256,
		VmemMB:              512,
		MaxEntryProcs:       10,
		Nproc:               32,
		IOLimit:             1024,
		IOPSLimit:           256,
		InodesSoft:          10000,
		InodesHard:          20000,
		CreatedBy:           &createdBy,
	}
}

func cleanupTenantLifecycleSmoke(database *sql.DB, accountSvc *service.AccountService, plans *repo.PlanRepo, accountID, planID uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if accountID != uuid.Nil {
		_ = accountSvc.TerminateAccount(ctx, accountID)
	}
	if planID != uuid.Nil {
		_ = clearDeletedAccountPlan(ctx, database, accountID, planID)
		_ = plans.Delete(ctx, planID)
	}
}

func clearDeletedAccountPlan(ctx context.Context, database *sql.DB, accountID, planID uuid.UUID) error {
	if accountID == uuid.Nil || planID == uuid.Nil {
		return nil
	}
	_, err := database.ExecContext(ctx,
		`UPDATE accounts SET plan_id = NULL, updated_at = NOW() WHERE id = $1 AND plan_id = $2 AND status = $3`,
		accountID, planID, models.StatusDeleted,
	)
	return err
}

func waitForAgentTenantStatus(ctx context.Context, client *agentclient.Client, accountID uuid.UUID, want string) error {
	deadline, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var last string
	for {
		rpcCtx, rpcCancel := context.WithTimeout(deadline, 5*time.Second)
		resp, err := client.GetResource(rpcCtx, accountID.String(), "tenant", accountID.String())
		rpcCancel()
		if err == nil {
			tenant := resp.GetTenant()
			if tenant != nil && tenant.GetStatus() == want {
				return nil
			}
			if tenant == nil {
				last = "agent returned non-tenant resource"
			} else {
				last = fmt.Sprintf("agent status %q", tenant.GetStatus())
			}
		} else {
			last = err.Error()
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("tenant %s did not reach status %q: %s", accountID, want, last)
		case <-time.After(time.Second):
		}
	}
}

func waitForAgentTenantDeleted(ctx context.Context, client *agentclient.Client, accountID uuid.UUID) error {
	deadline, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	var last string
	for {
		rpcCtx, rpcCancel := context.WithTimeout(deadline, 5*time.Second)
		_, err := client.GetResource(rpcCtx, accountID.String(), "tenant", accountID.String())
		rpcCancel()
		if grpcstatus.Code(err) == codes.NotFound {
			return nil
		}
		if err == nil {
			last = "tenant still exists"
		} else {
			last = err.Error()
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("tenant %s was not deleted from agent: %s", accountID, last)
		case <-time.After(time.Second):
		}
	}
}

func runRevoke(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("revoke requires exactly one argument: <node-id>")
	}
	nodeID, err := uuid.Parse(args[0])
	if err != nil {
		return fmt.Errorf("parse node-id: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	nodes := repo.NewNodeRepo(deps.db)
	if err := nodes.Revoke(ctx, nodeID, time.Now().UTC()); err != nil {
		return fmt.Errorf("revoke: %w", err)
	}
	fmt.Printf("Node %s revoked. New mTLS connections from this node will be refused.\n", nodeID)
	return nil
}

func runUnrevoke(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("unrevoke requires exactly one argument: <node-id>")
	}
	nodeID, err := uuid.Parse(args[0])
	if err != nil {
		return fmt.Errorf("parse node-id: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	nodes := repo.NewNodeRepo(deps.db)
	if err := nodes.Unrevoke(ctx, nodeID); err != nil {
		return fmt.Errorf("unrevoke: %w", err)
	}
	fmt.Printf("Node %s unrevoked. New mTLS connections from this node are accepted again.\n", nodeID)
	return nil
}

// runRotateEncryptionKey re-encrypts every column protected by
// ENCRYPTION_KEY from --old-key to --new-key under a single
// serializable transaction.
//
// Why both keys are flag arguments and not env-derived:
//
//   - The old key MUST already be loaded somewhere (otherwise the
//     panel could not be running) but the new key is brand-new and
//     should not be silently re-read from a partially-edited env
//     file. Flags force the operator to type both keys explicitly,
//     which doubles as the "I know what I am doing" gate.
//
//   - Some operators run the rotation from a different shell than
//     the panel; ENCRYPTION_KEY in their interactive env may be
//     stale or unset.
//
// SAFETY: the panel binary must be stopped before this runs. See
// the package-level RotateEncryptionKey docstring or
// docs/secret-rotation.md.
func runRotateEncryptionKey(args []string) error {
	fs := flag.NewFlagSet("rotate-encryption-key", flag.ContinueOnError)
	oldKey := fs.String("old-key", "", "current ENCRYPTION_KEY (64 hex chars)")
	newKey := fs.String("new-key", "", "replacement ENCRYPTION_KEY (64 hex chars)")
	yes := fs.Bool("yes", false, "skip the interactive confirmation prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *oldKey == "" || *newKey == "" {
		return fmt.Errorf("both --old-key and --new-key are required")
	}

	cfg := config.Load()
	if cfg.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	// Cross-check: if ENCRYPTION_KEY is set in the operator's env,
	// it had better match --old-key. A mismatch almost certainly
	// means the operator is about to rotate against the wrong
	// database. We refuse rather than letting them learn this from
	// the inevitable decrypt-failure error mid-rotation.
	if cfg.EncryptionKey != "" && cfg.EncryptionKey != *oldKey {
		return fmt.Errorf("ENCRYPTION_KEY env var does not match --old-key; refusing to proceed")
	}

	if !*yes {
		fmt.Fprintln(os.Stderr, "About to re-encrypt every protected column in the database.")
		fmt.Fprintln(os.Stderr, "The panel binary MUST be stopped right now. Continue? [y/N]")
		var resp string
		_, _ = fmt.Scanln(&resp)
		if resp != "y" && resp != "Y" {
			return fmt.Errorf("aborted")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	database, err := db.Connect(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer func() { _ = database.Close() }()

	stats, err := crypto.RotateEncryptionKey(ctx, database, *oldKey, *newKey)
	if err != nil {
		return fmt.Errorf("rotate: %w", err)
	}

	fmt.Println("Rotation complete. Row counts:")
	for _, s := range stats {
		fmt.Printf("  %-18s %d row(s)\n", s.Table+":", s.Rotated)
	}
	fmt.Println()
	fmt.Println("Next steps:")
	fmt.Println("  1. Update ENCRYPTION_KEY in /etc/phpanel/panel.env (or your secret store).")
	fmt.Println("  2. Start the panel back up.")
	fmt.Println("  3. Verify a known encrypted resource (e.g. a provider) loads in the admin UI.")
	fmt.Println("  4. Securely destroy the old key.")
	return nil
}

// runMigrateAccount delegates to the same migration service used by
// the admin API: suspend the tenant, take a source snapshot, create
// the tenant on the destination, restore that snapshot there, move
// panel ownership, reactivate when appropriate, and deprovision the
// source. Source and destination must have compatible backup configs
// pointing at the same restic repository.
func runMigrateAccount(args []string) error {
	fs := flag.NewFlagSet("migrate-account", flag.ContinueOnError)
	toNodeFlag := fs.String("to-node", "", "destination node UUID")
	yes := fs.Bool("yes", false, "skip the interactive confirmation")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("migrate-account requires exactly one positional argument: <account-id>")
	}
	accountID, err := uuid.Parse(fs.Arg(0))
	if err != nil {
		return fmt.Errorf("parse account-id: %w", err)
	}
	if *toNodeFlag == "" {
		return fmt.Errorf("--to-node <node-id> is required")
	}
	destID, err := uuid.Parse(*toNodeFlag)
	if err != nil {
		return fmt.Errorf("parse to-node: %w", err)
	}

	// Lookups and setup only; the migration itself gets its own context below.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = deps.db.Close() }()

	accountRepo := repo.NewAccountRepo(deps.db)
	nodeRepo := repo.NewNodeRepo(deps.db)

	account, err := accountRepo.FindByID(ctx, accountID)
	if err != nil {
		return fmt.Errorf("lookup account: %w", err)
	}
	if account == nil {
		return fmt.Errorf("account %s not found", accountID)
	}
	if account.NodeID == nil {
		return fmt.Errorf("account %s has no source node — use the admin SPA to assign one first", accountID)
	}
	if *account.NodeID == destID {
		return fmt.Errorf("account is already on node %s", destID)
	}

	dest, err := nodeRepo.FindByID(ctx, destID)
	if err != nil {
		return fmt.Errorf("lookup dest node: %w", err)
	}
	if dest == nil || dest.AgentURL == "" {
		return fmt.Errorf("dest node %s missing or has no agent_url", destID)
	}

	sourceNodeID := *account.NodeID
	if !*yes {
		fmt.Fprintf(os.Stderr, "About to migrate account %s\n  source node: %s\n  dest   node: %s (%s)\n",
			accountID, sourceNodeID, destID, dest.Name)
		fmt.Fprintln(os.Stderr, "The migration will use a fresh restic snapshot; source and destination backup configs must share the same repository.")
		fmt.Fprintln(os.Stderr, "Continue? [y/N]")
		var resp string
		_, _ = fmt.Scanln(&resp)
		if resp != "y" && resp != "Y" {
			return fmt.Errorf("aborted")
		}
	}

	agentDialTLS, err := deps.ca.AgentNodeTLS(ctx, ca.SplitSANs(deps.cfg.GRPCServerAddrs))
	if err != nil {
		return fmt.Errorf("build agent client TLS config: %w", err)
	}
	events, applyPusher, err := agentEventDispatcherWithPusher(ctx, deps, repo.NewDomainRepo(deps.db))
	if err != nil {
		return err
	}

	backupConfigs := repo.NewBackupConfigRepo(deps.db, deps.keyring)
	backupSvc := service.NewBackupService(deps.db, nil, agentDialTLS, backupConfigs)
	nodePush := service.NewNodePushService(deps.db, deps.keyring, events).WithPusher(applyPusher)
	migrationSvc := service.NewTenantMigrationService(
		deps.db,
		backupConfigs,
		backupSvc,
		nodePush,
		service.NewAccountService(deps.db, service.NewNodeProvisionService(deps.db), events),
		events,
		nil,
	).WithDNSSEC(applyPusher).WithHeartbeatStaleAfter(deps.cfg.HeartbeatStaleAfter)
	// The move lasts as long as a snapshot plus a full restore. Ctrl-C or
	// SIGTERM cancels it and the migration still rolls back before the
	// command returns. Agent pushes run inline: the process exits when the
	// migration returns, which would kill pushes left in goroutines.
	runCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	runCtx, cancelRun := context.WithTimeout(runCtx, service.AccountMigrationJobTimeout)
	defer cancelRun()
	runCtx, pushResult := service.SynchronousAgentPushes(runCtx)
	migration, err := migrationSvc.MigrateAccount(runCtx, service.TenantMigrationInput{AccountID: accountID, ToNodeID: destID})
	err = errors.Join(err, pushResult())
	if err != nil {
		if migration != nil && migration.Status == models.AccountMigrationStatusSuccess {
			return fmt.Errorf("migration %s completed but DNS or agent synchronization failed: %w", migration.ID, err)
		}
		if migration != nil {
			return fmt.Errorf("migration %s failed at %s: %w", migration.ID, migration.Phase, err)
		}
		return err
	}

	fmt.Printf("Account %s migrated:\n", accountID)
	fmt.Printf("  migration: %s\n", migration.ID)
	fmt.Printf("  source:    %s\n", sourceNodeID)
	fmt.Printf("  dest:      %s (%s)\n", destID, dest.Name)
	if migration.BackupID != nil {
		fmt.Printf("  backup:    %s\n", *migration.BackupID)
	}
	return nil
}

// runImportCpanel parses a cPanel transfer archive and, by default,
// prints the migration plan it maps into PH Panel without touching the
// panel database or an agent. With --apply it creates the account and
// its resources (domains, subdomains, databases, mailboxes, forwarders)
// and emits the agent push events, returning the generated credentials.
// With --transfer-data it uploads the archive to the owning node, which
// extracts document roots and imports database dumps and mailbox Maildirs.
func runImportCpanel(args []string) error {
	fs := flag.NewFlagSet("import-cpanel", flag.ContinueOnError)
	archive := fs.String("archive", "", "path to a cPanel transfer archive (cpmove-USER.tar.gz)")
	asJSON := fs.Bool("json", false, "emit JSON instead of a human-readable summary")
	apply := fs.Bool("apply", false, "create the account and its resources (default is inspect-only)")
	transferData := fs.Bool("transfer-data", false, "upload the archive to the account's node to restore files, databases, and Maildirs")
	resellerFlag := fs.String("reseller-id", "", "owning reseller/operator UUID (required with --apply)")
	nodeFlag := fs.String("node-id", "", "hosting node UUID (optional; auto-placed when omitted)")
	planFlag := fs.String("plan-id", "", "PH Panel plan UUID to assign (optional)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("import-cpanel takes no positional arguments")
	}
	if *archive == "" {
		return fmt.Errorf("--archive <cpmove-USER.tar.gz> is required")
	}

	f, err := os.Open(*archive) // #nosec G304 -- operator-supplied path to their own backup archive
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close() //nolint:errcheck

	plan, err := cpanel.Parse(f)
	if err != nil {
		return fmt.Errorf("parse archive: %w", err)
	}

	// Inspect-only: parse and print, no panel database or agent.
	if !*apply && !*transferData {
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			return enc.Encode(plan)
		}
		printCpanelPlan(plan)
		return nil
	}

	// The operator runs phpanelctl on the panel host, so the domains it
	// imports are as trusted as an owner-run import's.
	opts := cpanel.ImportOptions{Apply: *apply, TrustDomains: true}
	if *apply {
		if *resellerFlag == "" {
			return fmt.Errorf("--reseller-id <uuid> is required with --apply")
		}
		resellerID, err := uuid.Parse(*resellerFlag)
		if err != nil {
			return fmt.Errorf("parse reseller-id: %w", err)
		}
		opts.ResellerID = resellerID
		if *nodeFlag != "" {
			nodeID, err := uuid.Parse(*nodeFlag)
			if err != nil {
				return fmt.Errorf("parse node-id: %w", err)
			}
			opts.NodeID = &nodeID
		}
		if *planFlag != "" {
			planID, err := uuid.Parse(*planFlag)
			if err != nil {
				return fmt.Errorf("parse plan-id: %w", err)
			}
			opts.PlanID = &planID
		}
	}

	ctx := context.Background()
	deps, err := openDeps(ctx)
	if err != nil {
		return err
	}
	defer deps.db.Close() //nolint:errcheck

	events, pusher, err := agentEventDispatcherWithPusher(ctx, deps, repo.NewDomainRepo(deps.db))
	if err != nil {
		return err
	}
	importer := cpanel.NewImporter(deps.db, events, service.NewDomainNamePolicy(deps.db, deps.cfg.PanelHostnames())).WithKeyring(deps.keyring)

	var importResult *cpanel.ImportResult
	if *apply {
		result, err := importer.Import(ctx, plan, opts)
		if err != nil {
			if result != nil {
				if printErr := printImportOutcome(result, false, *asJSON); printErr != nil {
					return errors.Join(err, fmt.Errorf("write partial import result: %w", printErr))
				}
			}
			return err
		}
		importResult = result
		if !*transferData || !*asJSON {
			if err := printImportOutcome(result, true, *asJSON); err != nil {
				return err
			}
		}
	}

	if *transferData {
		transfer, err := transferViaAgent(ctx, deps.db, pusher, *archive, plan, importResult)
		if err != nil {
			if *asJSON && importResult != nil {
				if printErr := printImportTransferOutcome(importResult, transfer, true); printErr != nil {
					return errors.Join(err, fmt.Errorf("write import and transfer result: %w", printErr))
				}
			} else if transfer != nil {
				if printErr := printTransferOutcome(transfer, *asJSON); printErr != nil {
					return errors.Join(err, fmt.Errorf("write transfer result: %w", printErr))
				}
			}
			return err
		}
		if *asJSON && importResult != nil {
			return printImportTransferOutcome(importResult, transfer, true)
		} else {
			return printTransferOutcome(transfer, *asJSON)
		}
	}
	return nil
}

func printImportOutcome(result *cpanel.ImportResult, applied, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	printImportResult(result, applied)
	return nil
}

func printTransferOutcome(result *cpanel.TransferOutcome, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	printTransferResult(result)
	return nil
}

func printImportTransferOutcome(importResult *cpanel.ImportResult, transferResult *cpanel.TransferOutcome, asJSON bool) error {
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Import   *cpanel.ImportResult    `json:"import"`
			Transfer *cpanel.TransferOutcome `json:"transfer,omitempty"`
		}{
			Import:   importResult,
			Transfer: transferResult,
		})
	}
	printImportResult(importResult, true)
	if transferResult != nil {
		printTransferResult(transferResult)
	}
	return nil
}

func printTransferResult(res *cpanel.TransferOutcome) {
	fmt.Println("cPanel data transfer")
	for _, a := range res.Actions {
		fmt.Printf("  [%s] %s %s %s\n", a.Status, a.Kind, a.Name, a.Detail)
	}
	// Problems are printed apart from the action list because the node does
	// not stop on a bad resource: one failed dump must not strand an otherwise
	// migrated account, so the operator needs the short list of what to look at.
	for _, p := range res.Problems {
		fmt.Printf("  needs attention: %s\n", p)
	}
}

// transferViaAgent hands the archive to the destination node and lets the node
// apply it. The panel no longer reads document roots, dumps and Maildirs out
// of the archive to stream each through itself: the archive crosses once, and
// a database dump is no longer capped at the ~4 MiB a unary RPC could carry.
//
// A transfer-only retry resolves the existing account and recovers its current
// database credentials from the owning agent without reprovisioning it.
func transferViaAgent(
	ctx context.Context,
	db *sql.DB,
	pusher *service.ApplyChangePusher,
	archivePath string,
	plan *cpanel.MigrationPlan,
	importResult *cpanel.ImportResult,
) (*cpanel.TransferOutcome, error) {
	if plan == nil || strings.TrimSpace(plan.Username) == "" {
		return nil, fmt.Errorf("data transfer needs a plan with a username")
	}
	user, err := repo.NewUserRepo(db).FindByUsername(ctx, plan.Username)
	if err != nil {
		return nil, fmt.Errorf("look up transfer username: %w", err)
	}
	if user == nil {
		return nil, fmt.Errorf("account %q not found; provision it with --apply first", plan.Username)
	}
	account, err := repo.NewAccountRepo(db).FindByUserID(ctx, user.ID)
	if err != nil {
		return nil, fmt.Errorf("look up the transfer account: %w", err)
	}
	if account == nil {
		return nil, fmt.Errorf("account %q has no provisioned account record", plan.Username)
	}
	accountID := account.ID
	if importResult != nil && (importResult.AccountID == nil || *importResult.AccountID != accountID) {
		return nil, fmt.Errorf("import result does not match the transfer account")
	}
	if account.NodeID == nil {
		return nil, fmt.Errorf("account %s has no node, so there is nowhere to send the archive", accountID)
	}

	client, err := pusher.FilesClient(ctx, *account.NodeID)
	if err != nil {
		return nil, fmt.Errorf("dial the destination node's agent: %w", err)
	}
	defer client.Close() //nolint:errcheck
	creds := databaseCredentialsFromImport(importResult)
	if importResult == nil {
		creds, err = cpanel.LoadDatabaseCredentials(ctx, client.Databases(), accountID.String(), plan.Databases)
		if err != nil {
			return nil, err
		}
	}

	file, err := os.Open(archivePath) // #nosec G304 -- operator-supplied path to their own backup archive
	if err != nil {
		return nil, fmt.Errorf("open the archive: %w", err)
	}
	defer file.Close() //nolint:errcheck

	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("size the archive: %w", err)
	}

	return cpanel.TransferArchive(ctx, client.Migration(), cpanel.TransferRequest{
		TenantID:    accountID.String(),
		Archive:     file,
		Size:        info.Size(),
		Plan:        plan,
		Credentials: creds,
		StaticSites: cpanel.AccountStaticSites(db),
	})
}

// databaseCredentialsFromImport pairs each migrated database with what the
// importer minted for it, so the node imports the dump under credentials that
// exist on this fleet rather than the source's.
func databaseCredentialsFromImport(res *cpanel.ImportResult) map[string]cpanel.DatabaseCredential {
	creds := map[string]cpanel.DatabaseCredential{}
	if res == nil {
		return creds
	}
	for _, c := range res.Credentials {
		if c.Kind != "database" {
			continue
		}
		creds[c.Identity] = cpanel.DatabaseCredential{Username: c.Identity, Password: c.Password}
	}
	return creds
}

func printImportResult(res *cpanel.ImportResult, applied bool) {
	if applied {
		fmt.Println("cPanel import applied")
	} else {
		fmt.Println("cPanel import (partial — see error)")
	}
	if res.AccountID != nil {
		fmt.Printf("  account id: %s\n", *res.AccountID)
	}
	fmt.Printf("  created: %d  updated: %d  skipped: %d  errors: %d\n", res.Summary["create"], res.Summary["update"], res.Summary["skip"], res.Summary["error"])
	for _, a := range res.Actions {
		detail := a.Detail
		if detail != "" {
			detail = " (" + detail + ")"
		}
		fmt.Printf("    %-7s %-14s %s%s\n", a.Status, a.Kind, a.Name, detail)
	}
	if len(res.Credentials) > 0 {
		fmt.Println("\n  generated credentials (shown once — store them now):")
		for _, c := range res.Credentials {
			fmt.Printf("    %-14s %-40s %s\n", c.Kind, c.Identity, c.Password)
		}
	}
	if len(res.Warnings) > 0 {
		fmt.Println("\n  warnings:")
		for _, w := range res.Warnings {
			fmt.Printf("    - %s\n", w)
		}
	}
}

func printCpanelPlan(plan *cpanel.MigrationPlan) {
	fmt.Println("cPanel migration plan (dry-run — nothing was created)")
	fmt.Printf("  account:  %s\n", plan.Username)
	fmt.Printf("  main:     %s\n", plan.MainDomain)
	if plan.Plan != "" {
		fmt.Printf("  plan:     %s\n", plan.Plan)
	}
	if plan.ContactEmail != "" {
		fmt.Printf("  contact:  %s\n", plan.ContactEmail)
	}

	fmt.Printf("\n  domains (%d):\n", len(plan.Domains))
	for _, d := range plan.Domains {
		root := d.DocumentRoot
		if root == "" {
			root = "-"
		}
		fmt.Printf("    %-8s %-32s %s\n", d.Type, d.Name, root)
	}

	fmt.Printf("\n  databases (%d): %s\n", len(plan.Databases), joinDBNames(plan.Databases))
	fmt.Printf("  database users (%d):\n", len(plan.DatabaseUsers))
	for _, u := range plan.DatabaseUsers {
		grants := "-"
		if len(u.Databases) > 0 {
			grants = strings.Join(u.Databases, ", ")
		}
		fmt.Printf("    %-24s grants: %s\n", u.Username, grants)
	}

	fmt.Printf("\n  email accounts (%d):\n", len(plan.EmailAccounts))
	for _, e := range plan.EmailAccounts {
		quota := "unlimited"
		if e.QuotaMB > 0 {
			quota = fmt.Sprintf("%d MB", e.QuotaMB)
		}
		fmt.Printf("    %-40s %s\n", e.Address, quota)
	}

	fmt.Printf("\n  forwarders (%d):\n", len(plan.Forwarders))
	for _, fwd := range plan.Forwarders {
		fmt.Printf("    %-40s -> %s\n", fwd.Source, fwd.Destination)
	}

	fmt.Printf("\n  dns zones (%d): %s\n", len(plan.DNSZones), strings.Join(plan.DNSZones, ", "))
	fmt.Printf("  dns records parsed: %d\n", len(plan.DNSRecords))

	if len(plan.Htaccess) > 0 {
		fmt.Printf("\n  .htaccess rules (%d):\n", len(plan.Htaccess))
		for _, f := range plan.Htaccess {
			at := f.File
			if f.Line > 0 {
				at = fmt.Sprintf("%s:%d", f.File, f.Line)
			}
			fmt.Printf("    %-24s %-11s %-40s %s\n", f.Domain, f.Status, at, cpanel.HtaccessFeatureText(f.Feature))
		}
	}

	if len(plan.Warnings) > 0 {
		fmt.Printf("\n  warnings (%d):\n", len(plan.Warnings))
		for _, w := range plan.Warnings {
			fmt.Printf("    - %s\n", w)
		}
	}
}

func joinDBNames(dbs []cpanel.DatabaseEntry) string {
	names := make([]string, 0, len(dbs))
	for _, d := range dbs {
		names = append(names, d.Name)
	}
	return strings.Join(names, ", ")
}

package config

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/cryptobox"
)

const validEncryptionKey = "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"

// setBaseEnv clears the new config vars so each test starts from a known
// baseline.
func setBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "")
	t.Setenv("ENCRYPTION_KEY", "")
	t.Setenv("ENCRYPTION_KEY_PREVIOUS", "")
	t.Setenv("CORE_API_URL", "")
	t.Setenv("CORE_SERVICE_TOKEN", "")
	t.Setenv("SMTP_IMPLICIT_TLS", "")
	t.Setenv("INSECURE_TLS", "")
	t.Setenv("MAIL_ROOT_CA_FILE", "")
	t.Setenv("MAIL_TLS_SERVER_NAME", "")
	t.Setenv("WEBMAIL_DATA_DIR", "")
	t.Setenv("WEBMAIL_THEMES_DIR", "")
	t.Setenv("PANEL_ORIGIN", "")
	t.Setenv("TRUSTED_PROXY_CIDRS", "")
	t.Setenv("WEBMAIL_AGENT_DAV_URL", "")
	t.Setenv("WEBMAIL_AGENT_DAV_INSECURE_TLS", "")
	t.Setenv("WEBMAIL_AGENT_DAV_ROOT_CA_FILE", "")
	t.Setenv("WEBMAIL_AGENT_DAV_TLS_SERVER_NAME", "")
	t.Setenv("WEBMAIL_AGENT_GRPC_URL", "")
	t.Setenv("WEBMAIL_AGENT_GRPC_INSECURE_TLS", "")
	t.Setenv("WEBMAIL_AGENT_GRPC_TEST_INSECURE", "")
	unsetEnv(t, "WEBMAIL_INDEX_TAILER_POLL_INTERVAL")
	unsetEnv(t, "WEBMAIL_INDEX_TAILER_SETTLE_WINDOW")
	unsetEnv(t, "WEBMAIL_INDEX_TAILER_BATCH_SIZE")
	unsetEnv(t, "WEBMAIL_INDEX_SNAPSHOT_POLL_INTERVAL")
	unsetEnv(t, "WEBMAIL_INDEX_SNAPSHOT_CONCURRENCY")
	unsetEnv(t, "WEBMAIL_METRICS_LISTEN")
}

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	old, existed := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if existed {
			_ = os.Setenv(key, old)
			return
		}
		_ = os.Unsetenv(key)
	})
}

func setValidRequiredEnv(t *testing.T) {
	t.Helper()
	setBaseEnv(t)
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost/wm")
	t.Setenv("ENCRYPTION_KEY", validEncryptionKey)
	// Agent DAV is the only canonical CalDAV/CardDAV store, so tests
	// that exercise unrelated config knobs should still construct a
	// valid Config. Tests that probe agent-URL validation override
	// this with t.Setenv to a more interesting value.
	t.Setenv("WEBMAIL_AGENT_DAV_URL", "https://agent.example.org:8843")
}

func TestLoad_Defaults(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("ENCRYPTION_KEY", "")
	cfg, err := Load()
	if err == nil {
		t.Fatal("expected error when DATABASE_URL is empty")
	}
	_ = cfg
}

func TestLoad_RequiresEncryptionKey(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("DATABASE_URL", "postgres://x@localhost/y")
	t.Setenv("ENCRYPTION_KEY", "")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when ENCRYPTION_KEY is empty")
	}
}

func TestLoad_TLSDefaultsFailClosed(t *testing.T) {
	setValidRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.InsecureTLS || cfg.AgentDAVInsecureTLS {
		t.Fatalf("TLS verification disabled by default: mail=%t dav=%t", cfg.InsecureTLS, cfg.AgentDAVInsecureTLS)
	}
	if cfg.MailRootCAFile != "" || cfg.AgentDAVRootCAFile != "" {
		t.Fatalf("unexpected default CA paths: mail=%q dav=%q", cfg.MailRootCAFile, cfg.AgentDAVRootCAFile)
	}
	if cfg.MailTLSServerName != "" || cfg.AgentDAVTLSServerName != "" {
		t.Fatalf("unexpected default TLS server names: mail=%q dav=%q", cfg.MailTLSServerName, cfg.AgentDAVTLSServerName)
	}
}

func TestLoad_RejectsShortEncryptionKey(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("DATABASE_URL", "postgres://x@localhost/y")
	t.Setenv("ENCRYPTION_KEY", "deadbeef")
	if _, err := Load(); err == nil {
		t.Fatal("expected error when ENCRYPTION_KEY is not 64 hex chars")
	}
}

func TestLoad_RejectsNonHexEncryptionKey(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("DATABASE_URL", "postgres://x@localhost/y")
	raw := validEncryptionKey[:16] + "z" + validEncryptionKey[17:]
	t.Setenv("ENCRYPTION_KEY", raw)
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when ENCRYPTION_KEY contains non-hex characters")
	}
	if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "z") {
		t.Fatalf("encryption key leaked in error: %q", err.Error())
	}
}

func TestLoad_RejectsInvalidDatabaseURLWithoutLeakingValue(t *testing.T) {
	setBaseEnv(t)
	raw := "mysql://user:secret@localhost/wm"
	t.Setenv("DATABASE_URL", raw)
	t.Setenv("ENCRYPTION_KEY", validEncryptionKey)
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when DATABASE_URL is not a postgres URL")
	}
	if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("database URL leaked in error: %q", err.Error())
	}
}

func TestLoad_RejectsDatabaseURLFragmentWithoutLeakingValue(t *testing.T) {
	setBaseEnv(t)
	raw := "postgres://user:secret@localhost/wm#fragment"
	t.Setenv("DATABASE_URL", raw)
	t.Setenv("ENCRYPTION_KEY", validEncryptionKey)
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when DATABASE_URL contains a fragment")
	}
	if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("database URL leaked in error: %q", err.Error())
	}
}

func TestLoad_PopulatesAllFields(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("DATABASE_URL", "postgres://u:p@localhost/wm")
	t.Setenv("ENCRYPTION_KEY", validEncryptionKey)
	t.Setenv("WEBMAIL_DATA_DIR", "/srv/webmail/data")
	t.Setenv("WEBMAIL_THEMES_DIR", "/srv/webmail/themes///")
	t.Setenv("PANEL_ORIGIN", "https://panel.example.com")
	t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.0/8,127.0.0.1/32")
	t.Setenv("WEBMAIL_AGENT_DAV_URL", "https://agent.example.org:8843")
	t.Setenv("WEBMAIL_AGENT_DAV_INSECURE_TLS", "true")
	t.Setenv("WEBMAIL_AGENT_GRPC_TEST_INSECURE", "true")
	t.Setenv("WEBMAIL_METRICS_LISTEN", "127.0.0.1:9178")
	t.Setenv("WEBMAIL_INDEX_TAILER_POLL_INTERVAL", "750ms")
	t.Setenv("WEBMAIL_INDEX_TAILER_SETTLE_WINDOW", "3s")
	t.Setenv("WEBMAIL_INDEX_TAILER_BATCH_SIZE", "250")
	t.Setenv("WEBMAIL_INDEX_SNAPSHOT_POLL_INTERVAL", "10s")
	t.Setenv("WEBMAIL_INDEX_SNAPSHOT_CONCURRENCY", "6")
	t.Setenv("CORE_SERVICE_TOKEN", "core-token")
	t.Setenv("SMTP_IMPLICIT_TLS", "true")
	t.Setenv("MAIL_ROOT_CA_FILE", " /etc/phpanel/mail-ca.pem ")
	t.Setenv("WEBMAIL_AGENT_DAV_ROOT_CA_FILE", " /etc/phpanel/agent-ca.pem ")
	t.Setenv("MAIL_TLS_SERVER_NAME", " Mail.Example.COM. ")
	t.Setenv("WEBMAIL_AGENT_DAV_TLS_SERVER_NAME", " DAV.Example.COM. ")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.DatabaseURL != "postgres://u:p@localhost/wm" {
		t.Fatalf("db url: %q", cfg.DatabaseURL)
	}
	if cfg.EncryptionKey != validEncryptionKey {
		t.Fatalf("enc key not read")
	}
	if cfg.CoreServiceToken != "core-token" {
		t.Fatalf("core service token not read")
	}
	if !cfg.SMTPImplicitTLS {
		t.Fatalf("smtp implicit tls: got false, want true")
	}
	if cfg.MailRootCAFile != "/etc/phpanel/mail-ca.pem" {
		t.Fatalf("mail root CA file: %q", cfg.MailRootCAFile)
	}
	if cfg.AgentDAVRootCAFile != "/etc/phpanel/agent-ca.pem" {
		t.Fatalf("agent DAV root CA file: %q", cfg.AgentDAVRootCAFile)
	}
	if cfg.MailTLSServerName != "mail.example.com" {
		t.Fatalf("mail TLS server name: %q", cfg.MailTLSServerName)
	}
	if cfg.AgentDAVTLSServerName != "dav.example.com" {
		t.Fatalf("agent DAV TLS server name: %q", cfg.AgentDAVTLSServerName)
	}
	if cfg.WebmailDataDir != "/srv/webmail/data" {
		t.Fatalf("data dir: %q", cfg.WebmailDataDir)
	}
	if cfg.WebmailThemesDir != "/srv/webmail/themes" {
		t.Fatalf("themes dir: %q", cfg.WebmailThemesDir)
	}
	if cfg.PanelOrigin != "https://panel.example.com" {
		t.Fatalf("panel origin: %q", cfg.PanelOrigin)
	}
	if len(cfg.TrustedProxyCIDRs) != 2 {
		t.Fatalf("trusted cidrs: %+v", cfg.TrustedProxyCIDRs)
	}
	if cfg.TrustedProxyCIDRs[0] != "10.0.0.0/8" || cfg.TrustedProxyCIDRs[1] != "127.0.0.1/32" {
		t.Fatalf("trusted cidrs values: %+v", cfg.TrustedProxyCIDRs)
	}
	if cfg.AgentDAVBaseURL != "https://agent.example.org:8843" {
		t.Fatalf("agent dav url: %q", cfg.AgentDAVBaseURL)
	}
	if !cfg.AgentDAVInsecureTLS {
		t.Fatalf("agent dav insecure tls: got false, want true")
	}
	if !cfg.AgentGRPCTestInsecure {
		t.Fatalf("agent grpc test insecure: got false, want true")
	}
	if cfg.MetricsListenAddr != "127.0.0.1:9178" {
		t.Fatalf("metrics listen addr: %q", cfg.MetricsListenAddr)
	}
	if cfg.IndexTailerPollInterval != 750*time.Millisecond {
		t.Fatalf("tailer poll interval: %s", cfg.IndexTailerPollInterval)
	}
	if cfg.IndexTailerSettleWindow != 3*time.Second || !cfg.IndexTailerSettleWindowSet {
		t.Fatalf("tailer settle window: %s set=%v", cfg.IndexTailerSettleWindow, cfg.IndexTailerSettleWindowSet)
	}
	if cfg.IndexTailerBatchSize != 250 {
		t.Fatalf("tailer batch size: %d", cfg.IndexTailerBatchSize)
	}
	if cfg.IndexSnapshotPollInterval != 10*time.Second {
		t.Fatalf("snapshot poll interval: %s", cfg.IndexSnapshotPollInterval)
	}
	if cfg.IndexSnapshotConcurrency != 6 {
		t.Fatalf("snapshot concurrency: %d", cfg.IndexSnapshotConcurrency)
	}
}

func TestLoad_RejectsInvalidTLSServerNames(t *testing.T) {
	tests := []struct {
		name string
		env  string
	}{
		{name: "mail scheme", env: "MAIL_TLS_SERVER_NAME"},
		{name: "agent port", env: "WEBMAIL_AGENT_DAV_TLS_SERVER_NAME"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValidRequiredEnv(t)
			value := "https://mail.example.com"
			if tt.env == "WEBMAIL_AGENT_DAV_TLS_SERVER_NAME" {
				value = "dav.example.com:8843"
			}
			t.Setenv(tt.env, value)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tt.env) {
				t.Fatalf("Load error = %v, want %s validation", err, tt.env)
			}
		})
	}
}

func TestLoad_RejectsAgentGRPCURLOverride(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_AGENT_GRPC_URL", "127.0.0.1:9090")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when WEBMAIL_AGENT_GRPC_URL is set")
	}
	if !strings.Contains(err.Error(), "nodes.agent_url") {
		t.Fatalf("error must point at nodes.agent_url: %v", err)
	}
}

func TestLoad_RejectsMisleadingAgentGRPCInsecureTLS(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_AGENT_GRPC_INSECURE_TLS", "true")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when WEBMAIL_AGENT_GRPC_INSECURE_TLS is set")
	}
	if !strings.Contains(err.Error(), "WEBMAIL_AGENT_GRPC_TEST_INSECURE") {
		t.Fatalf("error must point at test-only insecure mode: %v", err)
	}
}

func TestLoad_RequiresAgentDAVURL(t *testing.T) {
	setValidRequiredEnv(t)
	// Override the agent URL setValidRequiredEnv now seeds so the
	// missing-URL branch is the one under test.
	t.Setenv("WEBMAIL_AGENT_DAV_URL", "")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when WEBMAIL_AGENT_DAV_URL is unset")
	}
	if !strings.Contains(err.Error(), "WEBMAIL_AGENT_DAV_URL") {
		t.Fatalf("error must name the missing var: %v", err)
	}
}

func TestLoad_RejectsRelativeAgentURL(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_AGENT_DAV_URL", "agent.example.org:8843")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when WEBMAIL_AGENT_DAV_URL lacks scheme")
	}
	if !strings.Contains(err.Error(), "absolute http(s) URL") {
		t.Fatalf("error must explain scheme requirement: %v", err)
	}
}

func TestLoad_NormalizesAgentURL(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_AGENT_DAV_URL", " HTTPS://agent.example.org:8843/// ")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.AgentDAVBaseURL != "https://agent.example.org:8843" {
		t.Fatalf("agent dav url: %q", cfg.AgentDAVBaseURL)
	}
}

func TestLoad_RejectsUnsafeAgentURLWithoutLeakingValue(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{name: "userinfo", raw: "https://alice:s3cret@agent.example.org:8843", want: "user info"},
		{name: "path", raw: "https://agent.example.org:8843/base", want: "path, query, or fragment"},
		{name: "query", raw: "https://agent.example.org:8843?token=s3cret", want: "path, query, or fragment"},
		{name: "fragment", raw: "https://agent.example.org:8843#s3cret", want: "path, query, or fragment"},
		{name: "scheme", raw: "ftp://agent.example.org:8843", want: "http or https"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValidRequiredEnv(t)
			t.Setenv("WEBMAIL_AGENT_DAV_URL", tt.raw)
			_, err := Load()
			if err == nil {
				t.Fatalf("expected error for %s", tt.raw)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error must explain rejection: %v", err)
			}
			if strings.Contains(err.Error(), tt.raw) || strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("agent URL leaked in error: %q", err.Error())
			}
		})
	}
}

func TestLoad_MetricsListenDefaultsTo9177(t *testing.T) {
	setValidRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.MetricsListenAddr != ":9177" {
		t.Fatalf("metrics listen default=%q want :9177", cfg.MetricsListenAddr)
	}
}

func TestLoad_MetricsListenEmptyRejected(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_METRICS_LISTEN", " ")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when WEBMAIL_METRICS_LISTEN is empty")
	}
	if !strings.Contains(err.Error(), "WEBMAIL_METRICS_LISTEN") {
		t.Fatalf("error must name missing metrics env: %v", err)
	}
}

func TestLoad_RejectsInvalidMetricsListenAddr(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_METRICS_LISTEN", "9177")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when WEBMAIL_METRICS_LISTEN lacks host:port shape")
	}
	if !strings.Contains(err.Error(), "host:port") {
		t.Fatalf("error must explain address shape: %v", err)
	}
}

func TestLoad_RejectsMetricsListenWithNonnumericPort(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_METRICS_LISTEN", "127.0.0.1:not-a-port")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when WEBMAIL_METRICS_LISTEN has a nonnumeric port")
	}
	if !strings.Contains(err.Error(), "numeric port") {
		t.Fatalf("error must explain numeric port requirement: %v", err)
	}
}

func TestLoad_AllowsZeroTailerSettleWindow(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_INDEX_TAILER_SETTLE_WINDOW", "0")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.IndexTailerSettleWindow != 0 || !cfg.IndexTailerSettleWindowSet {
		t.Fatalf("tailer settle window=%s set=%v, want explicit zero", cfg.IndexTailerSettleWindow, cfg.IndexTailerSettleWindowSet)
	}
}

func TestLoad_RejectsInvalidIndexPipelineTuning(t *testing.T) {
	tests := []struct {
		name string
		key  string
		raw  string
		want string
	}{
		{name: "tailer poll too low", key: "WEBMAIL_INDEX_TAILER_POLL_INTERVAL", raw: "99ms", want: "100ms"},
		{name: "tailer settle too high", key: "WEBMAIL_INDEX_TAILER_SETTLE_WINDOW", raw: "31s", want: "30s"},
		{name: "tailer batch nonnumeric", key: "WEBMAIL_INDEX_TAILER_BATCH_SIZE", raw: "many", want: "integer"},
		{name: "tailer batch too high", key: "WEBMAIL_INDEX_TAILER_BATCH_SIZE", raw: "5001", want: "5000"},
		{name: "snapshot poll too low", key: "WEBMAIL_INDEX_SNAPSHOT_POLL_INTERVAL", raw: "500ms", want: "1s"},
		{name: "snapshot concurrency too high", key: "WEBMAIL_INDEX_SNAPSHOT_CONCURRENCY", raw: "17", want: "16"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setValidRequiredEnv(t)
			t.Setenv(tt.key, tt.raw)
			_, err := Load()
			if err == nil {
				t.Fatalf("expected error for %s=%q", tt.key, tt.raw)
			}
			if !strings.Contains(err.Error(), tt.key) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error %q must name %s and explain %s", err.Error(), tt.key, tt.want)
			}
		})
	}
}

func TestLoad_DataDirDefault(t *testing.T) {
	setValidRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.WebmailDataDir != "./data" {
		t.Fatalf("expected default ./data, got %q", cfg.WebmailDataDir)
	}
}

func TestLoad_ThemesDirDefault(t *testing.T) {
	setValidRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.WebmailThemesDir != "/etc/phpanel/webmail-themes" {
		t.Fatalf("expected default /etc/phpanel/webmail-themes, got %q", cfg.WebmailThemesDir)
	}
}

func TestLoad_ThemesDirRootIsNotFatal(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_THEMES_DIR", "/")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.WebmailThemesDir != "/" {
		t.Fatalf("expected root to be left for loader warning, got %q", cfg.WebmailThemesDir)
	}
}

func TestLoad_DataDirTrimsTrailingSlash(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_DATA_DIR", "/srv/webmail/data///")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.WebmailDataDir != "/srv/webmail/data" {
		t.Fatalf("expected trimmed path, got %q", cfg.WebmailDataDir)
	}
}

func TestLoad_RejectsRootDataDir(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("WEBMAIL_DATA_DIR", "/")
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when WEBMAIL_DATA_DIR is filesystem root")
	}
}

func TestLoad_TrustedProxyCIDRsEmpty(t *testing.T) {
	setValidRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.TrustedProxyCIDRs == nil {
		// nil is fine (empty), but it must not be populated.
		return
	}
	if len(cfg.TrustedProxyCIDRs) != 0 {
		t.Fatalf("expected empty CIDRs, got %+v", cfg.TrustedProxyCIDRs)
	}
}

func TestLoad_TrustedProxyCIDRsTrimsWhitespace(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("TRUSTED_PROXY_CIDRS", "  10.0.0.0/8 , , 127.0.0.1/32  ")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.TrustedProxyCIDRs) != 2 {
		t.Fatalf("expected 2 CIDRs, got %+v", cfg.TrustedProxyCIDRs)
	}
	if cfg.TrustedProxyCIDRs[0] != "10.0.0.0/8" || cfg.TrustedProxyCIDRs[1] != "127.0.0.1/32" {
		t.Fatalf("trimming failed: %+v", cfg.TrustedProxyCIDRs)
	}
}

func TestLoad_TrustedProxyCIDRsNormalizeHostBits(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("TRUSTED_PROXY_CIDRS", "10.0.0.10/8")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(cfg.TrustedProxyCIDRs) != 1 || cfg.TrustedProxyCIDRs[0] != "10.0.0.0/8" {
		t.Fatalf("expected normalized CIDR, got %+v", cfg.TrustedProxyCIDRs)
	}
}

func TestLoad_RejectsInvalidTrustedProxyCIDRWithoutLeakingValue(t *testing.T) {
	setValidRequiredEnv(t)
	raw := "10.0.0.0/8,not-a-cidr"
	t.Setenv("TRUSTED_PROXY_CIDRS", raw)
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when TRUSTED_PROXY_CIDRS contains an invalid CIDR")
	}
	if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "not-a-cidr") {
		t.Fatalf("trusted proxy value leaked in error: %q", err.Error())
	}
}

func TestLoad_PanelOriginEmpty(t *testing.T) {
	setValidRequiredEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.PanelOrigin != "" {
		t.Fatalf("expected empty PanelOrigin, got %q", cfg.PanelOrigin)
	}
}

func TestLoad_PanelOriginNormalizesTrailingSlash(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("PANEL_ORIGIN", "https://panel.example.com/")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.PanelOrigin != "https://panel.example.com" {
		t.Fatalf("expected normalized PanelOrigin, got %q", cfg.PanelOrigin)
	}
}

func TestLoad_RejectsPanelOriginPathWithoutLeakingValue(t *testing.T) {
	setValidRequiredEnv(t)
	raw := "https://panel.example.com/app?token=secret"
	t.Setenv("PANEL_ORIGIN", raw)
	_, err := Load()
	if err == nil {
		t.Fatal("expected error when PANEL_ORIGIN is not an origin")
	}
	if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "secret") {
		t.Fatalf("panel origin leaked in error: %q", err.Error())
	}
}

const altEncryptionKey = "201f1e1d1c1b1a191817161514131211100f0e0d0c0b0a090807060504030201"

func TestLoad_EncryptionKeyPrevious(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("ENCRYPTION_KEY", validEncryptionKey)
	t.Setenv("ENCRYPTION_KEY_PREVIOUS", altEncryptionKey)

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EncryptionKeyPrevious != altEncryptionKey {
		t.Fatalf("EncryptionKeyPrevious = %q", cfg.EncryptionKeyPrevious)
	}
	kr, err := cfg.EncryptionKeyring()
	if err != nil {
		t.Fatal(err)
	}
	// Data sealed under the previous key must still decrypt.
	legacy, err := cryptobox.Encrypt([]byte("legacy"), altEncryptionKey)
	if err != nil {
		t.Fatal(err)
	}
	got, err := kr.Decrypt(legacy)
	if err != nil {
		t.Fatalf("keyring must decrypt previous-key data: %v", err)
	}
	if string(got) != "legacy" {
		t.Fatalf("got %q, want legacy", got)
	}
}

func TestLoad_RejectsEqualEncryptionKeys(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("ENCRYPTION_KEY", validEncryptionKey)
	t.Setenv("ENCRYPTION_KEY_PREVIOUS", validEncryptionKey)

	if _, err := Load(); err == nil {
		t.Fatal("Load must reject equal ENCRYPTION_KEY and ENCRYPTION_KEY_PREVIOUS")
	}
}

func TestLoad_RejectsEqualEncryptionKeysWithDifferentHexCase(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("ENCRYPTION_KEY", strings.ToUpper(validEncryptionKey))
	t.Setenv("ENCRYPTION_KEY_PREVIOUS", validEncryptionKey)

	if _, err := Load(); err == nil {
		t.Fatal("Load must reject equal ENCRYPTION_KEY and ENCRYPTION_KEY_PREVIOUS regardless of hex case")
	}
}

func TestLoad_RejectsInvalidEncryptionKeyPrevious(t *testing.T) {
	setValidRequiredEnv(t)
	t.Setenv("ENCRYPTION_KEY", validEncryptionKey)
	t.Setenv("ENCRYPTION_KEY_PREVIOUS", "nothex")

	if _, err := Load(); err == nil {
		t.Fatal("Load must reject a non-hex ENCRYPTION_KEY_PREVIOUS")
	}
}

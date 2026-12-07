package crypto_test

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	_ "github.com/lib/pq"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
)

// seedFixture is a small set of FK parents for users, accounts, domains,
// needed to insert an email_accounts row, which webmail_session in turn
// depends on. We keep the helper here next to seedAlertChannel /
// seedProvider so the same `openTestDB` pool is reused and cleanup stays
// next to the test that uses it.
type seedFixture struct {
	userID    uuid.UUID
	accountID uuid.UUID
	domainID  uuid.UUID
	emailID   uuid.UUID
}

type pkiMaterialSnapshot struct {
	kind                string
	existed             bool
	certPEM             string
	privateKeyEncrypted []byte
	notBefore           time.Time
	notAfter            time.Time
	createdAt           time.Time
}

// keyA / keyB are deterministic 32-byte hex keys used by the
// rotation test. Hard-coded so the diff is greppable; nothing
// here ever sees production data.
const (
	keyA = "0000000000000000000000000000000000000000000000000000000000000001"
	keyB = "0000000000000000000000000000000000000000000000000000000000000002"
)

func TestRotateEncryptionKey_RoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	// Seed: one row in each table that the rotation plan touches.
	// We only need ONE row per table to prove the schema knowledge
	// in RotationPlan() matches reality; volume coverage belongs
	// in load tests, not unit tests.
	plain := []byte("rotation-test-secret")
	encA, err := crypto.Encrypt(plain, keyA)
	if err != nil {
		t.Fatalf("seed encrypt: %v", err)
	}

	channelID := seedAlertChannel(t, db, encA)
	providerID := seedProvider(t, db, encA)
	webhookID := seedWebhookEndpoint(t, db, encA)
	// pki_material's primary key is `kind`, not `id`; seeding a row here
	// proves the rotation can select and update the panel's own CA/cert keys.
	pkiSnapshot := seedPKIMaterial(t, db, encA)
	defer cleanupAlertChannel(t, db, channelID)
	defer cleanupProvider(t, db, providerID)
	defer cleanupWebhookEndpoint(t, db, webhookID)
	defer restorePKIMaterial(t, db, pkiSnapshot)

	// Rotate
	stats, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if len(stats) == 0 {
		t.Fatal("rotation reported zero tables -- RotationPlan() is empty?")
	}

	// Verify seeded rows are now decryptable with keyB and not keyA.
	verifyDecryptable := func(label string, encNew []byte) {
		got, err := crypto.Decrypt(encNew, keyB)
		if err != nil {
			t.Fatalf("%s: decrypt with new key failed: %v", label, err)
		}
		if !bytes.Equal(got, plain) {
			t.Fatalf("%s: plaintext mismatch after rotation", label)
		}
		if _, err := crypto.Decrypt(encNew, keyA); err == nil {
			t.Fatalf("%s: row still decryptable with OLD key -- rotation did not take", label)
		}
	}

	var got []byte
	if err := db.QueryRow(`SELECT config_enc FROM alert_channels WHERE id = $1`, channelID).Scan(&got); err != nil {
		t.Fatalf("read alert_channels back: %v", err)
	}
	verifyDecryptable("alert_channels", got)

	if err := db.QueryRow(`SELECT credentials_enc FROM providers WHERE id = $1`, providerID).Scan(&got); err != nil {
		t.Fatalf("read providers back: %v", err)
	}
	verifyDecryptable("providers", got)

	if err := db.QueryRow(`SELECT secret_enc FROM webhook_endpoints WHERE id = $1`, webhookID).Scan(&got); err != nil {
		t.Fatalf("read webhook_endpoints back: %v", err)
	}
	verifyDecryptable("webhook_endpoints", got)

	if err := db.QueryRow(`SELECT private_key_encrypted FROM pki_material WHERE kind = 'ca_root'`).Scan(&got); err != nil {
		t.Fatalf("read pki_material back: %v", err)
	}
	verifyDecryptable("pki_material", got)
}

func TestRotateEncryptionKey_RejectsSameKey(t *testing.T) {
	// No DB needed for the input-validation path.
	_, err := crypto.RotateEncryptionKey(t.Context(), nil, keyA, keyA)
	if err == nil {
		t.Fatal("rotating to the same key must error")
	}
}

func TestRotateEncryptionKey_RejectsBadKey(t *testing.T) {
	_, err := crypto.RotateEncryptionKey(t.Context(), nil, "not-hex", keyB)
	if err == nil {
		t.Fatal("malformed old key must error before opening a tx")
	}
	_, err = crypto.RotateEncryptionKey(t.Context(), nil, keyA, "deadbeef") // too short
	if err == nil {
		t.Fatal("short new key must error before opening a tx")
	}
}

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://phpanel:phpanel@localhost:5432/phpanel?sslmode=disable"
	}
	db, err := sql.Open("postgres", dbURL)
	if err != nil {
		t.Skipf("skipping: %v", err)
	}
	if err := db.Ping(); err != nil {
		t.Skipf("skipping: postgres not available: %v", err)
	}
	return db
}

func seedAlertChannel(t *testing.T, db *sql.DB, configEnc []byte) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(
		`INSERT INTO alert_channels (id, name, kind, config_enc, enabled) VALUES ($1, $2, 'webhook', $3, false)`,
		id, "rotate-test-"+id.String()[:8], configEnc,
	)
	if err != nil {
		t.Fatalf("seed alert_channels: %v", err)
	}
	return id
}

func cleanupAlertChannel(t *testing.T, db *sql.DB, id uuid.UUID) {
	t.Helper()
	_, _ = db.Exec(`DELETE FROM alert_channels WHERE id = $1`, id)
}

func seedProvider(t *testing.T, db *sql.DB, credsEnc []byte) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(
		`INSERT INTO providers (id, type, name, credentials_enc, config, enabled) VALUES ($1, 'pidginhost', $2, $3, '{}'::jsonb, false)`,
		id, "rotate-test-"+id.String()[:8], credsEnc,
	)
	if err != nil {
		t.Fatalf("seed providers: %v", err)
	}
	return id
}

func cleanupProvider(t *testing.T, db *sql.DB, id uuid.UUID) {
	t.Helper()
	_, _ = db.Exec(`DELETE FROM providers WHERE id = $1`, id)
}

func seedWebhookEndpoint(t *testing.T, db *sql.DB, secretEnc []byte) uuid.UUID {
	t.Helper()
	id := uuid.New()
	_, err := db.Exec(
		`INSERT INTO webhook_endpoints (id, name, url, secret_enc, event_types, enabled)
		 VALUES ($1, $2, 'https://hooks.example.test/rotate', $3, ARRAY['*']::TEXT[], false)`,
		id, "rotate-test-"+id.String()[:8], secretEnc,
	)
	if err != nil {
		t.Fatalf("seed webhook_endpoints: %v", err)
	}
	return id
}

func seedPKIMaterial(t *testing.T, db *sql.DB, keyEnc []byte) pkiMaterialSnapshot {
	t.Helper()
	snapshot := pkiMaterialSnapshot{kind: "ca_root"}
	err := db.QueryRow(`
		SELECT cert_pem, private_key_encrypted, not_before, not_after, created_at
		  FROM pki_material
		 WHERE kind = $1`,
		snapshot.kind,
	).Scan(
		&snapshot.certPEM,
		&snapshot.privateKeyEncrypted,
		&snapshot.notBefore,
		&snapshot.notAfter,
		&snapshot.createdAt,
	)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("snapshot pki_material: %v", err)
	}
	snapshot.existed = err == nil

	_, err = db.Exec(
		`INSERT INTO pki_material (kind, cert_pem, private_key_encrypted, not_before, not_after)
		 VALUES ($1, 'rotate-test-cert', $2, now(), now() + interval '1 year')
		 ON CONFLICT (kind) DO UPDATE
		    SET cert_pem = EXCLUDED.cert_pem,
		        private_key_encrypted = EXCLUDED.private_key_encrypted,
		        not_before = EXCLUDED.not_before,
		        not_after = EXCLUDED.not_after`,
		snapshot.kind, keyEnc,
	)
	if err != nil {
		t.Fatalf("seed pki_material: %v", err)
	}
	return snapshot
}

func restorePKIMaterial(t *testing.T, db *sql.DB, snapshot pkiMaterialSnapshot) {
	t.Helper()
	if !snapshot.existed {
		if _, err := db.Exec(`DELETE FROM pki_material WHERE kind = $1`, snapshot.kind); err != nil {
			t.Errorf("cleanup pki_material: %v", err)
		}
		return
	}
	if _, err := db.Exec(`
		UPDATE pki_material
		   SET cert_pem = $2,
		       private_key_encrypted = $3,
		       not_before = $4,
		       not_after = $5,
		       created_at = $6
		 WHERE kind = $1`,
		snapshot.kind,
		snapshot.certPEM,
		snapshot.privateKeyEncrypted,
		snapshot.notBefore,
		snapshot.notAfter,
		snapshot.createdAt,
	); err != nil {
		t.Errorf("restore pki_material: %v", err)
	}
}

func cleanupWebhookEndpoint(t *testing.T, db *sql.DB, id uuid.UUID) {
	t.Helper()
	_, _ = db.Exec(`DELETE FROM webhook_endpoints WHERE id = $1`, id)
}

func TestRotateEncryptionKey_DomainCustomSSL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	certPlain := []byte("certificate-pem")
	keyPlain := []byte("private-key-pem")
	certEnc, err := crypto.Encrypt(certPlain, keyA)
	if err != nil {
		t.Fatalf("seed cert encrypt: %v", err)
	}
	keyEnc, err := crypto.Encrypt(keyPlain, keyA)
	if err != nil {
		t.Fatalf("seed key encrypt: %v", err)
	}

	fx := seedEmailAccount(t, db)
	defer cleanupEmailAccount(t, db, fx)

	_, err = db.Exec(`
		UPDATE domains
		   SET ssl_mode = 'custom',
		       custom_cert_encrypted = $2,
		       custom_key_encrypted = $3,
		       ssl_enabled = true
		 WHERE id = $1`,
		fx.domainID, certEnc, keyEnc,
	)
	if err != nil {
		t.Fatalf("seed domain custom SSL: %v", err)
	}

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	var gotCert, gotKey []byte
	if err := db.QueryRow(`
		SELECT custom_cert_encrypted, custom_key_encrypted
		  FROM domains
		 WHERE id = $1`, fx.domainID).Scan(&gotCert, &gotKey); err != nil {
		t.Fatalf("read back: %v", err)
	}
	assertRotatedCiphertext(t, "domains.custom_cert_encrypted", gotCert, certPlain)
	assertRotatedCiphertext(t, "domains.custom_key_encrypted", gotKey, keyPlain)
}

// TestRotateEncryptionKey_WebmailSession proves the webmail_session entry
// added to RotationPlan actually rewires that row's imap_password_enc on
// rotation. We seed the full FK chain (user -> account -> domain ->
// email_account -> webmail_session) because the schema requires it; the
// cleanup runs in reverse so ON DELETE CASCADE doesn't bite us on a
// half-rolled-back transaction.
func TestRotateEncryptionKey_WebmailSession(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	plain := []byte("hunter2")
	enc, err := crypto.Encrypt(plain, keyA)
	if err != nil {
		t.Fatalf("seed encrypt: %v", err)
	}

	fx := seedEmailAccount(t, db)
	defer cleanupEmailAccount(t, db, fx)

	sessionID := uuid.New()
	_, err = db.Exec(`
		INSERT INTO webmail_session (id, email_account_id, owner_email, csrf_token, imap_password_enc, ip, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, now() + interval '1 hour')`,
		sessionID, fx.emailID, "user@example.com", "csrf-token", enc, "127.0.0.1",
	)
	if err != nil {
		t.Fatalf("insert webmail_session: %v", err)
	}
	defer db.Exec(`DELETE FROM webmail_session WHERE id = $1`, sessionID) //nolint:errcheck

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	var got []byte
	if err := db.QueryRow(`SELECT imap_password_enc FROM webmail_session WHERE id = $1`, sessionID).Scan(&got); err != nil {
		t.Fatalf("read back: %v", err)
	}
	out, err := crypto.Decrypt(got, keyB)
	if err != nil {
		t.Fatalf("decrypt with new key: %v", err)
	}
	if !bytes.Equal(out, plain) {
		t.Fatalf("plaintext mismatch after rotation: got %q want %q", out, plain)
	}
	if _, err := crypto.Decrypt(got, keyA); err == nil {
		t.Fatal("webmail_session row still decryptable with OLD key -- rotation did not take")
	}
}

func TestRotateEncryptionKey_WebmailSmimeCert(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	plain := []byte("pkcs12-key-material")
	enc, err := crypto.Encrypt(plain, keyA)
	if err != nil {
		t.Fatalf("seed encrypt: %v", err)
	}

	fx := seedEmailAccount(t, db)
	defer cleanupEmailAccount(t, db, fx)

	certID := uuid.New()
	fingerprint := bytes.Repeat([]byte{0x42}, 32)
	_, err = db.Exec(`
		INSERT INTO webmail_user_smime_cert (
			id, email_account_id, key_material_ciphertext, subject_dn, issuer_dn,
			not_before, not_after, fingerprint_sha256
		)
		VALUES ($1, $2, $3, 'CN=User', 'CN=Issuer', now() - interval '1 hour', now() + interval '1 year', $4)`,
		certID, fx.emailID, enc, fingerprint,
	)
	if err != nil {
		t.Fatalf("insert webmail_user_smime_cert: %v", err)
	}
	defer db.Exec(`DELETE FROM webmail_user_smime_cert WHERE id = $1`, certID) //nolint:errcheck

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	var got []byte
	if err := db.QueryRow(`SELECT key_material_ciphertext FROM webmail_user_smime_cert WHERE id = $1`, certID).Scan(&got); err != nil {
		t.Fatalf("read back: %v", err)
	}
	out, err := crypto.Decrypt(got, keyB)
	if err != nil {
		t.Fatalf("decrypt with new key: %v", err)
	}
	if !bytes.Equal(out, plain) {
		t.Fatalf("plaintext mismatch after rotation: got %q want %q", out, plain)
	}
	if _, err := crypto.Decrypt(got, keyA); err == nil {
		t.Fatal("webmail_user_smime_cert row still decryptable with OLD key -- rotation did not take")
	}
}

func TestRotateEncryptionKey_WebmailScheduledSend(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	mimePlain := []byte("mime-body")
	rcptPlain := []byte(`{"to":["user@example.com"]}`)
	mimeEnc, err := crypto.Encrypt(mimePlain, keyA)
	if err != nil {
		t.Fatalf("seed mime encrypt: %v", err)
	}
	rcptEnc, err := crypto.Encrypt(rcptPlain, keyA)
	if err != nil {
		t.Fatalf("seed rcpt encrypt: %v", err)
	}

	fx := seedEmailAccount(t, db)
	defer cleanupEmailAccount(t, db, fx)

	sendID := uuid.New()
	_, err = db.Exec(`
		INSERT INTO webmail_scheduled_send (
			id, email_account_id, idempotency_key, mime_body_ciphertext,
			rcpt_envelope_ciphertext, send_after_at, status
		)
		VALUES ($1, $2, $3, $4, $5, now() + interval '5 minutes', 'scheduled')`,
		sendID, fx.emailID, "rotate-test-"+sendID.String()[:8], mimeEnc, rcptEnc,
	)
	if err != nil {
		t.Fatalf("insert webmail_scheduled_send: %v", err)
	}
	defer db.Exec(`DELETE FROM webmail_scheduled_send WHERE id = $1`, sendID) //nolint:errcheck

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	var gotMime, gotRcpt []byte
	if err := db.QueryRow(`
		SELECT mime_body_ciphertext, rcpt_envelope_ciphertext
		  FROM webmail_scheduled_send
		 WHERE id = $1`, sendID).Scan(&gotMime, &gotRcpt); err != nil {
		t.Fatalf("read back: %v", err)
	}
	assertRotatedCiphertext(t, "webmail_scheduled_send.mime_body_ciphertext", gotMime, mimePlain)
	assertRotatedCiphertext(t, "webmail_scheduled_send.rcpt_envelope_ciphertext", gotRcpt, rcptPlain)
}

// seedEmailAccount inserts the FK chain webmail_session needs. The user /
// account / domain rows are minimal but real; we never reuse pre-existing
// production data because that would couple tests to environment state.
func seedEmailAccount(t *testing.T, db *sql.DB) seedFixture {
	t.Helper()
	fx := seedFixture{
		userID:    uuid.New(),
		accountID: uuid.New(),
		domainID:  uuid.New(),
		emailID:   uuid.New(),
	}
	suffix := fx.userID.String()[:8]

	_, err := db.Exec(`
		INSERT INTO users (id, email, username, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'account')`,
		fx.userID, "rotate-test-"+suffix+"@example.com", "rotate-test-"+suffix,
	)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}
	_, err = db.Exec(`
		INSERT INTO accounts (id, user_id, reseller_id)
		VALUES ($1, $2, $2)`,
		fx.accountID, fx.userID,
	)
	if err != nil {
		t.Fatalf("seed accounts: %v", err)
	}
	_, err = db.Exec(`
		INSERT INTO domains (id, account_id, name)
		VALUES ($1, $2, $3)`,
		fx.domainID, fx.accountID, "rotate-test-"+suffix+".example.com",
	)
	if err != nil {
		t.Fatalf("seed domains: %v", err)
	}
	_, err = db.Exec(`
		INSERT INTO email_accounts (id, account_id, domain_id, local_part, password_hash)
		VALUES ($1, $2, $3, $4, 'x')`,
		fx.emailID, fx.accountID, fx.domainID, "user-"+suffix,
	)
	if err != nil {
		t.Fatalf("seed email_accounts: %v", err)
	}
	return fx
}

// cleanupEmailAccount tears down the seed chain bottom-up. We don't rely
// on ON DELETE CASCADE alone because some schemas chain through
// reseller_id and we want a clean error if a row sticks around.
func cleanupEmailAccount(t *testing.T, db *sql.DB, fx seedFixture) {
	t.Helper()
	_, _ = db.Exec(`DELETE FROM email_accounts WHERE id = $1`, fx.emailID)
	_, _ = db.Exec(`DELETE FROM domains WHERE id = $1`, fx.domainID)
	_, _ = db.Exec(`DELETE FROM accounts WHERE id = $1`, fx.accountID)
	_, _ = db.Exec(`DELETE FROM users WHERE id = $1`, fx.userID)
}

func assertRotatedCiphertext(t *testing.T, label string, ciphertext, wantPlain []byte) {
	t.Helper()
	out, err := crypto.Decrypt(ciphertext, keyB)
	if err != nil {
		t.Fatalf("%s: decrypt with new key: %v", label, err)
	}
	if !bytes.Equal(out, wantPlain) {
		t.Fatalf("%s: plaintext mismatch after rotation: got %q want %q", label, out, wantPlain)
	}
	if _, err := crypto.Decrypt(ciphertext, keyA); err == nil {
		t.Fatalf("%s: row still decryptable with OLD key -- rotation did not take", label)
	}
}

func TestRotateEncryptionKey_DbClusterCredentials(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	plain := []byte(`{"replication":"rotate-test"}`)
	enc, err := crypto.Encrypt(plain, keyA)
	if err != nil {
		t.Fatalf("seed encrypt: %v", err)
	}
	clusterID := uuid.New()
	_, err = db.Exec(`
		INSERT INTO db_clusters (id, name, engine, endpoint_host, credentials_enc)
		VALUES ($1, $2, 'postgresql', 'pg.rotate.test', $3)`,
		clusterID, "rotate-test-"+clusterID.String()[:8], enc)
	if err != nil {
		t.Fatalf("insert db_clusters: %v", err)
	}
	defer db.Exec(`DELETE FROM db_clusters WHERE id = $1`, clusterID) //nolint:errcheck

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	var got []byte
	if err := db.QueryRow(`SELECT credentials_enc FROM db_clusters WHERE id = $1`, clusterID).Scan(&got); err != nil {
		t.Fatalf("read back: %v", err)
	}
	assertRotatedCiphertext(t, "db_clusters.credentials_enc", got, plain)
}

func TestRotateEncryptionKey_CpanelMigrationSecrets(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	tokenPlain := []byte("cpanel-api-token")
	credsPlain := []byte(`[{"kind":"mailbox","password":"generated"}]`)
	tokenEnc, err := crypto.Encrypt(tokenPlain, keyA)
	if err != nil {
		t.Fatalf("seed token encrypt: %v", err)
	}
	credsEnc, err := crypto.Encrypt(credsPlain, keyA)
	if err != nil {
		t.Fatalf("seed credentials encrypt: %v", err)
	}

	userID := uuid.New()
	suffix := userID.String()[:8]
	_, err = db.Exec(`
		INSERT INTO users (id, email, username, password_hash, role)
		VALUES ($1, $2, $3, 'x', 'owner')`,
		userID, "rotate-cpanel-"+suffix+"@example.com", "rotate-cpanel-"+suffix)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}
	defer db.Exec(`DELETE FROM users WHERE id = $1`, userID) //nolint:errcheck

	jobID := uuid.New()
	_, err = db.Exec(`
		INSERT INTO cpanel_migrations
		    (id, created_by, reseller_id, source_kind, source_host, source_username,
		     source_token_enc, credentials_enc)
		VALUES ($1, $2, $2, 'remote', 'cpanel.rotate.test', 'olduser', $3, $4)`,
		jobID, userID, tokenEnc, credsEnc)
	if err != nil {
		t.Fatalf("insert cpanel_migrations: %v", err)
	}
	defer db.Exec(`DELETE FROM cpanel_migrations WHERE id = $1`, jobID) //nolint:errcheck

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	var gotToken, gotCreds []byte
	if err := db.QueryRow(`
		SELECT source_token_enc, credentials_enc FROM cpanel_migrations WHERE id = $1`, jobID).
		Scan(&gotToken, &gotCreds); err != nil {
		t.Fatalf("read back: %v", err)
	}
	assertRotatedCiphertext(t, "cpanel_migrations.source_token_enc", gotToken, tokenPlain)
	assertRotatedCiphertext(t, "cpanel_migrations.credentials_enc", gotCreds, credsPlain)
}

// TestRotateEncryptionKey_UserTOTPSecret proves a sealed TOTP seed is
// rewritten under the new key, so a key rotation never strands a user's
// second factor under a retired key.
func TestRotateEncryptionKey_UserTOTPSecret(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	plain := []byte("JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP")
	enc, err := crypto.Encrypt(plain, keyA)
	if err != nil {
		t.Fatalf("seed encrypt: %v", err)
	}

	userID := uuid.New()
	suffix := userID.String()[:8]
	_, err = db.Exec(`
		INSERT INTO users (id, email, username, password_hash, role, totp_secret_enc, totp_enabled)
		VALUES ($1, $2, $3, 'x', 'owner', $4, true)`,
		userID, "rotate-totp-"+suffix+"@example.com", "rotate-totp-"+suffix, enc,
	)
	if err != nil {
		t.Fatalf("seed users: %v", err)
	}
	defer db.Exec(`DELETE FROM users WHERE id = $1`, userID) //nolint:errcheck

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	var got []byte
	if err := db.QueryRow(`SELECT totp_secret_enc FROM users WHERE id = $1`, userID).Scan(&got); err != nil {
		t.Fatalf("read back: %v", err)
	}
	assertRotatedCiphertext(t, "users.totp_secret_enc", got, plain)
}

func TestRotationPlanCoversDNSClusterTSIG(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	var nodeID uuid.UUID
	if err := db.QueryRow(`INSERT INTO nodes (name, hostname, ip_address) VALUES ($1, 'tsig.rotate.test', '192.0.2.10') RETURNING id`,
		"rotate-tsig-"+uuid.NewString()[:8]).Scan(&nodeID); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}
	defer db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID)                              //nolint:errcheck
	defer db.Exec(`DELETE FROM dns_cluster_tsig_keys WHERE primary_node_id = $1`, nodeID) //nolint:errcheck

	// Two generations with different secrets: each must keep its own.
	plains := map[int][]byte{1: bytes.Repeat([]byte{1}, 32), 2: bytes.Repeat([]byte{2}, 32)}
	for gen, plain := range plains {
		enc, err := crypto.Encrypt(plain, keyA)
		if err != nil {
			t.Fatalf("seed encrypt: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO dns_cluster_tsig_keys (primary_node_id, generation, secret_enc) VALUES ($1, $2, $3)`,
			nodeID, gen, enc); err != nil {
			t.Fatalf("seed dns_cluster_tsig_keys: %v", err)
		}
	}

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	for gen, plain := range plains {
		var got []byte
		if err := db.QueryRow(`SELECT secret_enc FROM dns_cluster_tsig_keys WHERE primary_node_id = $1 AND generation = $2`,
			nodeID, gen).Scan(&got); err != nil {
			t.Fatalf("read back generation %d: %v", gen, err)
		}
		assertRotatedCiphertext(t, "dns_cluster_tsig_keys.secret_enc", got, plain)
	}
}

func TestRotationPlanCoversDNSClusterNodeState(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test")
	}
	db := openTestDB(t)
	defer db.Close() //nolint:errcheck

	var nodeID uuid.UUID
	if err := db.QueryRow(`INSERT INTO nodes (name, hostname, ip_address) VALUES ($1, 'state.rotate.test', '192.0.2.11') RETURNING id`,
		"rotate-dnsstate-"+uuid.NewString()[:8]).Scan(&nodeID); err != nil {
		t.Fatalf("seed nodes: %v", err)
	}
	defer db.Exec(`DELETE FROM nodes WHERE id = $1`, nodeID) //nolint:errcheck

	plain := []byte("sealed snapshot with transfer secrets")
	enc, err := crypto.Encrypt(plain, keyA)
	if err != nil {
		t.Fatalf("seed encrypt: %v", err)
	}
	appliedPlain := []byte("applied snapshot with transfer secrets")
	appliedEnc, err := crypto.Encrypt(appliedPlain, keyA)
	if err != nil {
		t.Fatalf("seed encrypt: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO dns_cluster_node_state (node_id, desired_generation, desired_digest, desired_request_enc, applied_request_enc)
		VALUES ($1, 1, $2, $3, $4)`, nodeID, bytes.Repeat([]byte{9}, 32), enc, appliedEnc); err != nil {
		t.Fatalf("seed dns_cluster_node_state: %v", err)
	}

	if _, err := crypto.RotateEncryptionKey(t.Context(), db, keyA, keyB); err != nil {
		t.Fatalf("rotate: %v", err)
	}

	var got, gotApplied []byte
	if err := db.QueryRow(`SELECT desired_request_enc, applied_request_enc FROM dns_cluster_node_state WHERE node_id = $1`, nodeID).
		Scan(&got, &gotApplied); err != nil {
		t.Fatalf("read back: %v", err)
	}
	assertRotatedCiphertext(t, "dns_cluster_node_state.desired_request_enc", got, plain)
	assertRotatedCiphertext(t, "dns_cluster_node_state.applied_request_enc", gotApplied, appliedPlain)
}

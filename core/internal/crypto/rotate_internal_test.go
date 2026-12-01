package crypto

import "testing"

func TestRotationPlanIncludesPKIMaterialPrivateKey(t *testing.T) {
	for _, table := range RotationPlan() {
		if table.name == "pki_material" &&
			table.pkColumn == "kind" &&
			table.encColumn == "private_key_encrypted" &&
			!table.nullable {
			return
		}
	}
	t.Fatal("RotationPlan missing pki_material.private_key_encrypted keyed by kind")
}

func TestRotationPlanIncludesDomainCustomSSL(t *testing.T) {
	want := map[string]bool{
		"custom_cert_encrypted": false,
		"custom_key_encrypted":  false,
	}
	for _, table := range RotationPlan() {
		if table.name != "domains" || table.pkColumn != "id" || !table.nullable {
			continue
		}
		if _, ok := want[table.encColumn]; ok {
			want[table.encColumn] = true
		}
	}
	for column, found := range want {
		if !found {
			t.Fatalf("RotationPlan missing domains.%s", column)
		}
	}
}

func TestRotationPlanIncludesWebhookEndpointSecret(t *testing.T) {
	for _, table := range RotationPlan() {
		if table.name == "webhook_endpoints" &&
			table.pkColumn == "id" &&
			table.encColumn == "secret_enc" &&
			table.nullable {
			return
		}
	}
	t.Fatal("RotationPlan missing webhook_endpoints.secret_enc")
}

func TestRotationPlanIncludesWebmailSmimeKeyMaterial(t *testing.T) {
	for _, table := range RotationPlan() {
		if table.name == "webmail_user_smime_cert" &&
			table.pkColumn == "id" &&
			table.encColumn == "key_material_ciphertext" &&
			!table.nullable {
			return
		}
	}
	t.Fatal("RotationPlan missing webmail_user_smime_cert.key_material_ciphertext")
}

func TestRotationPlanIncludesWebmailScheduledSendPayloads(t *testing.T) {
	want := map[string]bool{
		"mime_body_ciphertext":     false,
		"rcpt_envelope_ciphertext": false,
	}
	for _, table := range RotationPlan() {
		if table.name != "webmail_scheduled_send" || table.pkColumn != "id" || table.nullable {
			continue
		}
		if _, ok := want[table.encColumn]; ok {
			want[table.encColumn] = true
		}
	}
	for column, found := range want {
		if !found {
			t.Fatalf("RotationPlan missing webmail_scheduled_send.%s", column)
		}
	}
}

func TestRotationPlanOmitsBrowserWrappedOpenPGPPrivateKeys(t *testing.T) {
	for _, table := range RotationPlan() {
		if table.name == "webmail_user_openpgp_key" || table.encColumn == "privkey_ciphertext" {
			t.Fatalf("RotationPlan must not rotate browser-wrapped OpenPGP private keys: %+v", table)
		}
	}
}

func TestRotationPlanIncludesDbClusterCredentials(t *testing.T) {
	for _, table := range RotationPlan() {
		if table.name == "db_clusters" &&
			table.pkColumn == "id" &&
			table.encColumn == "credentials_enc" &&
			table.nullable {
			return
		}
	}
	t.Fatal("RotationPlan missing db_clusters.credentials_enc")
}

func TestRotationPlanIncludesCpanelMigrationSecrets(t *testing.T) {
	want := map[string]bool{
		"source_token_enc": false,
		"credentials_enc":  false,
	}
	for _, table := range RotationPlan() {
		if table.name != "cpanel_migrations" || table.pkColumn != "id" || !table.nullable {
			continue
		}
		if _, ok := want[table.encColumn]; ok {
			want[table.encColumn] = true
		}
	}
	for column, found := range want {
		if !found {
			t.Fatalf("RotationPlan missing cpanel_migrations.%s", column)
		}
	}
}

func TestRotationPlanIncludesUserTOTPSecret(t *testing.T) {
	for _, table := range RotationPlan() {
		if table.name == "users" &&
			table.pkColumn == "id" &&
			table.encColumn == "totp_secret_enc" &&
			table.nullable {
			return
		}
	}
	t.Fatal("RotationPlan missing users.totp_secret_enc")
}

// The table's primary key is (primary_node_id, generation); keying the
// rotation on primary_node_id alone would copy one generation's secret
// over every other, so it must key on the unique id.
func TestRotationPlanIncludesDNSClusterTSIG(t *testing.T) {
	for _, table := range RotationPlan() {
		if table.name == "dns_cluster_tsig_keys" &&
			table.pkColumn == "id" &&
			table.encColumn == "secret_enc" &&
			!table.nullable {
			return
		}
	}
	t.Fatal("RotationPlan missing dns_cluster_tsig_keys.secret_enc keyed by id")
}

// Stored DNS cluster snapshots carry transfer secrets, so the sealed
// request rows rotate with the key like the keys themselves.
func TestRotationPlanIncludesDNSClusterNodeState(t *testing.T) {
	for _, column := range []string{"desired_request_enc", "applied_request_enc"} {
		found := false
		for _, table := range RotationPlan() {
			if table.name == "dns_cluster_node_state" && table.pkColumn == "node_id" &&
				table.encColumn == column && table.nullable {
				found = true
			}
		}
		if !found {
			t.Fatalf("RotationPlan missing dns_cluster_node_state.%s keyed by node_id", column)
		}
	}
}

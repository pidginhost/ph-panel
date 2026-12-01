package openpgp

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestKeyUploadRejectsKDFParamsThatDoNotMatchMigration(t *testing.T) {
	accountID := uuid.New()
	base := validKeyUploadInput(accountID)

	cases := []struct {
		name   string
		params map[string]any
	}{
		{
			name: "missing version",
			params: map[string]any{
				"salt_b64url": strings.Repeat("A", 22),
				"memory_kib":  float64(65536),
				"iterations":  float64(3),
				"parallelism": float64(1),
			},
		},
		{
			name: "extra field",
			params: map[string]any{
				"salt_b64url": strings.Repeat("A", 22),
				"memory_kib":  float64(65536),
				"iterations":  float64(3),
				"parallelism": float64(1),
				"version":     float64(19),
				"unexpected":  true,
			},
		},
		{
			name: "salt invalid alphabet",
			params: map[string]any{
				"salt_b64url": strings.Repeat("+", 22),
				"memory_kib":  float64(65536),
				"iterations":  float64(3),
				"parallelism": float64(1),
				"version":     float64(19),
			},
		},
		{
			name: "memory too high",
			params: map[string]any{
				"salt_b64url": strings.Repeat("A", 22),
				"memory_kib":  float64(1048577),
				"iterations":  float64(3),
				"parallelism": float64(1),
				"version":     float64(19),
			},
		},
		{
			name: "fractional numeric",
			params: map[string]any{
				"salt_b64url": strings.Repeat("A", 22),
				"memory_kib":  float64(65536.5),
				"iterations":  float64(3),
				"parallelism": float64(1),
				"version":     float64(19),
			},
		},
		{
			name: "version mismatch",
			params: map[string]any{
				"salt_b64url": strings.Repeat("A", 22),
				"memory_kib":  float64(65536),
				"iterations":  float64(3),
				"parallelism": float64(1),
				"version":     float64(18),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input := base
			input.KDFParams = tc.params
			svc := &Service{repo: &Repo{db: failDB{t: t}}}

			_, err := svc.KeyUpload(context.Background(), input)
			if !errors.Is(err, ErrInvalidKDFParams) {
				t.Fatalf("KeyUpload error = %v, want ErrInvalidKDFParams", err)
			}
		})
	}
}

func TestRingImportNormalizesRecipientEmailBeforeValidation(t *testing.T) {
	accountID := uuid.New()
	var capturedRecipient any
	db := &captureDB{
		queryRowFunc: func(_ context.Context, _ string, args ...any) scanRow {
			capturedRecipient = args[2]
			return scanRow{values: []any{args[0], args[7]}}
		},
	}
	svc := &Service{repo: &Repo{db: db}}

	got, err := svc.RingImport(context.Background(), RingImportInput{
		EmailAccountID: accountID,
		RecipientEmail: "User@Example.COM",
		FingerprintHex: strings.Repeat("a", 40),
		KeyID:          "1234ABCD",
		PubkeyArmored:  strings.Repeat("p", 64),
	})
	if err != nil {
		t.Fatalf("RingImport: %v", err)
	}
	if got.RecipientEmailLower != "user@example.com" {
		t.Fatalf("RecipientEmailLower = %q, want normalized lowercase", got.RecipientEmailLower)
	}
	if capturedRecipient != "user@example.com" {
		t.Fatalf("insert recipient arg = %v, want user@example.com", capturedRecipient)
	}
}

func validKeyUploadInput(accountID uuid.UUID) KeyUploadInput {
	return KeyUploadInput{
		EmailAccountID:       accountID,
		KeyID:                "1234ABCD",
		FingerprintHex:       strings.Repeat("a", 40),
		PubkeyArmored:        strings.Repeat("p", 64),
		PrivateKeyCiphertext: bytes.Repeat([]byte{0x42}, 64),
		PrivateKeyNonce:      bytes.Repeat([]byte{0x24}, 12),
		KDFParams: map[string]any{
			"salt_b64url": strings.Repeat("A", 22),
			"memory_kib":  float64(65536),
			"iterations":  float64(3),
			"parallelism": float64(1),
			"version":     float64(19),
		},
	}
}

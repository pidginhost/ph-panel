package appsdk

import "testing"

func TestValidateJWTSecretRejectsEmptySecret(t *testing.T) {
	if err := ValidateJWTSecret("", false); err == nil {
		t.Fatal("ValidateJWTSecret must reject an empty JWT secret")
	}
	if err := ValidateJWTSecret(" \t\n", false); err == nil {
		t.Fatal("ValidateJWTSecret must reject a whitespace-only JWT secret")
	}
}

func TestValidateJWTSecretAllowsDevSecretOnlyInDevMode(t *testing.T) {
	if err := ValidateJWTSecret(DevJWTSecret, false); err == nil {
		t.Fatal("ValidateJWTSecret must reject the built-in dev secret outside dev mode")
	}
	if err := ValidateJWTSecret(DevJWTSecret, true); err != nil {
		t.Fatalf("ValidateJWTSecret must allow the built-in dev secret in dev mode: %v", err)
	}
}

func TestValidateJWTSecretRejectsDeploymentPlaceholder(t *testing.T) {
	for _, devMode := range []bool{false, true} {
		if err := ValidateJWTSecret("change-me-in-production", devMode); err == nil {
			t.Fatalf("ValidateJWTSecret must reject the deployment placeholder with devMode=%t", devMode)
		}
	}
}

func TestValidateJWTSecretAcceptsRealSecret(t *testing.T) {
	if err := ValidateJWTSecret("b0d568f769d3f8d367ce772fc3b2036377f566203c420e06ed9140b30fc7f917", false); err != nil {
		t.Fatalf("ValidateJWTSecret rejected a random-looking secret: %v", err)
	}
}

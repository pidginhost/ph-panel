package appsdk

import (
	"fmt"
	"strings"
)

// DevJWTSecret is the public signing secret used only for local development.
const DevJWTSecret = "dev-secret-change-in-production"

var unsafeJWTSecrets = map[string]string{
	"change-me-in-production": "deployment placeholder",
}

// ValidateJWTSecret rejects empty or known-public JWT signing secrets. The
// built-in development secret is allowed only when dev mode is explicit.
func ValidateJWTSecret(secret string, devMode bool) error {
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("JWT_SECRET must be set")
	}
	if secret == DevJWTSecret {
		if devMode {
			return nil
		}
		return fmt.Errorf("JWT_SECRET is the built-in dev secret; set JWT_SECRET to a real value (or PHPANEL_DEV_MODE=1 for local development)")
	}
	if reason, ok := unsafeJWTSecrets[secret]; ok {
		return fmt.Errorf("JWT_SECRET is a known unsafe %s; set JWT_SECRET to a real value", reason)
	}
	return nil
}

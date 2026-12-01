// admin-jwt mints a short-lived owner JWT signed with the panel's
// JWT_SECRET. Used by ops scripts (and one-off provisioning runs)
// that need to drive /api/admin/* without enumerating real users.
//
//	JWT_SECRET=$(grep ^JWT_SECRET= /etc/phpanel/panel.env | cut -d= -f2) \
//	  go run ./cmd/admin-jwt
//
// The token expires in 2h and carries role=owner; the auth
// middleware validates signature + reads role/user_id from claims
// (no DB lookup), so a freshly-minted token works against every
// admin handler that gates on RoleOwner.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func main() {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		fmt.Fprintln(os.Stderr, "JWT_SECRET env required")
		os.Exit(1)
	}
	claims := jwt.MapClaims{
		"user_id":  uuid.NewString(),
		"username": "ops-autotest",
		"email":    "ops@example.invalid",
		"role":     "owner",
		"exp":      time.Now().Add(2 * time.Hour).Unix(),
		"iat":      time.Now().Unix(),
		"sub":      "ops-autotest",
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	s, err := tok.SignedString([]byte(secret))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(s)
}

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"

	"github.com/pidginhost/ph-panel/apps/webmail/internal/push"
)

// runGenVAPIDKeys prints a fresh VAPID key pair as webmail.env lines.
// The key id is derived from the public key, so the vapid_key_id stamped
// on push_subscription rows names the exact key a browser subscribed to.
// VAPID_SUBJECT is a deployment contact, not part of the key, and is left
// to the operator.
func runGenVAPIDKeys(w io.Writer) error {
	priv, pub, err := push.GenerateVAPIDKeys()
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(pub))
	_, err = fmt.Fprintf(w, "VAPID_PRIVATE_KEY=%s\nVAPID_PUBLIC_KEY=%s\nVAPID_KEY_ID=%s\n",
		priv, pub, hex.EncodeToString(sum[:8]))
	return err
}

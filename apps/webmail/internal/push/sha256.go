// sha256New is the hash factory HKDF uses. Kept in its own file so
// the streamtoken file stays focused on the token contract; future
// AEAD-sealed token types in this package share this helper.

package push

import (
	"crypto/sha256"
	"hash"
)

func sha256New() hash.Hash { return sha256.New() }

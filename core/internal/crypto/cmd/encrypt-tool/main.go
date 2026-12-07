// Command encrypt-tool exercises the panel's AES-256-GCM helper and prints
// the result as a single hex line. It exists so the webmail module's
// `cryptobox` package can prove wire-format compatibility with
// core/internal/crypto without importing the internal package directly
// (Go forbids that across modules).
//
// Usage:
//
//	go run ./internal/crypto/cmd/encrypt-tool --key <64-hex> --plaintext <str>
//	go run ./internal/crypto/cmd/encrypt-tool --key <64-hex> --ciphertext-hex <hex>
//
// Encrypt mode prints hex(nonce || sealed-body). Decrypt mode prints
// hex(plaintext), which lets tests compare arbitrary bytes without trimming
// or terminal encoding surprises.
package main

import (
	"encoding/hex"
	"flag"
	"fmt"
	"os"

	"github.com/pidginhost/ph-panel/core/internal/crypto"
)

func main() {
	key := flag.String("key", "", "32-byte AES key, hex-encoded (64 chars)")
	plain := flag.String("plaintext", "", "plaintext string to encrypt")
	cipherHex := flag.String("ciphertext-hex", "", "ciphertext hex to decrypt")
	flag.Parse()

	if *key == "" {
		fmt.Fprintln(os.Stderr, "encrypt-tool: --key is required")
		os.Exit(2)
	}
	plainSet := flagWasPassed("plaintext")
	cipherSet := flagWasPassed("ciphertext-hex")
	if plainSet == cipherSet {
		fmt.Fprintln(os.Stderr, "encrypt-tool: pass exactly one of --plaintext or --ciphertext-hex")
		os.Exit(2)
	}
	if cipherSet {
		raw, err := hex.DecodeString(*cipherHex)
		if err != nil {
			fmt.Fprintf(os.Stderr, "encrypt-tool: ciphertext hex: %v\n", err)
			os.Exit(2)
		}
		out, err := crypto.Decrypt(raw, *key)
		if err != nil {
			fmt.Fprintf(os.Stderr, "encrypt-tool: decrypt: %v\n", err)
			os.Exit(1)
		}
		if _, err := fmt.Fprintln(os.Stdout, hex.EncodeToString(out)); err != nil {
			os.Exit(1)
		}
		return
	}
	out, err := crypto.Encrypt([]byte(*plain), *key)
	if err != nil {
		fmt.Fprintf(os.Stderr, "encrypt-tool: %v\n", err)
		os.Exit(1)
	}
	if _, err := fmt.Fprintln(os.Stdout, hex.EncodeToString(out)); err != nil {
		os.Exit(1)
	}
}

func flagWasPassed(name string) bool {
	found := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

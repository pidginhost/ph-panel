// Desktop entry point is now at the module root (main.go).
// This file is kept so that the cmd/desktop directory structure is preserved,
// but Wails uses the root main.go for `wails3 dev` and `wails3 build`.
package main

func main() {
	panic("use the root main.go — run `wails3 dev` from the db-manager root, not from cmd/desktop")
}

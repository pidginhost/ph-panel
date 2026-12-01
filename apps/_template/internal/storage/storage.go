package storage

import "context"

// Storage defines the persistence interface for app data.
// Desktop apps use encrypted JSON files. Web apps use session-backed storage via core API.
type Storage interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Set(ctx context.Context, key string, value []byte) error
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string) ([]string, error)
}

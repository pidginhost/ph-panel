package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/auth"
	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/models"
	"github.com/pidginhost/ph-panel/core/internal/repo"
)

// createOwnerOpts holds the parsed flags for `phpanelctl create-owner`.
type createOwnerOpts struct {
	username string
	email    string
	password string
	force    bool
}

// parseCreateOwnerArgs parses argv for create-owner. username defaults
// to "admin"; email and a password are required. --password-stdin reads
// the password from the first line of stdin instead, keeping it out of
// argv, where any local user can read it through ps or /proc.
func parseCreateOwnerArgs(args []string, stdin io.Reader) (createOwnerOpts, error) {
	fs := flag.NewFlagSet("create-owner", flag.ContinueOnError)
	username := fs.String("username", "admin", "owner username")
	email := fs.String("email", "", "owner email (required)")
	password := fs.String("password", "", "owner password (visible in the process list; prefer --password-stdin)")
	passwordStdin := fs.Bool("password-stdin", false, "read the owner password from the first line of stdin")
	force := fs.Bool("force", false, "update the existing owner's password instead of leaving it unchanged")
	if err := fs.Parse(args); err != nil {
		return createOwnerOpts{}, err
	}
	if *email == "" {
		return createOwnerOpts{}, errors.New("--email is required")
	}
	if *passwordStdin {
		if *password != "" {
			return createOwnerOpts{}, errors.New("--password and --password-stdin are mutually exclusive")
		}
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return createOwnerOpts{}, fmt.Errorf("read password from stdin: %w", err)
		}
		*password = strings.TrimRight(line, "\r\n")
	}
	if *password == "" {
		return createOwnerOpts{}, errors.New("--password or --password-stdin is required")
	}
	return createOwnerOpts{username: *username, email: *email, password: *password, force: *force}, nil
}

// ownerStore is the subset of repo.UserRepo create-owner needs. Declared
// as an interface so applyCreateOwner is unit-testable with a fake.
type ownerStore interface {
	ListByRole(ctx context.Context, role string, limit, offset int) ([]models.User, int, error)
	FindByUsername(ctx context.Context, username string) (*models.User, error)
	Create(ctx context.Context, u *models.User) error
	UpdatePassword(ctx context.Context, id uuid.UUID, passwordHash string) error
}

// applyCreateOwner is the decision logic: create the owner when none
// exists, no-op when one already exists (unless force), and update the
// existing owner's password under force. The system is single-owner, so
// force never creates a second owner. Returns a human-readable status line.
func applyCreateOwner(ctx context.Context, store ownerStore, o createOwnerOpts) (string, error) {
	owners, _, err := store.ListByRole(ctx, models.RoleOwner, 2, 0)
	if err != nil {
		return "", fmt.Errorf("list owners: %w", err)
	}
	if len(owners) > 0 {
		if !o.force {
			return "owner already exists; leaving it unchanged", nil
		}
		// --force: update the existing owner's password. Prefer the owner
		// matching the requested username, else the first existing owner.
		// Never create a second owner.
		target := owners[0]
		for i := range owners {
			if owners[i].Username == o.username {
				target = owners[i]
				break
			}
		}
		hash, err := auth.HashPassword(o.password)
		if err != nil {
			return "", fmt.Errorf("hash password: %w", err)
		}
		if err := store.UpdatePassword(ctx, target.ID, hash); err != nil {
			return "", fmt.Errorf("update owner password: %w", err)
		}
		if target.Username != o.username {
			return fmt.Sprintf("owner %q password updated (requested username %q not found; updated the existing owner)", target.Username, o.username), nil
		}
		return fmt.Sprintf("owner %q password updated", target.Username), nil
	}

	// No owner yet. Guard against a non-owner already holding the username.
	existing, err := store.FindByUsername(ctx, o.username)
	if err != nil {
		return "", fmt.Errorf("look up username %q: %w", o.username, err)
	}
	if existing != nil {
		return "", fmt.Errorf("username %q already exists with role %q, not owner", o.username, existing.Role)
	}
	hash, err := auth.HashPassword(o.password)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	u := &models.User{
		Email:        o.email,
		Username:     o.username,
		PasswordHash: hash,
		Role:         models.RoleOwner,
		DisplayName:  o.username,
		Status:       models.StatusActive,
	}
	if err := store.Create(ctx, u); err != nil {
		return "", fmt.Errorf("create owner: %w", err)
	}
	return fmt.Sprintf("owner %q created (%s)", o.username, o.email), nil
}

// runCreateOwner wires the command to the real UserRepo. Only needs the
// DB (not the encryption keyring/CA that openDeps builds), so it opens
// the connection directly.
func runCreateOwner(args []string) error {
	o, err := parseCreateOwnerArgs(args, os.Stdin)
	if err != nil {
		return err
	}
	cfg := config.Load()
	if cfg.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	database, err := db.Connect(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer func() { _ = database.Close() }()

	msg, err := applyCreateOwner(context.Background(), repo.NewUserRepo(database), o)
	if err != nil {
		return err
	}
	fmt.Println(msg)
	return nil
}

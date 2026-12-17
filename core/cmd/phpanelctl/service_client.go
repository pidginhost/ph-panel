package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pidginhost/ph-panel/core/internal/config"
	"github.com/pidginhost/ph-panel/core/internal/db"
	"github.com/pidginhost/ph-panel/core/internal/serviceaccess"
)

func runServiceClient(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("expected service-client list, create, issue, pause, resume or revoke")
	}
	action := args[0]
	f := flag.NewFlagSet("service-client "+action, flag.ContinueOnError)
	name := f.String("name", "", "billing integration name")
	reseller := f.String("reseller", "", "reseller UUID")
	owner := f.String("owner", "", "direct provider owner UUID")
	node := f.String("node", "", "static node UUID for a direct provider")
	plan := f.String("plan", "", "static plan UUID")
	id := f.String("client", "", "client UUID")
	key := f.String("credential", "", "credential UUID")
	allow := f.String("allow", "", "comma-separated client source addresses or networks")
	until := f.String("expires", "", "credential expiry in RFC3339")
	since := f.String("also-created-since", "", "also revoke derived access from this RFC3339 timestamp")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument")
	}
	var client uuid.UUID
	var err error
	switch action {
	case "list", "create":
	case "issue", "pause", "resume", "revoke":
		client, err = uuid.Parse(*id)
		if err != nil {
			return fmt.Errorf("--client requires a UUID")
		}
	default:
		return fmt.Errorf("unknown service-client command")
	}
	database, err := db.Connect(config.Load().DatabaseURL)
	if err != nil {
		return err
	}
	defer database.Close() //nolint:errcheck
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	m := serviceaccess.Management{DB: database}
	enc := json.NewEncoder(os.Stdout)
	switch action {
	case "list":
		rows, err := m.List(ctx)
		if err != nil {
			return err
		}
		return enc.Encode(rows)
	case "create":
		p, err := uuid.Parse(*plan)
		if err != nil {
			return fmt.Errorf("--plan requires a UUID")
		}
		if *owner != "" || *node != "" {
			uid, uerr := uuid.Parse(*owner)
			nid, nerr := uuid.Parse(*node)
			if *reseller != "" || uerr != nil || nerr != nil || uid == uuid.Nil || nid == uuid.Nil {
				return fmt.Errorf("direct billing requires --owner and --node UUIDs without --reseller")
			}
			c, err := m.CreateDirect(ctx, *name, uid, nid, p)
			if err != nil {
				return err
			}
			return enc.Encode(c)
		}
		user, err := uuid.Parse(*reseller)
		if err != nil || user == uuid.Nil {
			return fmt.Errorf("select --reseller or both --owner and --node")
		}
		c, err := m.Create(ctx, *name, user, p)
		if err != nil {
			return err
		}
		return enc.Encode(c)
	case "issue":
		exp, err := clientDate(*until)
		if err != nil {
			return err
		}
		k, secret, err := m.Issue(ctx, client, strings.Split(*allow, ","), exp)
		if err != nil {
			return err
		}
		return enc.Encode(map[string]any{"credential": k, "secret": secret})
	case "revoke":
		kid, err := uuid.Parse(*key)
		if err != nil {
			return fmt.Errorf("--credential requires a UUID")
		}
		when, err := clientDate(*since)
		if err != nil {
			return err
		}
		return m.Revoke(ctx, client, kid, when)
	default:
		paused := action == "pause"
		return m.Update(ctx, client, &paused, nil, nil)
	}
}
func clientDate(raw string) (*time.Time, error) {
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	return &t, err
}

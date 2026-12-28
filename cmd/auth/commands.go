package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/theaveasso/cnpg/db"
	"github.com/theaveasso/cnpg/internal/auth"
	"github.com/theaveasso/cnpg/internal/platform/audit"
	"github.com/theaveasso/cnpg/internal/platform/authn"
	"github.com/theaveasso/cnpg/internal/platform/cli"
	"github.com/theaveasso/cnpg/internal/platform/config"
	"github.com/theaveasso/cnpg/internal/platform/postgres"
)

// commands do one thing on the database and exit. They sign in as the owner of the tables:
// the service itself may not change roles.
type commands struct {
	grant  *string
	revoke *string
	email  *string
}

func registerCommands() commands {
	return commands{
		grant:  flag.String("grant-role", "", "give the user in -email this `role`, reviewer, and exit"),
		revoke: flag.String("revoke-role", "", "take this `role` away from the user in -email, and exit"),
		email:  flag.String("email", "", "the user for -grant-role and -revoke-role"),
	}
}

func (c commands) given() bool {
	return *c.grant != "" || *c.revoke != ""
}

func (c commands) run(w io.Writer) error {
	if *c.email == "" || (*c.grant != "" && *c.revoke != "") {
		return errors.New("use -grant-role or -revoke-role, with -email")
	}
	role := cmp.Or(*c.grant, *c.revoke)
	if role != authn.RoleReviewer {
		return fmt.Errorf("there is no role %q, only %s", role, authn.RoleReviewer)
	}
	env := config.New(os.LookupEnv)
	url := databaseURL(env)
	if owner := cli.OwnerURL(env, "auth"); owner != "" {
		url = owner
	}
	if err := env.Err(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool, err := postgres.NewPool(ctx, url, 2)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := postgres.CheckSchema(ctx, pool, db.Migrations("auth")); err != nil {
		return err
	}

	store, ctx := auth.NewStore(pool, auth.DefaultLoginLimits()), audit.AsOperator(ctx)
	change, done := store.GrantRole, "is now a"
	if *c.revoke != "" {
		change, done = store.RevokeRole, "is no longer a"
	}
	changed, err := change(ctx, *c.email, role)
	switch {
	case err != nil:
		return err
	case !changed:
		fmt.Fprintln(w, "Nothing to change.")
	default:
		fmt.Fprintf(w, "%s %s %s, from their next token on: within the lifetime of one, or when they sign in again.\n", *c.email, done, role)
	}
	return nil
}

package postgres

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	invalidPassword      = "28P01"
	invalidAuthorization = "28000"
	undefinedObject      = "42704"
	scramIterations      = 4096 // what Postgres uses
)

// allowLogin gives the role in dsn its password from there. The migrations make the role, and
// they can't know the password. owner is who runs the migrations. It changes nothing if the
// role can sign in already, or if both are the same.
func allowLogin(ctx context.Context, owner, dsn string) error {
	app, err := pgx.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("login: parse dsn: %w", err)
	}
	admin, err := pgx.ParseConfig(owner)
	if err != nil {
		return fmt.Errorf("login: parse dsn: %w", err)
	}
	if app.User == admin.User {
		return nil
	}
	app.ConnectTimeout, admin.ConnectTimeout = 5*time.Second, 5*time.Second
	conn, err := pgx.ConnectConfig(ctx, app)
	if err == nil {
		return conn.Close(ctx)
	}
	if !hasCode(err, invalidPassword, invalidAuthorization) {
		return fmt.Errorf("login: %w", err)
	}

	verifier, err := scramVerifier(app.Password)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	owned, err := pgx.ConnectConfig(ctx, admin)
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	defer owned.Close(ctx)
	err = pgx.BeginFunc(ctx, owned, func(tx pgx.Tx) error {
		// Copies of the service take turns: Postgres refuses two changes to a role at once.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('login', 0))`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, fmt.Sprintf("ALTER ROLE %s LOGIN PASSWORD '%s'", pgx.Identifier{app.User}.Sanitize(), verifier))
		return err
	})
	if hasCode(err, undefinedObject) {
		return fmt.Errorf("login: there is no role %s: the migrations make one that is named after the service, like wallet_app", app.User)
	}
	if err != nil {
		return fmt.Errorf("login: set the password of %s: %w", app.User, err)
	}
	if conn, err = pgx.ConnectConfig(ctx, app); err != nil {
		return fmt.Errorf("login: %w", err)
	}
	return conn.Close(ctx)
}

// scramVerifier is what Postgres keeps instead of the password. Making it here means that the
// password can't end up in the server's log.
func scramVerifier(password string) (string, error) {
	if password == "" {
		return "", fmt.Errorf("the database URL has no password")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	salted, err := pbkdf2.Key(sha256.New, password, salt, scramIterations, sha256.Size)
	if err != nil {
		return "", err
	}
	mac := func(message string) []byte {
		h := hmac.New(sha256.New, salted)
		h.Write([]byte(message))
		return h.Sum(nil)
	}
	stored := sha256.Sum256(mac("Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", scramIterations, b64(salt), b64(stored[:]), b64(mac("Server Key"))), nil
}

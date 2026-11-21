package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"anvil/internal/config"
	"anvil/internal/sandbox"
	"anvil/internal/secretbox"
	"anvil/internal/server"
	"anvil/internal/store"

	"github.com/spf13/cobra"
)

// enableAccounts turns on sign-in. While there are no accounts yet it prints a
// setup code: the first-admin page asks for it, so nobody who merely reaches
// the server can claim it.
func enableAccounts(ctx context.Context, srv *server.Server, db *store.SQLite, logger *slog.Logger) error {
	count, err := db.CountUsers(ctx)
	if err != nil {
		return fmt.Errorf("count accounts: %w", err)
	}
	code := ""
	if count == 0 {
		code = strings.ToUpper(strings.TrimSpace(os.Getenv("ANVIL_SETUP_CODE")))
		if code == "" {
			code = server.NewSetupCode()
		}
		logger.Warn("Anvil has no accounts yet. Open the web UI and enter this setup code to create the first administrator, or run `anvil user create --admin` on this host.", "setup_code", code)
	}
	srv.SetAuthStore(db, code)
	enableConnections(srv, db, logger)
	enableEnvironments(srv)
	// An admin created with the CLI takes over work from before accounts.
	return srv.ClaimUnownedFor(ctx)
}

// enableConnections turns on Keys & connections, sign-in providers and the
// credential broker. Stored secrets are encrypted with the master key from
// ANVIL_MASTER_KEY or ANVIL_MASTER_KEY_FILE (default /etc/anvil/master.key),
// created on first start when the directory is writable.
// ANVIL_STORE_CREDENTIALS=false turns storing secrets off entirely.
func enableConnections(srv *server.Server, db *store.SQLite, logger *slog.Logger) {
	var box *secretbox.Box
	reason := ""
	if strings.EqualFold(strings.TrimSpace(os.Getenv("ANVIL_STORE_CREDENTIALS")), "false") {
		reason = "an administrator turned off storing keys (ANVIL_STORE_CREDENTIALS=false)"
	} else {
		path := strings.TrimSpace(os.Getenv("ANVIL_MASTER_KEY_FILE"))
		if path == "" {
			path = "/etc/anvil/master.key"
		}
		loaded, created, err := secretbox.Load(os.Getenv("ANVIL_MASTER_KEY"), path, true)
		switch {
		case err != nil:
			reason = "the master key is not available (" + err.Error() + "). Create it with: head -c 32 /dev/urandom | base64 | sudo tee " + path + " && sudo chown anvil " + path + " && sudo chmod 600 " + path
			logger.Warn("stored keys disabled: master key unavailable", "path", path, "error", err)
		case created:
			box = loaded
			logger.Warn("created a new master key for stored keys; back it up together with the database", "path", path)
		default:
			box = loaded
		}
	}
	srv.SetConnectionStore(db, box, reason)
	srv.SetOAuthStore(db)
	srv.SetSandboxConfigurator(func(ctx context.Context, access server.SandboxAccess) error {
		rewrites := make([]sandbox.AccessRewrite, 0, len(access.GitRewrites))
		for _, rewrite := range access.GitRewrites {
			rewrites = append(rewrites, sandbox.AccessRewrite{To: rewrite.To, From: rewrite.From})
		}
		servers := make([]sandbox.AccessMCPServer, 0, len(access.MCPServers))
		for _, item := range access.MCPServers {
			servers = append(servers, sandbox.AccessMCPServer{Name: item.Name, URL: item.URL})
		}
		return sandbox.ConfigureAccess(ctx, sandbox.Access{SandboxName: access.SandboxName, BrokerURL: access.BrokerURL, Token: access.Token, GitRewrites: rewrites, MCPServers: servers, Env: access.Env, ModelSecrets: access.ModelSecrets})
	})
}

func newUserCommand() *cobra.Command {
	var dbPath string
	cmd := &cobra.Command{
		Use:   "user",
		Short: "Manage Anvil accounts on this host",
	}
	cmd.PersistentFlags().StringVar(&dbPath, "db-path", "", "SQLite database path (default: ANVIL_DB_PATH or "+config.DefaultDBPath+")")
	open := func() (*store.SQLite, error) {
		return store.OpenSQLite(config.LoadServeConfig(config.ServeFlags{DBPath: dbPath}).DBPath)
	}

	var email, name string
	var admin bool
	create := &cobra.Command{
		Use:   "create",
		Short: "Create an account; the password is read from standard input",
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := open()
			if err != nil {
				return cliError(err)
			}
			defer db.Close()
			normalized, err := server.NormalizeEmail(email)
			if err != nil {
				return cliError(err)
			}
			if _, _, err := db.UserByEmail(cmd.Context(), normalized); err == nil {
				return cliError(fmt.Errorf("an account for %s already exists", normalized))
			}
			password, err := readPassword(cmd.InOrStdin(), cmd.ErrOrStderr())
			if err != nil {
				return cliError(err)
			}
			hash, err := server.HashPassword(password)
			if err != nil {
				return cliError(err)
			}
			role := server.RoleMember
			if admin {
				role = server.RoleAdmin
			}
			if strings.TrimSpace(name) == "" {
				name = strings.Split(normalized, "@")[0]
			}
			id, err := server.NewUserID()
			if err != nil {
				return cliError(err)
			}
			user := &server.User{ID: id, Email: normalized, Name: strings.TrimSpace(name), Role: role, CreatedAt: time.Now().UTC()}
			if err := db.CreateUser(cmd.Context(), user, hash); err != nil {
				return cliError(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created %s account for %s. Restart Anvil if this is the first account, so it takes over existing workspaces.\n", role, normalized)
			return nil
		},
	}
	create.Flags().StringVar(&email, "email", "", "email address used to sign in")
	create.Flags().StringVar(&name, "name", "", "display name")
	create.Flags().BoolVar(&admin, "admin", false, "make the account an administrator")
	_ = create.MarkFlagRequired("email")

	var resetEmail string
	reset := &cobra.Command{
		Use:   "reset-password",
		Short: "Set a new password and sign the account out everywhere",
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := open()
			if err != nil {
				return cliError(err)
			}
			defer db.Close()
			normalized, _ := server.NormalizeEmail(resetEmail)
			user, _, err := db.UserByEmail(cmd.Context(), normalized)
			if err != nil {
				return cliError(fmt.Errorf("no account for %s", resetEmail))
			}
			password, err := readPassword(cmd.InOrStdin(), cmd.ErrOrStderr())
			if err != nil {
				return cliError(err)
			}
			hash, err := server.HashPassword(password)
			if err != nil {
				return cliError(err)
			}
			if err := db.SetPasswordHash(cmd.Context(), user.ID, hash); err != nil {
				return cliError(err)
			}
			if err := db.DeleteUserAuthSessions(cmd.Context(), user.ID); err != nil {
				return cliError(err)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Password changed for %s.\n", normalized)
			return nil
		},
	}
	reset.Flags().StringVar(&resetEmail, "email", "", "email address of the account")
	_ = reset.MarkFlagRequired("email")

	list := &cobra.Command{
		Use:   "list",
		Short: "List accounts",
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := open()
			if err != nil {
				return cliError(err)
			}
			defer db.Close()
			users, err := db.ListUsers(cmd.Context())
			if err != nil {
				return cliError(err)
			}
			for _, user := range users {
				state := ""
				if user.Disabled {
					state = " (disabled)"
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s%s\n", user.Email, user.Role, user.Name, state)
			}
			return nil
		},
	}
	cmd.AddCommand(create, reset, list)
	return cmd
}

// readPassword reads one line from stdin, e.g. `printf '%s' "$PW" | anvil user create ...`.
func readPassword(in io.Reader, prompt io.Writer) (string, error) {
	fmt.Fprint(prompt, "Password: ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	fmt.Fprintln(prompt)
	password := strings.TrimRight(line, "\r\n")
	return password, server.ValidatePassword(password)
}

// livepool.go — the live connection shell: pgx pool construction with the
// reference Dal session setup. Behavioral fidelity is the contract — the
// schema-domain connection/* surface reads the server-canonicalized settings
// back through SHOW: search_path composition (declared schemas first,
// public last, deduped first-occurrence), statement_timeout in raw
// milliseconds, application_name quote-escaped, all applied in ONE
// semicolon-joined statement batch on every new connection.

package dal

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// LivePoolConfig — the connection-level configuration mirror of the
// reference Dal constructor options measured by the connection surface.
type LivePoolConfig struct {
	ConnectionString   string
	Schemas            []string
	StatementTimeoutMs int    // 0 — the setting is not applied
	ApplicationName    string // empty — the setting is not applied
	MaxConns           int32  // 0 — pgx default
}

// NewLivePool — construct the pool with the on-connect session setup:
// every fresh connection carries the declared search_path, statement timeout
// and application name before serving its first query.
func NewLivePool(ctx context.Context, cfg LivePoolConfig) (*pgxpool.Pool, error) {
	pgxCfg, err := pgxpool.ParseConfig(cfg.ConnectionString)
	if err != nil {
		return nil, fmt.Errorf("livepool: parse config: %w", err)
	}
	if cfg.MaxConns > 0 {
		pgxCfg.MaxConns = cfg.MaxConns
	}

	// search_path composition — declared schemas first (primary = [0]),
	// public last (extensions resolve unqualified), deduped first-occurrence
	// exactly as the reference spread-Set composition.
	searchPath := dedupPreserveOrder(append(append([]string{}, cfg.Schemas...), "public"))

	pgxCfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		statements := []string{}
		if len(cfg.Schemas) > 0 {
			quoted := make([]string, len(searchPath))
			for i, s := range searchPath {
				quoted[i] = quoteIdent(s)
			}
			statements = append(statements, "SET search_path TO "+strings.Join(quoted, ", "))
		}
		if cfg.StatementTimeoutMs != 0 {
			statements = append(statements, fmt.Sprintf("SET statement_timeout TO %d", cfg.StatementTimeoutMs))
		}
		if cfg.ApplicationName != "" {
			escaped := strings.ReplaceAll(cfg.ApplicationName, `'`, `''`)
			statements = append(statements, "SET application_name TO '"+escaped+"'")
		}
		if len(statements) == 0 {
			return nil
		}
		_, err := conn.Exec(ctx, strings.Join(statements, "; "))
		return err
	}

	return pgxpool.NewWithConfig(ctx, pgxCfg)
}

// dedupPreserveOrder — first-occurrence dedup, order stable.
func dedupPreserveOrder(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

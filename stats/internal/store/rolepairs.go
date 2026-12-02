package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

// RolePolicy is one role's pairs (kan-1103, decision pairs-in-db): Base is
// always admitted; Optin is kept for the Agent roles view to edit. Each list keeps the order it was written in -- Base[0] is
// the role's default.
type RolePolicy struct {
	Base  []string `json:"base"`
	Optin []string `json:"optin"`
}

// ErrInvalidPair is returned by ReplaceRolePairs for a pair not shaped
// <model>/<type>[@<effort>], an empty role, or a pair named twice in a tier.
var ErrInvalidPair = errors.New("store: invalid pair")

// ValidPair reports whether p is shaped <model>/<type>[@<effort>] -- the
// only check an edited pair gets (decision syntax-only-validation).
func ValidPair(p string) bool { return pairShape.MatchString(p) }

var pairShape = regexp.MustCompile(`^[a-z][a-z0-9.-]*/[A-Za-z][A-Za-z0-9._-]*(@[a-z]+)?$`)

// RolePairs returns every role's pairs, keyed by role.
func (s *Store) RolePairs(ctx context.Context) (map[string]RolePolicy, error) {
	rows, err := s.pool.Query(ctx, `SELECT role, tier, pair FROM role_pairs ORDER BY role, tier, position`)
	if err != nil {
		return nil, fmt.Errorf("store: role pairs: %w", err)
	}
	defer rows.Close()
	out := map[string]RolePolicy{}
	for rows.Next() {
		var role, tier, pair string
		if err := rows.Scan(&role, &tier, &pair); err != nil {
			return nil, fmt.Errorf("store: role pairs: %w", err)
		}
		p := out[role]
		if tier == "base" {
			p.Base = append(p.Base, pair)
		} else {
			p.Optin = append(p.Optin, pair)
		}
		out[role] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: role pairs: %w", err)
	}
	for role, p := range out {
		out[role] = p.nonNil()
	}
	return out, nil
}

func (p RolePolicy) nonNil() RolePolicy {
	if p.Base == nil {
		p.Base = []string{}
	}
	if p.Optin == nil {
		p.Optin = []string{}
	}
	return p
}

// ReplaceRolePairs replaces role's base and opt-in pairs whole, in one
// transaction. A malformed pair, or one named twice in a tier, refuses the
// whole write with ErrInvalidPair.
func (s *Store) ReplaceRolePairs(ctx context.Context, role string, base, optin []string) error {
	if role == "" {
		return fmt.Errorf("%w: empty role", ErrInvalidPair)
	}
	for tier, pairs := range map[string][]string{"base": base, "optin": optin} {
		seen := map[string]bool{}
		for _, p := range pairs {
			if !ValidPair(p) {
				return fmt.Errorf("%w: role %q %s pair %q is not <model>/<type>[@<effort>]", ErrInvalidPair, role, tier, p)
			}
			if seen[p] {
				return fmt.Errorf("%w: role %q %s pair %q named twice", ErrInvalidPair, role, tier, p)
			}
			seen[p] = true
		}
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Serialize replaces of one role so two concurrent writes never merge.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('role_pairs:' || $1))`, role); err != nil {
			return fmt.Errorf("store: replace role pairs %q: %w", role, err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM role_pairs WHERE role = $1`, role); err != nil {
			return fmt.Errorf("store: replace role pairs %q: %w", role, err)
		}
		for tier, pairs := range map[string][]string{"base": base, "optin": optin} {
			for i, p := range pairs {
				if _, err := tx.Exec(ctx, `
					INSERT INTO role_pairs (role, tier, pair, position) VALUES ($1, $2, $3, $4)
				`, role, tier, p, i); err != nil {
					return fmt.Errorf("store: replace role pairs %q: %w", role, err)
				}
			}
		}
		return nil
	})
}

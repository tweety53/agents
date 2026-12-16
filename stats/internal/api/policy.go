package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/tweety53/agents/stats/internal/modelpolicy"
	"github.com/tweety53/agents/stats/internal/store"
)

// PolicyStore is the store dependency of the role-pairs endpoints (kan-1103,
// decision pairs-in-db): the store is the pairs' one source, the UI its one
// writer.
type PolicyStore interface {
	RolePairs(ctx context.Context) (map[string]store.RolePolicy, error)
	ReplaceRolePairs(ctx context.Context, role string, base, optin []string) error
}

var _ PolicyStore = (*store.Store)(nil)

type rolePairsDTO struct {
	Base  []string `json:"base"`
	Optin []string `json:"optin"`
}

// policyError writes err's status: a malformed pair 400, anything else mapStoreError's answer.
func (h *policyHandler) policyError(w http.ResponseWriter, action string, err error) {
	switch {
	case errors.Is(err, store.ErrInvalidPair):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		status, msg := mapStoreError(h.logger, action, err)
		writeError(w, status, msg)
	}
}

// policy serves GET /api/v1/policy: {role: {base, optin}}.
func (h *policyHandler) policy(w http.ResponseWriter, r *http.Request) {
	p, err := h.store.RolePairs(r.Context())
	if err != nil {
		h.policyError(w, "read policy", err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

type rolesEditDTO struct {
	Roles map[string]rolePairsDTO `json:"roles"`
}

// putRoles serves POST /api/v1/policy/roles: one edit of several roles' pairs.
// It validates every role first, then writes the pairs; 200 with the whole
// policy.
func (h *policyHandler) putRoles(w http.ResponseWriter, r *http.Request) {
	var dto rolesEditDTO
	if err := decodeJSONBody(w, r, &dto); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(dto.Roles) == 0 {
		writeError(w, http.StatusBadRequest, "no roles to edit")
		return
	}
	roles := make([]string, 0, len(dto.Roles))
	for role, p := range dto.Roles {
		if role == "main" || modelpolicy.Does(role) == "" {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("role %q is not an editable row of the Allowed pairs table", role))
			return
		}
		if len(p.Base) == 0 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("role %q needs at least one main pair", role))
			return
		}
		for _, pair := range append(append([]string{}, p.Base...), p.Optin...) {
			if !store.ValidPair(pair) {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("role pair %q is not <model>/<type>[@<effort>]", pair))
				return
			}
		}
		roles = append(roles, role)
	}
	for _, role := range roles {
		if err := h.store.ReplaceRolePairs(r.Context(), role, dto.Roles[role].Base, dto.Roles[role].Optin); err != nil {
			h.policyError(w, "replace role pairs", err)
			return
		}
	}
	h.policy(w, r)
}

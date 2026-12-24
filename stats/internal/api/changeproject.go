package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/tweety53/agents/stats/internal/store"
)

// changeFinder is the one store call ChangeProject needs.
type changeFinder interface {
	FindChangesByName(ctx context.Context, name string) ([]store.Change, error)
}

// ChangeProject returns the project a stage mark or record write for the
// change named name lands on; a caller sends its own checkout's project,
// which may be another repository's. projectKey wins when it holds a row of
// that name (any state); else the one other project with an unfinished row of
// it; else projectKey (several are never guessed between).
func ChangeProject(ctx context.Context, find changeFinder, projectKey, name string) (string, error) {
	if name == "" {
		return projectKey, nil
	}
	rows, err := find.FindChangesByName(ctx, name)
	if err != nil {
		return "", err
	}
	other := ""
	unfinished := 0
	for _, c := range rows {
		if c.ProjectKey == projectKey {
			return projectKey, nil
		}
		if c.State != store.StateFinished {
			other = c.ProjectKey
			unfinished++
		}
	}
	if unfinished == 1 {
		return other, nil
	}
	return projectKey, nil
}

// withChangeProject re-keys a {project}/{change} route's project path value
// by ChangeProject before h runs.
func withChangeProject(find changeFinder, logger *slog.Logger, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		project, err := ChangeProject(r.Context(), find, r.PathValue("project"), r.PathValue("change"))
		if err != nil {
			status, msg := mapStoreError(logger, "resolve the project of "+r.PathValue("change"), err)
			writeError(w, status, msg)
			return
		}
		r.SetPathValue("project", project)
		h(w, r)
	}
}

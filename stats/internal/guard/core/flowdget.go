package core

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"time"
)

// GetJSON GETs flowd's path (FlowAddr) and decodes its JSON body; err on a transport failure, a
// non-2xx status, a body that is no JSON or past bound (0 is none).
func GetJSON(env Env, path string, bound time.Duration) (any, error) {
	var tr http.RoundTripper = &http.Transport{}
	if env.HTTP != nil {
		tr = env.HTTP
	}
	resp, err := (&http.Client{Timeout: bound, Transport: tr}).Get(FlowAddr(env) + path)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	var v any
	return v, dec.Decode(&v)
}

// ProjectKey is the store's project key for a main checkout: stats/internal/fallback/projectkey.go
// ProjectKey. "" for "".
func ProjectKey(main string) string {
	if main == "" {
		return ""
	}
	sum := sha1.Sum([]byte(main))
	return filepath.Base(main) + "-" + hex.EncodeToString(sum[:])[:8]
}

// ProjectRoots is each registered project's main checkout by key; nil when the store does not
// answer.
func ProjectRoots(env Env, bound time.Duration) map[string]string {
	v, err := GetJSON(env, "/api/v1/projects", bound)
	body, _ := v.(map[string]any)
	if err != nil || body == nil {
		return nil
	}
	roots, _ := body["roots"].(map[string]any)
	out := map[string]string{}
	for k, p := range roots {
		out[k], _ = p.(string)
	}
	return out
}

// HoldsChange is whether flowd holds change under the project of main checkout main.
func HoldsChange(env Env, main, change string, bound time.Duration) (map[string]any, bool) {
	v, err := GetJSON(env, "/api/v1/changes/"+url.PathEscape(ProjectKey(main))+"/"+url.PathEscape(change), bound)
	m, _ := v.(map[string]any)
	return m, err == nil
}

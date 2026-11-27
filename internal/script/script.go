// Package script: upstream fetch, SHA256 pinning, local cache and rendering of
// the PowerShell bootstrap. Everything the client executes comes from this
// server's own storage - no redirect / CNAME / alias to the upstream.
package script

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mas-panel/internal/store"
)

// DefaultTemplate is injected from the embedded bootstrap.ps1.
var DefaultTemplate string

func ContentPath(st *store.Store, id string) string {
	return filepath.Join(st.Dir(), "scripts", sanitizeID(id)+".cmd")
}

func sanitizeID(id string) string {
	var b strings.Builder
	for _, r := range id {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "default"
	}
	return b.String()
}

func hashBytes(b []byte) string {
	s := sha256.Sum256(b)
	return strings.ToUpper(hex.EncodeToString(s[:]))
}

// Sync fetches the script from one of the configured upstreams, verifies the
// pinned hash, and atomically replaces the local cache. It returns the hash.
func Sync(st *store.Store, id string) (string, error) {
	p, ok := st.ScriptByID(id)
	if !ok {
		return "", fmt.Errorf("script profile %q not found", id)
	}
	urls := append([]string(nil), p.UpstreamURLs...)
	shuffle(urls)
	if len(urls) == 0 {
		return "", fmt.Errorf("no upstream URL configured for %q", id)
	}
	client := &http.Client{Timeout: 45 * time.Second}
	var lastErr error
	for _, u := range urls {
		req, err := http.NewRequest(http.MethodGet, u, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("User-Agent", "mas-panel/1.0 (+self-hosted distributor)")
		req.Header.Set("Cache-Control", "no-cache")
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		_ = resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK || len(body) < 1024 {
			lastErr = fmt.Errorf("%s -> HTTP %d, %d bytes", u, resp.StatusCode, len(body))
			continue
		}
		h := hashBytes(body)
		if p.ExpectedHash != "" && !strings.EqualFold(p.ExpectedHash, h) {
			lastErr = fmt.Errorf("hash mismatch from %s: got %s, pinned %s", u, h, p.ExpectedHash)
			continue
		}
		path := ContentPath(st, id)
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, body, 0o644); err != nil {
			return "", err
		}
		if err := os.Rename(tmp, path); err != nil {
			return "", err
		}
		now := time.Now().Unix()
		err = st.Update(func(s *store.State) error {
			for i := range s.Scripts {
				if s.Scripts[i].ID == id {
					s.Scripts[i].ContentHash = h
					s.Scripts[i].ContentSize = int64(len(body))
					s.Scripts[i].FetchedAt = now
					s.Scripts[i].LastError = ""
					return nil
				}
			}
			return fmt.Errorf("script profile disappeared during sync")
		})
		if err != nil {
			return "", err
		}
		st.AppendLog("audit", map[string]any{
			"ts": now, "event": "script_sync", "level": "info", "actor": "system",
			"detail": fmt.Sprintf("%s <- %s (%d bytes, %s)", id, u, len(body), h[:16]),
		})
		return h, nil
	}
	err := fmt.Errorf("all upstreams failed: %v", lastErr)
	_ = st.Update(func(s *store.State) error {
		for i := range s.Scripts {
			if s.Scripts[i].ID == id {
				s.Scripts[i].LastError = err.Error()
			}
		}
		return nil
	})
	st.AppendLog("audit", map[string]any{
		"ts": time.Now().Unix(), "event": "script_sync_failed", "level": "error",
		"actor": "system", "detail": err.Error(),
	})
	return "", err
}

// SaveContent installs operator-supplied content (pasted or uploaded in the
// panel). When no hash is pinned, the hash of the supplied content becomes the
// new pin for the bootstrap integrity check.
func SaveContent(st *store.Store, id string, b []byte) (string, error) {
	if len(b) < 1 {
		return "", fmt.Errorf("empty script content")
	}
	p, ok := st.ScriptByID(id)
	if !ok {
		return "", fmt.Errorf("script profile %q not found", id)
	}
	h := hashBytes(b)
	if p.ExpectedHash != "" && p.VerifyHash && !strings.EqualFold(p.ExpectedHash, h) {
		return "", fmt.Errorf("content hash %s does not match pinned hash %s (clear the pin or disable hash verification first)", h, p.ExpectedHash)
	}
	path := ContentPath(st, id)
	if err := os.WriteFile(path+".tmp", b, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return "", err
	}
	err := st.Update(func(s *store.State) error {
		for i := range s.Scripts {
			if s.Scripts[i].ID == id {
				s.Scripts[i].ContentHash = h
				s.Scripts[i].ContentSize = int64(len(b))
				s.Scripts[i].FetchedAt = time.Now().Unix()
				s.Scripts[i].LastError = ""
				if s.Scripts[i].ExpectedHash == "" {
					s.Scripts[i].ExpectedHash = h
				}
				return nil
			}
		}
		return fmt.Errorf("script profile %q not found", id)
	})
	return h, err
}

func LoadContent(st *store.Store, id string) ([]byte, string, error) {
	p, ok := st.ScriptByID(id)
	if !ok {
		return nil, "", fmt.Errorf("script profile %q not found", id)
	}
	b, err := os.ReadFile(ContentPath(st, id))
	if err != nil {
		return nil, p.ContentHash, fmt.Errorf("local script cache is empty; run Sync or paste content in the panel: %w", err)
	}
	return b, p.ContentHash, nil
}

// SyncAll is used by cron and at boot. It never aborts the whole loop on one
// failing profile.
func SyncAll(st *store.Store) {
	for _, p := range st.Get().Scripts {
		if p.AutoSync && len(p.UpstreamURLs) > 0 {
			_, _ = Sync(st, p.ID)
		}
	}
}

func shuffle(a []string) {
	for i := len(a) - 1; i > 0; i-- {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			break
		}
		j := int(n.Int64())
		a[i], a[j] = a[j], a[i]
	}
}

// ---------- bootstrap rendering ----------

type RenderParams struct {
	BaseURL    string
	ProfileID  string
	ScriptHash string
	BrandName  string
	HelpURL    string
	VerifyHash bool
}

func psQuote(s string) string { return strings.ReplaceAll(s, "'", "''") }

// Render produces the exact text returned by `irm https://<domain> | iex`.
func Render(template string, p RenderParams) string {
	if strings.TrimSpace(template) == "" {
		template = DefaultTemplate
	}
	urls := []string{
		p.BaseURL + "/aio.cmd?s=" + p.ProfileID,
		p.BaseURL + "/api/public/script/" + p.ProfileID,
	}
	var ub strings.Builder
	for i, u := range urls {
		ub.WriteString("        '")
		ub.WriteString(psQuote(u))
		ub.WriteString("'")
		if i < len(urls)-1 {
			ub.WriteString(",")
		}
		ub.WriteString("\n")
	}
	verify := "$false"
	if p.VerifyHash && p.ScriptHash != "" {
		verify = "$true"
	}
	repl := strings.NewReplacer(
		"{{BRAND_NAME}}", psQuote(p.BrandName),
		"{{GENERATED_AT}}", time.Now().Format(time.RFC3339),
		"{{BASE_URL}}", psQuote(p.BaseURL),
		"{{HELP_URL}}", psQuote(p.HelpURL),
		"{{SCRIPT_URLS}}", strings.TrimSuffix(ub.String(), "\n"),
		"{{VERIFY_HASH}}", verify,
		"{{SCRIPT_HASH}}", p.ScriptHash,
	)
	return repl.Replace(template)
}

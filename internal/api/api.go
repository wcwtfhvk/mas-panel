// Package api wires the public distributor endpoints and the management API.
package api

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"golang.org/x/crypto/bcrypt"

	"mas-panel/internal/auth"
	"mas-panel/internal/cert"
	"mas-panel/internal/config"
	"mas-panel/internal/script"
	"mas-panel/internal/store"
	"mas-panel/internal/web"
)

type API struct {
	st        *store.Store
	auth      *auth.Auth
	cert      *cert.Manager
	opts      config.Options
	version   string
	startedAt time.Time
	cron      *cron.Cron
}

func New(st *store.Store, a *auth.Auth, cm *cert.Manager, opts config.Options, version string) *API {
	return &API{
		st: st, auth: a, cert: cm, opts: opts, version: version,
		startedAt: time.Now(),
	}
}

// ---------- helpers ----------

func jsonOK(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(v)
}

func jsonErr(w http.ResponseWriter, code int, err any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": fmt.Sprint(err)})
}

func decode(r *http.Request, v any) error {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 8<<20))
	return dec.Decode(v)
}

func (a *API) audit(r *http.Request, event, detail string) {
	actor := "anonymous"
	if u, ok := auth.UserFromContext(r); ok {
		actor = u.Username
	}
	a.st.AppendLog("audit", map[string]any{
		"ts": time.Now().Unix(), "event": event, "level": "info",
		"actor": actor, "ip": auth.ClientIP(r), "detail": detail,
	})
}

func hostOnly(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

func isLocalOrIP(h string) bool {
	return h == "localhost" || net.ParseIP(h) != nil
}

func (a *API) baseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if x := r.Header.Get("X-Forwarded-Proto"); x != "" {
		scheme = strings.TrimSpace(strings.Split(x, ",")[0])
	}
	host := r.Host
	if x := r.Header.Get("X-Forwarded-Host"); x != "" {
		host = strings.TrimSpace(strings.Split(x, ",")[0])
	}
	return scheme + "://" + host
}

func (a *API) profileFor(r *http.Request) store.ScriptProfile {
	id := r.URL.Query().Get("s")
	if id == "" {
		id = r.PathValue("id")
	}
	if id != "" {
		if p, ok := a.st.ScriptByID(id); ok {
			return p
		}
	}
	if d, ok := a.st.DomainAllowed(hostOnly(r.Host)); ok && d.ScriptID != "" {
		if p, ok := a.st.ScriptByID(d.ScriptID); ok {
			return p
		}
	}
	all := a.st.Get().Scripts
	if len(all) > 0 {
		return all[0]
	}
	return store.ScriptProfile{ID: "default"}
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (s *statusWriter) WriteHeader(c int) { s.code = c; s.ResponseWriter.WriteHeader(c) }
func (s *statusWriter) Write(b []byte) (int, error) {
	if s.code == 0 {
		s.code = 200
	}
	return s.ResponseWriter.Write(b)
}

// ---------- router ----------

func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()

	// public distributor
	mux.HandleFunc("GET /", a.handleRoot)
	mux.HandleFunc("GET /ps1", a.handleBootstrap)
	mux.HandleFunc("GET /aio.cmd", a.handleScriptContent)
	mux.HandleFunc("GET /api/public/script/{id}", a.handleScriptContent)
	mux.HandleFunc("GET /api/public/bootstrap/{id}", a.handleBootstrap)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		jsonOK(w, map[string]any{"status": "ok", "version": a.version, "uptime_seconds": int(time.Since(a.startedAt).Seconds())})
	})

	// panel assets
	mux.HandleFunc("GET /panel", a.serveIndex)
	mux.HandleFunc("GET /panel/", a.serveIndex)
	mux.HandleFunc("GET /admin", a.serveIndex)
	mux.HandleFunc("GET /assets/{name}", a.serveAsset)

	// auth
	mux.HandleFunc("POST /api/auth/login", a.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", a.auth.Require(a.handleLogout))
	mux.HandleFunc("GET /api/auth/me", a.auth.Require(a.handleMe))
	mux.HandleFunc("POST /api/auth/password", a.auth.Require(a.handleChangePassword))
	mux.HandleFunc("POST /api/auth/2fa/setup", a.auth.Require(a.handle2FASetup))
	mux.HandleFunc("POST /api/auth/2fa/enable", a.auth.Require(a.handle2FAEnable))
	mux.HandleFunc("POST /api/auth/2fa/disable", a.auth.Require(a.handle2FADisable))

	// overview / logs / system
	mux.HandleFunc("GET /api/overview", a.auth.Require(a.handleOverview))
	mux.HandleFunc("GET /api/logs/{kind}", a.auth.Require(a.handleLogs))
	mux.HandleFunc("GET /api/system/info", a.auth.Require(a.handleSystemInfo))
	mux.HandleFunc("POST /api/system/backup", a.auth.AdminOnly(a.handleBackup))
	mux.HandleFunc("GET /api/system/export", a.auth.AdminOnly(a.handleExport))
	mux.HandleFunc("POST /api/system/restore", a.auth.AdminOnly(a.handleRestore))
	mux.HandleFunc("POST /api/system/reload-cert", a.auth.AdminOnly(a.handleReloadCert))

	// domains
	mux.HandleFunc("GET /api/domains", a.auth.Require(a.handleDomainsList))
	mux.HandleFunc("POST /api/domains", a.auth.AdminOnly(a.handleDomainCreate))
	mux.HandleFunc("PUT /api/domains/{id}", a.auth.AdminOnly(a.handleDomainUpdate))
	mux.HandleFunc("DELETE /api/domains/{id}", a.auth.AdminOnly(a.handleDomainDelete))
	mux.HandleFunc("POST /api/domains/{id}/primary", a.auth.AdminOnly(a.handleDomainPrimary))

	// certificates
	mux.HandleFunc("GET /api/cert/status", a.auth.Require(a.handleCertStatus))
	mux.HandleFunc("PUT /api/cert/settings", a.auth.AdminOnly(a.handleCertSettings))
	mux.HandleFunc("POST /api/cert/renew", a.auth.AdminOnly(a.handleCertRenew))
	mux.HandleFunc("POST /api/cert/upload", a.auth.AdminOnly(a.handleCertUpload))
	mux.HandleFunc("POST /api/cert/webhook/test", a.auth.AdminOnly(a.handleCertWebhookTest))

	// script profiles
	mux.HandleFunc("GET /api/scripts", a.auth.Require(a.handleScriptsList))
	mux.HandleFunc("POST /api/scripts", a.auth.AdminOnly(a.handleScriptCreate))
	mux.HandleFunc("GET /api/scripts/{id}", a.auth.Require(a.handleScriptGet))
	mux.HandleFunc("PUT /api/scripts/{id}", a.auth.AdminOnly(a.handleScriptUpdate))
	mux.HandleFunc("DELETE /api/scripts/{id}", a.auth.AdminOnly(a.handleScriptDelete))
	mux.HandleFunc("POST /api/scripts/{id}/sync", a.auth.AdminOnly(a.handleScriptSync))
	mux.HandleFunc("POST /api/scripts/{id}/content", a.auth.AdminOnly(a.handleScriptSetContent))
	mux.HandleFunc("GET /api/scripts/{id}/content", a.auth.Require(a.handleScriptGetContent))
	mux.HandleFunc("GET /api/scripts/{id}/preview", a.auth.Require(a.handleScriptPreview))

	// users / security / settings
	mux.HandleFunc("GET /api/users", a.auth.AdminOnly(a.handleUsersList))
	mux.HandleFunc("POST /api/users", a.auth.AdminOnly(a.handleUserCreate))
	mux.HandleFunc("PUT /api/users/{id}", a.auth.AdminOnly(a.handleUserUpdate))
	mux.HandleFunc("DELETE /api/users/{id}", a.auth.AdminOnly(a.handleUserDelete))
	mux.HandleFunc("GET /api/settings", a.auth.Require(a.handleSettingsGet))
	mux.HandleFunc("PUT /api/settings", a.auth.AdminOnly(a.handleSettingsUpdate))
	mux.HandleFunc("GET /api/security", a.auth.AdminOnly(a.handleSecurityGet))
	mux.HandleFunc("PUT /api/security", a.auth.AdminOnly(a.handleSecurityUpdate))

	// any other /api/* path => JSON 404 instead of the bootstrap script
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, r *http.Request) { jsonErr(w, 404, "not found") })
	mux.HandleFunc("POST /api/", func(w http.ResponseWriter, r *http.Request) { jsonErr(w, 404, "not found") })
	mux.HandleFunc("PUT /api/", func(w http.ResponseWriter, r *http.Request) { jsonErr(w, 404, "not found") })
	mux.HandleFunc("DELETE /api/", func(w http.ResponseWriter, r *http.Request) { jsonErr(w, 404, "not found") })

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.TLS != nil {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		h := hostOnly(r.Host)
		if a.st.Get().Server.StrictHost && !isLocalOrIP(h) {
			if _, ok := a.st.DomainAllowed(h); !ok {
				jsonErr(sw, http.StatusNotFound, "host not allowed")
				a.logAccess(r, sw.code)
				return
			}
		}
		mux.ServeHTTP(sw, r)
		a.logAccess(r, sw.code)
	})
}

func (a *API) logAccess(r *http.Request, code int) {
	if code == 0 {
		code = 200
	}
	if strings.HasPrefix(r.URL.Path, "/assets/") {
		return
	}
	a.st.AppendLog("access", map[string]any{
		"ts": time.Now().Unix(), "ip": auth.ClientIP(r), "host": r.Host,
		"method": r.Method, "path": r.URL.RequestURI(), "code": code,
		"ua": r.UserAgent(),
	})
}

// ---------- public distributor ----------

func (a *API) handleRoot(w http.ResponseWriter, r *http.Request) {
	acceptHTML := strings.Contains(r.Header.Get("Accept"), "text/html")
	if r.URL.Query().Get("raw") == "1" || !acceptHTML || !a.st.Get().Server.ShowPublicPage {
		a.handleBootstrap(w, r)
		return
	}
	p := a.profileFor(r)
	base := a.baseURL(r)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, publicPage(a.st.Get().Server.SiteName, base, p))
}

func (a *API) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	p := a.profileFor(r)
	base := a.baseURL(r)
	tmpl := p.Template
	hash := p.ContentHash
	if p.ExpectedHash != "" {
		hash = p.ExpectedHash
	}
	out := script.Render(tmpl, script.RenderParams{
		BaseURL: base, ProfileID: p.ID, ScriptHash: hash,
		BrandName: p.BrandName, HelpURL: p.HelpURL, VerifyHash: p.VerifyHash,
	})
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, out)
}

func (a *API) handleScriptContent(w http.ResponseWriter, r *http.Request) {
	p := a.profileFor(r)
	b, _, err := script.LoadContent(a.st, p.ID)
	if err != nil {
		jsonErr(w, http.StatusServiceUnavailable, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Header().Set("Cache-Control", "public, max-age=300")
	_, _ = w.Write(b)
}

func (a *API) serveIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(web.IndexHTML))
}

func (a *API) serveAsset(w http.ResponseWriter, r *http.Request) {
	var body, ct string
	switch r.PathValue("name") {
	case "app.js":
		body, ct = web.AppJS, "application/javascript; charset=utf-8"
	case "style.css":
		body, ct = web.StyleCSS, "text/css; charset=utf-8"
	case "bootstrap.ps1":
		body, ct = web.BootstrapPS1, "text/plain; charset=utf-8"
	default:
		jsonErr(w, 404, "not found")
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, body)
}

func publicPage(site, base string, p store.ScriptProfile) string {
	cmd := "irm " + base + " | iex"
	doh := "iex (curl.exe -s --doh-url https://1.1.1.1/dns-query " + base + " | Out-String)"
	return `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>` + htmlEsc(site) + `</title><style>
:root{color-scheme:light}*{box-sizing:border-box}body{margin:0;font:15px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI","Microsoft YaHei",sans-serif;background:#f5f7fa;color:#1f2937}
.wrap{max-width:820px;margin:0 auto;padding:56px 20px}.card{background:#fff;border:1px solid #e5e7eb;border-radius:14px;padding:32px;box-shadow:0 6px 24px rgba(16,24,40,.06)}
h1{font-size:24px;margin:0 0 6px}.sub{color:#6b7280;margin:0 0 28px}.label{font-size:12px;text-transform:uppercase;letter-spacing:.08em;color:#6b7280;margin:22px 0 8px}
.cmd{display:flex;align-items:center;gap:12px;background:#0f172a;color:#e2e8f0;border-radius:10px;padding:14px 16px;font:14px/1.4 Consolas,Menlo,monospace;word-break:break-all}
.cmd button{flex:none;background:#2563eb;border:0;color:#fff;border-radius:6px;padding:7px 12px;cursor:pointer;font-size:12px}
.meta{display:flex;flex-wrap:wrap;gap:12px;margin-top:26px;color:#6b7280;font-size:12px}.meta span{background:#f3f4f6;border-radius:6px;padding:5px 10px}
a{color:#2563eb;text-decoration:none}.foot{margin-top:24px;color:#9ca3af;font-size:12px}
</style></head><body><div class="wrap"><div class="card">
<h1>` + htmlEsc(site) + `</h1><p class="sub">Self-hosted script distributor · ` + htmlEsc(base) + `</p>
<div class="label">PowerShell 一键命令</div><div class="cmd"><code id="c1">` + htmlEsc(cmd) + `</code><button onclick="cp('c1')">复制</button></div>
<div class="label">备用命令（DoH）</div><div class="cmd"><code id="c2">` + htmlEsc(doh) + `</code><button onclick="cp('c2')">复制</button></div>
<div class="meta"><span>Profile: ` + htmlEsc(p.Name) + `</span><span>SHA256: ` + htmlEsc(shortHash(p.ContentHash)) + `</span><span><a href="/panel">管理后台</a></span></div>
<p class="foot">脚本内容由本站服务器直接提供，未做域名别名或跳转。</p>
</div></div><script>
function cp(id){var t=document.getElementById(id).innerText;navigator.clipboard.writeText(t).then(function(){alert('已复制')})}
</script></body></html>`
}

func shortHash(h string) string {
	if len(h) > 16 {
		return h[:16] + "…"
	}
	if h == "" {
		return "not synced"
	}
	return h
}

func htmlEsc(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	return r.Replace(s)
}

// ---------- auth ----------

func (a *API) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if !a.auth.Limiter.Allow(ip) {
		jsonErr(w, http.StatusTooManyRequests, "too many login attempts from this IP")
		return
	}
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTP     string `json:"totp"`
	}
	if decode(r, &in) != nil || in.Username == "" || in.Password == "" {
		jsonErr(w, 400, "username and password are required")
		return
	}
	u, token, err := a.auth.Authenticate(in.Username, in.Password, in.TOTP, ip)
	if err != nil {
		code := http.StatusUnauthorized
		if errors.Is(err, auth.Err2FARequired) {
			code = 428
		}
		if errors.Is(err, auth.ErrLocked) {
			code = 429
		}
		a.st.AppendLog("audit", map[string]any{
			"ts": time.Now().Unix(), "event": "login_failed", "level": "warn",
			"actor": in.Username, "ip": ip, "detail": err.Error(),
		})
		jsonErr(w, code, err)
		return
	}
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	auth.SetTokenCookie(w, token, a.st.Get().Security.SessionHours, secure)
	a.st.AppendLog("audit", map[string]any{
		"ts": time.Now().Unix(), "event": "login", "level": "info",
		"actor": u.Username, "ip": ip, "detail": "login success",
	})
	jsonOK(w, map[string]any{"token": token, "user": u.Public()})
}

func (a *API) handleLogout(w http.ResponseWriter, r *http.Request) {
	auth.ClearTokenCookie(w)
	a.audit(r, "logout", "session closed")
	jsonOK(w, map[string]any{"ok": true})
}

func (a *API) handleMe(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFromContext(r)
	jsonOK(w, u.Public())
}

func (a *API) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Old string `json:"old_password"`
		New string `json:"new_password"`
	}
	if decode(r, &in) != nil || len(in.New) < 8 {
		jsonErr(w, 400, "new_password must be at least 8 characters")
		return
	}
	u, _ := auth.UserFromContext(r)
	if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(in.Old)) != nil {
		jsonErr(w, 400, "old password is wrong")
		return
	}
	h, err := store.HashPassword(in.New)
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	err = a.st.Update(func(s *store.State) error {
		for i := range s.Users {
			if s.Users[i].ID == u.ID {
				s.Users[i].PasswordHash = h
				return nil
			}
		}
		return errors.New("user not found")
	})
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "password_changed", "password updated")
	jsonOK(w, map[string]any{"ok": true})
}

func (a *API) handle2FASetup(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFromContext(r)
	secret, err := auth.NewTOTPSecret()
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	uri := auth.OTPAuthURI(a.st.Get().Server.SiteName, u.Username, secret)
	qr, err := auth.QRDataURI(uri)
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	jsonOK(w, map[string]any{"secret": secret, "uri": uri, "qr": qr})
}

func (a *API) handle2FAEnable(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Secret string `json:"secret"`
		Code   string `json:"code"`
	}
	if decode(r, &in) != nil || !auth.VerifyTOTP(in.Secret, in.Code) {
		jsonErr(w, 400, "invalid 2FA code")
		return
	}
	u, _ := auth.UserFromContext(r)
	err := a.st.Update(func(s *store.State) error {
		for i := range s.Users {
			if s.Users[i].ID == u.ID {
				s.Users[i].TOTPSecret = in.Secret
				s.Users[i].TOTPEnabled = true
				return nil
			}
		}
		return errors.New("user not found")
	})
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "2fa_enabled", "TOTP bound to account")
	jsonOK(w, map[string]any{"ok": true})
}

func (a *API) handle2FADisable(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if decode(r, &in) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	u, _ := auth.UserFromContext(r)
	if !auth.VerifyTOTP(u.TOTPSecret, in.Code) {
		jsonErr(w, 400, "invalid 2FA code")
		return
	}
	if a.st.Get().Security.Enforce2FA {
		jsonErr(w, 400, "2FA is enforced globally; disable it in security settings first")
		return
	}
	err := a.st.Update(func(s *store.State) error {
		for i := range s.Users {
			if s.Users[i].ID == u.ID {
				s.Users[i].TOTPEnabled = false
				s.Users[i].TOTPSecret = ""
				return nil
			}
		}
		return errors.New("user not found")
	})
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "2fa_disabled", "TOTP removed")
	jsonOK(w, map[string]any{"ok": true})
}

// ---------- overview / logs / system ----------

func (a *API) handleOverview(w http.ResponseWriter, r *http.Request) {
	st := a.st.Get()
	cs := a.cert.Status()
	access := a.st.ReadLogs("access", 1000)
	auditLogs := a.st.ReadLogs("audit", 20)
	today := time.Now().Format("2006-01-02")
	reqs, psHits := 0, 0
	for _, e := range access {
		d, _ := e["ts"].(float64)
		if time.Unix(int64(d), 0).Format("2006-01-02") == today {
			reqs++
			p, _ := e["path"].(string)
			if p == "/" || p == "/ps1" || strings.HasPrefix(p, "/aio.cmd") {
				psHits++
			}
		}
	}
	profiles := make([]map[string]any, 0, len(st.Scripts))
	for _, p := range st.Scripts {
		profiles = append(profiles, map[string]any{
			"id": p.ID, "name": p.Name, "content_hash": p.ContentHash,
			"content_size": p.ContentSize, "fetched_at": p.FetchedAt,
			"last_error": p.LastError, "auto_sync": p.AutoSync,
		})
	}
	jsonOK(w, map[string]any{
		"site_name":      st.Server.SiteName,
		"version":        a.version,
		"started_at":     a.startedAt.Unix(),
		"uptime_seconds": int(time.Since(a.startedAt).Seconds()),
		"primary_domain": a.st.PrimaryDomain(),
		"listen": map[string]any{
			"http_port": a.opts.Port, "tls_port": a.opts.TLSPort,
			"acme_http_port": a.opts.HTTPPort, "tls_enabled": a.opts.TLSEnabled,
			"cert_mode": a.cert.Mode(),
		},
		"counts": map[string]any{
			"domains": len(st.Domains), "users": len(st.Users),
			"scripts": len(st.Scripts), "requests_today": reqs, "bootstrap_hits_today": psHits,
		},
		"cert":        cs,
		"scripts":     profiles,
		"audit":       auditLogs,
		"strict_host": st.Server.StrictHost,
		"command":     "irm https://" + a.st.PrimaryDomain() + " | iex",
	})
}

func (a *API) handleLogs(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	if kind != "access" && kind != "audit" {
		jsonErr(w, 400, "unknown log kind")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	jsonOK(w, map[string]any{"items": a.st.ReadLogs(kind, limit), "kind": kind})
}

func (a *API) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	host, _ := os.Hostname()
	jsonOK(w, map[string]any{
		"version": a.version, "go": runtime.Version(), "os": runtime.GOOS,
		"arch": runtime.GOARCH, "hostname": host,
		"data_dir": a.st.Dir(), "state_file": a.st.Path(),
		"started_at": a.startedAt.Unix(), "timezone": a.st.Get().Server.TimeZone,
		"time": time.Now().Format(time.RFC3339),
		"endpoints": []string{
			"GET /  (irm bootstrap)", "GET /ps1", "GET /aio.cmd",
			"GET /api/public/script/{id}", "GET /panel", "GET /health",
		},
	})
}

func (a *API) handleBackup(w http.ResponseWriter, r *http.Request) {
	p, err := a.st.Backup()
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "backup", p)
	jsonOK(w, map[string]any{"path": p, "ok": true})
}

func (a *API) handleExport(w http.ResponseWriter, r *http.Request) {
	b, err := os.ReadFile(a.st.Path())
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="mas-panel-state.json"`)
	_, _ = w.Write(b)
	a.audit(r, "export", "state.json downloaded")
}

func (a *API) handleRestore(w http.ResponseWriter, r *http.Request) {
	b, err := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	if err != nil || a.st.Restore(b) != nil {
		jsonErr(w, 400, "invalid backup document")
		return
	}
	_ = a.cert.Rebuild()
	a.reloadCron()
	a.audit(r, "restore", "state restored from backup")
	jsonOK(w, map[string]any{"ok": true})
}

func (a *API) handleReloadCert(w http.ResponseWriter, r *http.Request) {
	if err := a.cert.Rebuild(); err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "cert_reload", "certificate manager rebuilt")
	jsonOK(w, map[string]any{"ok": true, "message": "certificate manager rebuilt"})
}

// ---------- domains ----------

func normalizeDomain(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		if _, err := strconv.Atoi(s[i+1:]); err == nil {
			s = s[:i]
		}
	}
	return strings.TrimSuffix(s, ".")
}

func (a *API) handleDomainsList(w http.ResponseWriter, r *http.Request) {
	jsonOK(w, map[string]any{"items": a.st.Get().Domains, "primary": a.st.PrimaryDomain()})
}

func (a *API) handleDomainCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		Note     string `json:"note"`
		ScriptID string `json:"script_id"`
		Primary  bool   `json:"primary"`
	}
	if decode(r, &in) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	name := normalizeDomain(in.Name)
	if name == "" || strings.ContainsAny(name, " \t/\\") {
		jsonErr(w, 400, "invalid domain")
		return
	}
	st := a.st.Get()
	for _, d := range st.Domains {
		if d.Name == name {
			jsonErr(w, 409, "domain already exists")
			return
		}
	}
	if in.ScriptID == "" {
		if len(st.Scripts) > 0 {
			in.ScriptID = st.Scripts[0].ID
		}
	}
	d := store.Domain{ID: store.NewID(), Name: name, Note: in.Note, Enabled: true,
		IsPrimary: in.Primary || len(st.Domains) == 0, ScriptID: in.ScriptID, CreatedAt: time.Now().Unix()}
	err := a.st.Update(func(s *store.State) error {
		if d.IsPrimary {
			for i := range s.Domains {
				s.Domains[i].IsPrimary = false
			}
		}
		s.Domains = append(s.Domains, d)
		return nil
	})
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	_ = a.cert.Rebuild()
	a.audit(r, "domain_create", name)
	jsonOK(w, d)
}

func (a *API) handleDomainUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Name     *string `json:"name"`
		Note     *string `json:"note"`
		Enabled  *bool   `json:"enabled"`
		ScriptID *string `json:"script_id"`
	}
	if decode(r, &in) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	var out store.Domain
	err := a.st.Update(func(s *store.State) error {
		for i := range s.Domains {
			if s.Domains[i].ID != id {
				continue
			}
			if in.Name != nil {
				n := normalizeDomain(*in.Name)
				if n == "" {
					return errors.New("invalid domain")
				}
				for j := range s.Domains {
					if j != i && s.Domains[j].Name == n {
						return errors.New("domain already exists")
					}
				}
				s.Domains[i].Name = n
			}
			if in.Note != nil {
				s.Domains[i].Note = *in.Note
			}
			if in.Enabled != nil {
				if s.Domains[i].IsPrimary && !*in.Enabled {
					return errors.New("cannot disable the primary domain; promote another one first")
				}
				s.Domains[i].Enabled = *in.Enabled
			}
			if in.ScriptID != nil {
				s.Domains[i].ScriptID = *in.ScriptID
			}
			out = s.Domains[i]
			return nil
		}
		return errors.New("domain not found")
	})
	if err != nil {
		jsonErr(w, 400, err)
		return
	}
	_ = a.cert.Rebuild()
	a.audit(r, "domain_update", out.Name)
	jsonOK(w, out)
}

func (a *API) handleDomainDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		if len(s.Domains) <= 1 {
			return errors.New("at least one domain is required")
		}
		for _, d := range s.Domains {
			if d.ID == id && d.IsPrimary {
				return errors.New("cannot delete the primary domain; promote another one first")
			}
		}
		for i, d := range s.Domains {
			if d.ID == id {
				s.Domains = append(s.Domains[:i], s.Domains[i+1:]...)
				return nil
			}
		}
		return errors.New("domain not found")
	})
	if err != nil {
		jsonErr(w, 400, err)
		return
	}
	_ = a.cert.Rebuild()
	a.audit(r, "domain_delete", id)
	jsonOK(w, map[string]any{"ok": true})
}

func (a *API) handleDomainPrimary(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		found := false
		for i := range s.Domains {
			if s.Domains[i].ID == id {
				if !s.Domains[i].Enabled {
					return errors.New("domain is disabled")
				}
				found = true
			}
		}
		if !found {
			return errors.New("domain not found")
		}
		for i := range s.Domains {
			s.Domains[i].IsPrimary = s.Domains[i].ID == id
			if s.Domains[i].IsPrimary {
				s.Domains[i].Enabled = true
			}
		}
		return nil
	})
	if err != nil {
		jsonErr(w, 400, err)
		return
	}
	_ = a.cert.Rebuild()
	a.audit(r, "domain_primary", id)
	jsonOK(w, map[string]any{"ok": true, "primary": a.st.PrimaryDomain()})
}

// ---------- certificates ----------

func (a *API) handleCertStatus(w http.ResponseWriter, r *http.Request) { jsonOK(w, a.cert.Status()) }

func (a *API) handleCertSettings(w http.ResponseWriter, r *http.Request) {
	var in store.CertSettings
	st := a.st.Get()
	in = st.Cert
	var patch map[string]json.RawMessage
	if decode(r, &patch) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	apply := func(key string, dst any) {
		if v, ok := patch[key]; ok {
			_ = json.Unmarshal(v, dst)
		}
	}
	apply("mode", &in.Mode)
	apply("acme_email", &in.ACMEEmail)
	apply("acme_directory", &in.ACMEDirectory)
	apply("alert_days", &in.AlertDays)
	apply("alert_webhook", &in.AlertWebhook)
	apply("renew_before_days", &in.RenewBeforeDay)
	if !config.ValidCertMode(in.Mode) {
		jsonErr(w, 400, "mode must be auto|manual|selfsigned|off")
		return
	}
	if in.AlertDays < 1 {
		in.AlertDays = 21
	}
	if in.RenewBeforeDay < 1 || in.RenewBeforeDay > 60 {
		in.RenewBeforeDay = 30
	}
	err := a.st.Update(func(s *store.State) error { s.Cert = in; return nil })
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	if err := a.cert.Rebuild(); err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "cert_settings", fmt.Sprintf("mode=%s email=%s alert_days=%d", in.Mode, in.ACMEEmail, in.AlertDays))
	jsonOK(w, map[string]any{"ok": true, "status": a.cert.Status(),
		"message": "settings saved. Changing the TLS mode requires restarting the service for the HTTPS listener to switch."})
}

func (a *API) handleCertRenew(w http.ResponseWriter, r *http.Request) {
	msg, err := a.cert.Renew()
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "cert_renew", msg)
	jsonOK(w, map[string]any{"ok": true, "message": msg, "status": a.cert.Status()})
}

func (a *API) handleCertUpload(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Cert string `json:"cert"`
		Key  string `json:"key"`
	}
	if decode(r, &in) != nil || in.Cert == "" || in.Key == "" {
		jsonErr(w, 400, "cert and key PEM are required")
		return
	}
	if err := a.cert.SaveManual(in.Cert, in.Key); err != nil {
		jsonErr(w, 400, err)
		return
	}
	a.audit(r, "cert_upload", "manual certificate/key installed")
	jsonOK(w, map[string]any{"ok": true, "status": a.cert.Status()})
}

func (a *API) handleCertWebhookTest(w http.ResponseWriter, r *http.Request) {
	if err := a.cert.TestWebhook(); err != nil {
		jsonErr(w, 400, err)
		return
	}
	a.audit(r, "cert_webhook_test", "test alert delivered")
	jsonOK(w, map[string]any{"ok": true})
}

// ---------- script profiles ----------

func (a *API) handleScriptsList(w http.ResponseWriter, r *http.Request) {
	jsonOK(w, map[string]any{"items": a.st.Get().Scripts, "default_template": web.BootstrapPS1})
}

func (a *API) handleScriptGet(w http.ResponseWriter, r *http.Request) {
	p, ok := a.st.ScriptByID(r.PathValue("id"))
	if !ok {
		jsonErr(w, 404, "profile not found")
		return
	}
	jsonOK(w, p)
}

type scriptInput struct {
	Name         string   `json:"name"`
	UpstreamURLs []string `json:"upstream_urls"`
	ExpectedHash string   `json:"expected_hash"`
	VerifyHash   *bool    `json:"verify_hash"`
	AutoSync     *bool    `json:"auto_sync"`
	SyncCron     string   `json:"sync_cron"`
	Template     string   `json:"template"`
	BrandName    string   `json:"brand_name"`
	HelpURL      string   `json:"help_url"`
}

func (in scriptInput) fill(p *store.ScriptProfile) {
	if in.Name != "" {
		p.Name = in.Name
	}
	if in.UpstreamURLs != nil {
		clean := make([]string, 0, len(in.UpstreamURLs))
		for _, u := range in.UpstreamURLs {
			u = strings.TrimSpace(u)
			if u != "" {
				clean = append(clean, u)
			}
		}
		p.UpstreamURLs = clean
	}
	p.ExpectedHash = strings.ToUpper(strings.TrimSpace(in.ExpectedHash))
	if in.VerifyHash != nil {
		p.VerifyHash = *in.VerifyHash
	}
	if in.AutoSync != nil {
		p.AutoSync = *in.AutoSync
	}
	if in.SyncCron != "" {
		p.SyncCron = in.SyncCron
	}
	p.Template = in.Template
	if in.BrandName != "" {
		p.BrandName = in.BrandName
	}
	if in.HelpURL != "" {
		p.HelpURL = in.HelpURL
	}
}

func (a *API) handleScriptCreate(w http.ResponseWriter, r *http.Request) {
	var in scriptInput
	if decode(r, &in) != nil || in.Name == "" {
		jsonErr(w, 400, "name is required")
		return
	}
	id := store.NewID()
	p := store.ScriptProfile{ID: id, Name: in.Name, VerifyHash: true,
		AutoSync: false, SyncCron: "0 */6 * * *", BrandName: "MAS Panel",
		HelpURL: "https://massgrave.dev/troubleshoot"}
	in.fill(&p)
	err := a.st.Update(func(s *store.State) error {
		s.Scripts = append(s.Scripts, p)
		return nil
	})
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.reloadCron()
	a.audit(r, "script_create", p.Name)
	jsonOK(w, p)
}

func (a *API) handleScriptUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in scriptInput
	if decode(r, &in) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	var out store.ScriptProfile
	err := a.st.Update(func(s *store.State) error {
		for i := range s.Scripts {
			if s.Scripts[i].ID == id {
				in.fill(&s.Scripts[i])
				out = s.Scripts[i]
				return nil
			}
		}
		return errors.New("profile not found")
	})
	if err != nil {
		jsonErr(w, 404, err)
		return
	}
	a.reloadCron()
	a.audit(r, "script_update", out.Name)
	jsonOK(w, out)
}

func (a *API) handleScriptDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	err := a.st.Update(func(s *store.State) error {
		if len(s.Scripts) <= 1 {
			return errors.New("at least one script profile is required")
		}
		for i := range s.Scripts {
			if s.Scripts[i].ID == id {
				s.Scripts = append(s.Scripts[:i], s.Scripts[i+1:]...)
				return nil
			}
		}
		return errors.New("profile not found")
	})
	if err != nil {
		jsonErr(w, 400, err)
		return
	}
	a.reloadCron()
	a.audit(r, "script_delete", id)
	jsonOK(w, map[string]any{"ok": true})
}

func (a *API) handleScriptSync(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	h, err := script.Sync(a.st, id)
	if err != nil {
		jsonErr(w, 502, err)
		return
	}
	a.audit(r, "script_sync_manual", id+" "+h)
	jsonOK(w, map[string]any{"ok": true, "hash": h})
}

func (a *API) handleScriptSetContent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Content string `json:"content"`
	}
	if decode(r, &in) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	h, err := script.SaveContent(a.st, r.PathValue("id"), []byte(in.Content))
	if err != nil {
		jsonErr(w, 400, err)
		return
	}
	a.audit(r, "script_content", r.PathValue("id")+" "+h)
	jsonOK(w, map[string]any{"ok": true, "hash": h})
}

func (a *API) handleScriptGetContent(w http.ResponseWriter, r *http.Request) {
	b, h, err := script.LoadContent(a.st, r.PathValue("id"))
	if err != nil {
		jsonErr(w, 404, err)
		return
	}
	jsonOK(w, map[string]any{"hash": h, "size": len(b), "content": string(b)})
}

func (a *API) handleScriptPreview(w http.ResponseWriter, r *http.Request) {
	p := a.profileFor(r)
	if id := r.PathValue("id"); id != "" {
		if pp, ok := a.st.ScriptByID(id); ok {
			p = pp
		}
	}
	hash := p.ContentHash
	if p.ExpectedHash != "" {
		hash = p.ExpectedHash
	}
	out := script.Render(p.Template, script.RenderParams{
		BaseURL: a.baseURL(r), ProfileID: p.ID, ScriptHash: hash,
		BrandName: p.BrandName, HelpURL: p.HelpURL, VerifyHash: p.VerifyHash,
	})
	jsonOK(w, map[string]any{"bootstrap": out, "hash": hash})
}

// ---------- users ----------

func (a *API) handleUsersList(w http.ResponseWriter, r *http.Request) {
	items := make([]map[string]any, 0)
	for _, u := range a.st.Get().Users {
		items = append(items, u.Public())
	}
	jsonOK(w, map[string]any{"items": items})
}

func (a *API) handleUserCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if decode(r, &in) != nil || in.Username == "" || len(in.Password) < 8 {
		jsonErr(w, 400, "username and password (>=8 chars) are required")
		return
	}
	if in.Role != "admin" && in.Role != "viewer" {
		in.Role = "viewer"
	}
	for _, u := range a.st.Get().Users {
		if strings.EqualFold(u.Username, in.Username) {
			jsonErr(w, 409, "username already exists")
			return
		}
	}
	h, err := store.HashPassword(in.Password)
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	u := store.User{ID: store.NewID(), Username: in.Username, PasswordHash: h,
		Role: in.Role, Enabled: true, CreatedAt: time.Now().Unix()}
	if err := a.st.Update(func(s *store.State) error { s.Users = append(s.Users, u); return nil }); err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "user_create", in.Username+" ("+in.Role+")")
	jsonOK(w, u.Public())
}

func (a *API) handleUserUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Password *string `json:"password"`
		Role     *string `json:"role"`
		Enabled  *bool   `json:"enabled"`
	}
	if decode(r, &in) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	var newHash string
	if in.Password != nil {
		if len(*in.Password) < 8 {
			jsonErr(w, 400, "password must be at least 8 characters")
			return
		}
		h, err := store.HashPassword(*in.Password)
		if err != nil {
			jsonErr(w, 500, err)
			return
		}
		newHash = h
	}
	var out map[string]any
	err := a.st.Update(func(s *store.State) error {
		for i := range s.Users {
			if s.Users[i].ID != id {
				continue
			}
			if in.Enabled != nil && !*in.Enabled {
				active := 0
				for _, u := range s.Users {
					if u.Enabled && u.Role == "admin" {
						active++
					}
				}
				if s.Users[i].Role == "admin" && active <= 1 {
					return errors.New("cannot disable the last active admin")
				}
				s.Users[i].Enabled = *in.Enabled
			}
			if in.Role != nil {
				if *in.Role != "admin" && *in.Role != "viewer" {
					return errors.New("role must be admin or viewer")
				}
				s.Users[i].Role = *in.Role
			}
			if newHash != "" {
				s.Users[i].PasswordHash = newHash
				s.Users[i].FailedCount = 0
				s.Users[i].LockedUntil = 0
			}
			out = s.Users[i].Public()
			return nil
		}
		return errors.New("user not found")
	})
	if err != nil {
		jsonErr(w, 400, err)
		return
	}
	a.audit(r, "user_update", id)
	jsonOK(w, out)
}

func (a *API) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	me, _ := auth.UserFromContext(r)
	if me.ID == id {
		jsonErr(w, 400, "cannot delete your own account")
		return
	}
	err := a.st.Update(func(s *store.State) error {
		active := 0
		for _, u := range s.Users {
			if u.Enabled && u.Role == "admin" {
				active++
			}
		}
		for i, u := range s.Users {
			if u.ID == id {
				if u.Role == "admin" && active <= 1 {
					return errors.New("cannot delete the last admin")
				}
				s.Users = append(s.Users[:i], s.Users[i+1:]...)
				return nil
			}
		}
		return errors.New("user not found")
	})
	if err != nil {
		jsonErr(w, 400, err)
		return
	}
	a.audit(r, "user_delete", id)
	jsonOK(w, map[string]any{"ok": true})
}

// ---------- settings / security ----------

func (a *API) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	jsonOK(w, a.st.Get().Server)
}

func (a *API) handleSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	var patch map[string]json.RawMessage
	if decode(r, &patch) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	err := a.st.Update(func(s *store.State) error {
		apply := func(k string, dst any) {
			if v, ok := patch[k]; ok {
				_ = json.Unmarshal(v, dst)
			}
		}
		apply("strict_host", &s.Server.StrictHost)
		apply("site_name", &s.Server.SiteName)
		apply("homepage_url", &s.Server.HomepageURL)
		apply("show_public_page", &s.Server.ShowPublicPage)
		apply("time_zone", &s.Server.TimeZone)
		apply("log_level", &s.Server.LogLevel)
		if s.Server.SiteName == "" {
			s.Server.SiteName = "MAS Panel"
		}
		return nil
	})
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "settings_update", "server settings saved")
	jsonOK(w, a.st.Get().Server)
}

func (a *API) handleSecurityGet(w http.ResponseWriter, r *http.Request) {
	s := a.st.Get().Security
	secret := s.JWTSecret
	if len(secret) > 4 {
		s.JWTSecret = strings.Repeat("*", 8) + secret[len(secret)-4:]
	} else {
		s.JWTSecret = strings.Repeat("*", 8)
	}
	jsonOK(w, s)
}

func (a *API) handleSecurityUpdate(w http.ResponseWriter, r *http.Request) {
	var patch map[string]json.RawMessage
	if decode(r, &patch) != nil {
		jsonErr(w, 400, "bad request")
		return
	}
	err := a.st.Update(func(s *store.State) error {
		apply := func(k string, dst any) {
			if v, ok := patch[k]; ok {
				_ = json.Unmarshal(v, dst)
			}
		}
		apply("session_hours", &s.Security.SessionHours)
		apply("max_failures", &s.Security.MaxFailures)
		apply("lock_minutes", &s.Security.LockMinutes)
		apply("enforce_2fa", &s.Security.Enforce2FA)
		if v, ok := patch["rotate_jwt_secret"]; ok {
			var rotate bool
			if json.Unmarshal(v, &rotate) == nil && rotate {
				s.Security.JWTSecret = store.RandomSecret(32)
			}
		}
		if s.Security.SessionHours < 1 {
			s.Security.SessionHours = 1
		}
		if s.Security.MaxFailures < 1 {
			s.Security.MaxFailures = 5
		}
		if s.Security.LockMinutes < 1 {
			s.Security.LockMinutes = 15
		}
		return nil
	})
	if err != nil {
		jsonErr(w, 500, err)
		return
	}
	a.audit(r, "security_update", "security settings saved")
	jsonOK(w, map[string]any{"ok": true})
}

// ---------- cron ----------

// reloadCron re-registers jobs so edits to sync_cron take effect without a restart.
func (a *API) reloadCron() {
	if a.cron != nil {
		a.cron.Stop()
	}
	c := cron.New()
	_, _ = c.AddFunc("0 */6 * * *", func() { a.cert.CheckAndAlert() })
	for _, p := range a.st.Get().Scripts {
		if !p.AutoSync || p.SyncCron == "" {
			continue
		}
		id := p.ID
		spec := p.SyncCron
		if _, err := c.AddFunc(spec, func() { _, _ = script.Sync(a.st, id) }); err != nil {
			a.st.AppendLog("audit", map[string]any{
				"ts": time.Now().Unix(), "event": "cron_invalid", "level": "error",
				"actor": "system", "detail": fmt.Sprintf("%s: %s -> %v", id, spec, err),
			})
		}
	}
	c.Start()
	a.cron = c
}

// StartCron boots the scheduler and kicks off a first background sync when the
// local cache is missing (so `irm ... | iex` works right after installation).
func (a *API) StartCron() {
	a.reloadCron()
	go func() {
		need := false
		for _, p := range a.st.Get().Scripts {
			if _, err := os.Stat(script.ContentPath(a.st, p.ID)); err != nil {
				need = true
			}
		}
		if need {
			script.SyncAll(a.st)
		}
	}()
	go a.cert.CheckAndAlert()
}

// TLSConfig is shared by the HTTPS listener; GetCertificate is resolved per
// handshake so settings changes are picked up without restarting.
func (a *API) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: a.cert.GetCertificate,
		NextProtos:     []string{"http/1.1", "acme-tls/1"},
	}
}

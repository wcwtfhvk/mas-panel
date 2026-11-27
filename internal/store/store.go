// Package store is the whole persistence layer: one atomically-written JSON
// document for configuration/entities plus append-only JSONL logs.
// No CGO, no external database, single binary deployment (same shape as h-ui).
package store

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const StateVersion = 1

// ---------- entities ----------

type User struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
	Role         string `json:"role"` // admin | viewer
	Enabled      bool   `json:"enabled"`
	TOTPEnabled  bool   `json:"totp_enabled"`
	TOTPSecret   string `json:"totp_secret"`
	FailedCount  int    `json:"failed_count"`
	LockedUntil  int64  `json:"locked_until"`
	CreatedAt    int64  `json:"created_at"`
	LastLoginAt  int64  `json:"last_login_at"`
	LastLoginIP  string `json:"last_login_ip"`
}

// Public strips the password hash and secrets before sending a user to the browser.
func (u User) Public() map[string]any {
	return map[string]any{
		"id": u.ID, "username": u.Username, "role": u.Role,
		"enabled": u.Enabled, "totp_enabled": u.TOTPEnabled,
		"failed_count": u.FailedCount, "locked_until": u.LockedUntil,
		"created_at": u.CreatedAt, "last_login_at": u.LastLoginAt,
		"last_login_ip": u.LastLoginIP,
	}
}

type Domain struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Note      string `json:"note"`
	Enabled   bool   `json:"enabled"`
	IsPrimary bool   `json:"is_primary"`
	ScriptID  string `json:"script_id"`
	CreatedAt int64  `json:"created_at"`
}

type ScriptProfile struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	UpstreamURLs []string `json:"upstream_urls"`
	ExpectedHash string   `json:"expected_hash"` // pinned hash; empty = trust the synced hash
	VerifyHash   bool     `json:"verify_hash"`
	AutoSync     bool     `json:"auto_sync"`
	SyncCron     string   `json:"sync_cron"`
	Template     string   `json:"template"` // empty = built-in bootstrap.ps1
	BrandName    string   `json:"brand_name"`
	HelpURL      string   `json:"help_url"`
	ContentHash  string   `json:"content_hash"`
	ContentSize  int64    `json:"content_size"`
	FetchedAt    int64    `json:"fetched_at"`
	LastError    string   `json:"last_error"`
}

type CertSettings struct {
	Mode           string `json:"mode"` // auto | manual | selfsigned | off
	ACMEEmail      string `json:"acme_email"`
	ACMEDirectory  string `json:"acme_directory"`
	AlertDays      int    `json:"alert_days"`
	AlertWebhook   string `json:"alert_webhook"`
	RenewBeforeDay int    `json:"renew_before_days"`
}

type SecuritySettings struct {
	JWTSecret    string `json:"jwt_secret"`
	SessionHours int    `json:"session_hours"`
	MaxFailures  int    `json:"max_failures"`
	LockMinutes  int    `json:"lock_minutes"`
	Enforce2FA   bool   `json:"enforce_2fa"`
}

type ServerSettings struct {
	StrictHost     bool   `json:"strict_host"`
	SiteName       string `json:"site_name"`
	HomepageURL    string `json:"homepage_url"`
	ShowPublicPage bool   `json:"show_public_page"`
	TimeZone       string `json:"time_zone"`
	LogLevel       string `json:"log_level"`
}

type State struct {
	Version     int              `json:"version"`
	Initialized bool             `json:"initialized"`
	CreatedAt   int64            `json:"created_at"`
	Users       []User           `json:"users"`
	Domains     []Domain         `json:"domains"`
	Scripts     []ScriptProfile  `json:"scripts"`
	Cert        CertSettings     `json:"cert"`
	Security    SecuritySettings `json:"security"`
	Server      ServerSettings   `json:"server"`
}

func (s State) Clone() State {
	b, _ := json.Marshal(s)
	var c State
	_ = json.Unmarshal(b, &c)
	return c
}

// ---------- store ----------

type Store struct {
	mu    sync.RWMutex
	logMu sync.Mutex
	dir   string
	path  string
	state State
}

func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for _, sub := range []string{"logs", "scripts", "certs", "certs/acme"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return nil, err
		}
	}
	s := &Store{dir: dir, path: filepath.Join(dir, "state.json")}
	b, err := os.ReadFile(s.path)
	if err == nil {
		if err := json.Unmarshal(b, &s.state); err != nil {
			return nil, fmt.Errorf("state.json is broken (%v); restore it from state.json.bak or delete it to reinitialize", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

func (s *Store) Dir() string     { return s.dir }
func (s *Store) Path() string    { return s.path }
func (s *Store) LogsDir() string { return filepath.Join(s.dir, "logs") }

func (s *Store) Get() State {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.Clone()
}

// Update applies fn to a private copy and only commits it when fn succeeds,
// then writes through a temp file and renames it (no torn state on crash).
func (s *Store) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.state.Clone()
	if err := fn(&c); err != nil {
		return err
	}
	if err := writeAtomic(s.path, c); err != nil {
		return err
	}
	s.state = c
	return nil
}

func writeAtomic(path string, st State) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------- bootstrap ----------

func NewID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func RandomSecret(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func HashPassword(pwd string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(pwd), bcrypt.DefaultCost)
	return string(b), err
}

const LEProduction = "https://acme-v02.api.letsencrypt.org/directory"

// Bootstrap creates the initial state. It only fills in what is missing, so
// re-running the binary with different flags never destroys existing data.
func (s *Store) Bootstrap(domain, adminUser, adminPass, certMode, acmeEmail, tz, logLevel string) (string, error) {
	generated := ""
	err := s.Update(func(st *State) error {
		if st.Version == 0 {
			st.Version = StateVersion
			st.CreatedAt = time.Now().Unix()
			st.Server.ShowPublicPage = true
		}
		if st.Security.JWTSecret == "" {
			st.Security.JWTSecret = RandomSecret(32)
		}
		if st.Security.SessionHours == 0 {
			st.Security.SessionHours = 12
		}
		if st.Security.MaxFailures == 0 {
			st.Security.MaxFailures = 5
		}
		if st.Security.LockMinutes == 0 {
			st.Security.LockMinutes = 15
		}
		if st.Cert.ACMEDirectory == "" {
			st.Cert.ACMEDirectory = LEProduction
		}
		if st.Cert.AlertDays == 0 {
			st.Cert.AlertDays = 21
		}
		if st.Cert.RenewBeforeDay == 0 {
			st.Cert.RenewBeforeDay = 30
		}
		if st.Cert.Mode == "" {
			if certMode != "" {
				st.Cert.Mode = certMode
			} else {
				st.Cert.Mode = "auto"
			}
		}
		if st.Cert.ACMEEmail == "" {
			st.Cert.ACMEEmail = acmeEmail
		}
		if st.Server.TimeZone == "" {
			st.Server.TimeZone = tz
		}
		if st.Server.LogLevel == "" {
			st.Server.LogLevel = logLevel
		}
		if st.Server.SiteName == "" {
			st.Server.SiteName = "MAS Panel"
		}
		if st.Server.HomepageURL == "" {
			st.Server.HomepageURL = "https://massgrave.dev"
		}

		if len(st.Scripts) == 0 {
			st.Scripts = []ScriptProfile{{
				ID:   "default",
				Name: "MAS All-In-One",
				UpstreamURLs: []string{
					"https://raw.githubusercontent.com/massgravel/Microsoft-Activation-Scripts/6cfd6f455ffb4983ce567231d800f08c44c39f00/MAS/All-In-One-Version-KL/MAS_AIO.cmd",
					"https://dev.azure.com/massgrave/Microsoft-Activation-Scripts/_apis/git/repositories/Microsoft-Activation-Scripts/items?path=/MAS/All-In-One-Version-KL/MAS_AIO.cmd&versionType=Commit&version=6cfd6f455ffb4983ce567231d800f08c44c39f00",
					"https://git.activated.win/Microsoft-Activation-Scripts/plain/MAS/All-In-One-Version-KL/MAS_AIO.cmd?id=6cfd6f455ffb4983ce567231d800f08c44c39f00",
				},
				ExpectedHash: "FDB7D70AE8A9577C5C6B0B2947ED93E664AC4E2C7A58BBF3DB9ABE9D2F6B9F01",
				VerifyHash:   true,
				AutoSync:     true,
				SyncCron:     "0 */6 * * *",
				BrandName:    "MAS Panel",
				HelpURL:      "https://massgrave.dev/troubleshoot",
			}}
		}
		if len(st.Domains) == 0 {
			d := domain
			if d == "" {
				d = "localhost"
			}
			st.Domains = []Domain{{
				ID: NewID(), Name: d, Note: "created by installer", Enabled: true,
				IsPrimary: true, ScriptID: "default", CreatedAt: time.Now().Unix(),
			}}
		}
		if len(st.Users) == 0 {
			pwd := adminPass
			if pwd == "" {
				pwd = RandomSecret(6)
				generated = pwd
			}
			h, err := HashPassword(pwd)
			if err != nil {
				return err
			}
			u := adminUser
			if u == "" {
				u = "sysadmin"
			}
			st.Users = []User{{
				ID: NewID(), Username: u, PasswordHash: h, Role: "admin",
				Enabled: true, CreatedAt: time.Now().Unix(),
			}}
		}
		st.Initialized = true
		return nil
	})
	return generated, err
}

// ---------- lookup helpers ----------

func (s *Store) PrimaryDomain() string {
	st := s.Get()
	for _, d := range st.Domains {
		if d.IsPrimary && d.Enabled {
			return d.Name
		}
	}
	for _, d := range st.Domains {
		if d.Enabled {
			return d.Name
		}
	}
	return ""
}

func (s *Store) DomainAllowed(host string) (Domain, bool) {
	st := s.Get()
	for _, d := range st.Domains {
		if strings.EqualFold(d.Name, host) {
			return d, d.Enabled
		}
	}
	return Domain{}, !st.Server.StrictHost
}

func (s *Store) ScriptByID(id string) (ScriptProfile, bool) {
	st := s.Get()
	for _, p := range st.Scripts {
		if p.ID == id {
			return p, true
		}
	}
	return ScriptProfile{}, false
}

// ---------- append-only logs ----------

func (s *Store) AppendLog(kind string, v any) {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	day := time.Now().Format("2006-01-02")
	p := filepath.Join(s.LogsDir(), kind+"-"+day+".jsonl")
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// ReadLogs returns the newest entries first, scanning the newest log files first.
func (s *Store) ReadLogs(kind string, limit int) []map[string]any {
	if limit <= 0 || limit > 2000 {
		limit = 200
	}
	entries, err := os.ReadDir(s.LogsDir())
	if err != nil {
		return []map[string]any{}
	}
	var files []string
	prefix := kind + "-"
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".jsonl") {
			files = append(files, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(files)))
	out := make([]map[string]any, 0, limit)
	for _, name := range files {
		f, err := os.Open(filepath.Join(s.LogsDir(), name))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		var inFile []map[string]any
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				inFile = append(inFile, m)
			}
		}
		_ = f.Close()
		for i := len(inFile) - 1; i >= 0; i-- {
			out = append(out, inFile[i])
			if len(out) >= limit {
				return out
			}
		}
	}
	return out
}

// Backup writes a timestamped copy of state.json next to it.
func (s *Store) Backup() (string, error) {
	s.mu.RLock()
	b, err := json.MarshalIndent(s.state, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return "", err
	}
	p := filepath.Join(s.dir, "state-"+time.Now().Format("20060102-150405")+".json.bak")
	if err := os.WriteFile(p, append(b, '\n'), 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// Restore validates the document before replacing the live state.
func (s *Store) Restore(b []byte) error {
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return fmt.Errorf("invalid backup: %w", err)
	}
	if len(st.Users) == 0 || st.Security.JWTSecret == "" {
		return errors.New("invalid backup: missing users or jwt_secret")
	}
	return s.Update(func(cur *State) error {
		*cur = st
		return nil
	})
}
